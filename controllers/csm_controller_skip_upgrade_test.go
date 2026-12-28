// Copyright © 2026 Dell Inc. or its subsidiaries. All Rights Reserved.
//
// Licensed under the Apache License, Version 2.0 (the "License");
// you may not use this file except in compliance with the License.
// You may obtain a copy of the License at
//      http://www.apache.org/licenses/LICENSE-2.0
// Unless required by applicable law or agreed to in writing, software
// distributed under the License is distributed on an "AS IS" BASIS,
// WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied.
// See the License for the specific language governing permissions and
// limitations under the License.

package controllers

import (
	"encoding/json"
	"errors"
	"path/filepath"
	"strings"

	csmv1 "github.com/dell/csm-operator/api/v1"
	"github.com/dell/csm-operator/pkg/constants"
	"github.com/dell/csm-operator/pkg/operatorutils"
	"github.com/dell/csm-operator/pkg/version"
	shared "github.com/dell/csm-operator/tests/sharedutil"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/client-go/tools/record"
)

func previouslyAppliedWithVersion(csmVersion string) string {
	return `{"spec":{"version":"` + csmVersion + `"}}`
}

func drainEvents(reconciler *ContainerStorageModuleReconciler) []string {
	recorder := reconciler.EventRecorder.(*record.FakeRecorder)
	var events []string
	for {
		select {
		case event := <-recorder.Events:
			events = append(events, event)
		default:
			return events
		}
	}
}

func anyContains(events []string, substr string) bool {
	for _, event := range events {
		if strings.Contains(event, substr) {
			return true
		}
	}
	return false
}

// newUpgradeCR builds a PowerStore CR targeting the current config version, recorded as
// previously deployed with oldConfig and (optionally) the previously applied CSM version.
func (suite *CSMControllerTestSuite) newUpgradeCR(oldConfig, previousCSMVersion string) csmv1.ContainerStorageModule {
	csm := shared.MakeCSM(csmName, suite.namespace, configVersion)
	csm.Spec.Driver.CSIDriverType = csmv1.PowerStore
	csm.ObjectMeta.Finalizers = []string{CSMFinalizerName}
	csm.Annotations[configVersionKey] = oldConfig
	if previousCSMVersion != "" {
		csm.Annotations[previouslyAppliedCustomResource] = previouslyAppliedWithVersion(previousCSMVersion)
	}
	return csm
}

// releases loads the csm-releases.yaml the operator under test is configured with, so the
// window-relative fixtures below follow the release file as releases roll.
func (suite *CSMControllerTestSuite) releases() *version.Info {
	info, err := version.Load(filepath.Join(operatorConfig.ConfigDirectory, "common", "csm-releases.yaml"))
	require.NoError(suite.T(), err)
	return info
}

// inWindowUpgrade returns an in-window source for entity (the N-1 release and its config
// version) together with the entity's latest config version, which is the upgrade target.
func (suite *CSMControllerTestSuite) inWindowUpgrade(entity string) (sourceCSM, sourceConfig, targetConfig string) {
	info := suite.releases()
	sourceCSM = info.CSMVersion(1)
	sourceConfig = info.ConfigVersionAtIndex(entity, 1)
	targetConfig = info.ConfigVersionAtIndex(entity, 0)
	require.NotEmpty(suite.T(), sourceCSM, "csm-releases.yaml has no N-1 release")
	require.NotEmpty(suite.T(), sourceConfig, "no N-1 config version for %s", entity)
	require.NotEmpty(suite.T(), targetConfig, "no latest config version for %s", entity)
	inWindow, err := info.IsCSMVersionInWindow(sourceCSM)
	require.NoError(suite.T(), err)
	require.True(suite.T(), inWindow, "N-1 release %s must be inside the N-2 window", sourceCSM)
	return sourceCSM, sourceConfig, targetConfig
}

// latestRelease returns the latest CSM release and the entity's config version for it,
// failing the test when the fixture constant no longer matches csm-releases.yaml.
func (suite *CSMControllerTestSuite) latestRelease(entity string) (csmVersion, config string) {
	config = suite.releases().ConfigVersion(entity, shared.CSMVersion)
	require.NotEmpty(suite.T(), config, "shared.CSMVersion %s is not listed for %s in csm-releases.yaml", shared.CSMVersion, entity)
	return shared.CSMVersion, config
}

func (suite *CSMControllerTestSuite) TestEvaluateUpgradeDecision_BelowFloorIsRejectedWithGuidance() {
	csm := suite.newUpgradeCR("v2.15.0", "v1.15.0")
	reconciler := suite.createReconciler()

	allowed, err := reconciler.checkUpgrade(ctx, &csm, operatorConfig)
	assert.False(suite.T(), allowed)
	require.Error(suite.T(), err)
	assert.Contains(suite.T(), err.Error(), "v1.16.0")
	assert.Contains(suite.T(), err.Error(), "manually upgrade")
}

func (suite *CSMControllerTestSuite) TestEvaluateUpgradeDecision_SkipUpgradeFromUnlistedRelease() {
	// v1.16.3 is not listed in csm-releases.yaml; it must still be classified from its version.
	csm := suite.newUpgradeCR("v2.16.1", "v1.16.3")
	reconciler := suite.createReconciler()

	decision, err := reconciler.evaluateUpgradeDecision(ctx, &csm, operatorConfig)
	require.NoError(suite.T(), err)
	assert.True(suite.T(), decision.Allowed)
	assert.True(suite.T(), decision.SkipUpgrade)
	assert.False(suite.T(), decision.RollbackEligible)
}

func (suite *CSMControllerTestSuite) TestEvaluateUpgradeDecision_InWindowIsRollbackEligible() {
	sourceCSM, sourceConfig, targetConfig := suite.inWindowUpgrade("powerstore")
	csm := suite.newUpgradeCR(sourceConfig, sourceCSM)
	csm.Spec.Driver.ConfigVersion = targetConfig
	reconciler := suite.createReconciler()

	decision, err := reconciler.evaluateUpgradeDecision(ctx, &csm, operatorConfig)
	require.NoError(suite.T(), err)
	assert.True(suite.T(), decision.Allowed)
	assert.False(suite.T(), decision.SkipUpgrade)
	assert.True(suite.T(), decision.RollbackEligible)
}

func (suite *CSMControllerTestSuite) TestEvaluateUpgradeDecision_ConfigVersionOnlySource() {
	reconciler := suite.createReconciler()

	skip := suite.newUpgradeCR("v2.16.0", "")
	decision, err := reconciler.evaluateUpgradeDecision(ctx, &skip, operatorConfig)
	require.NoError(suite.T(), err)
	assert.True(suite.T(), decision.SkipUpgrade)
	assert.False(suite.T(), decision.RollbackEligible)

	tooOld := suite.newUpgradeCR("v2.15.0", "")
	decision, err = reconciler.evaluateUpgradeDecision(ctx, &tooOld, operatorConfig)
	require.Error(suite.T(), err)
	assert.False(suite.T(), decision.Allowed)
	assert.Contains(suite.T(), err.Error(), "v1.16.0")
}

// authServerUpgradeCR builds an Authorization proxy server CR deployed with oldConfig and now
// requesting newConfig.
func (suite *CSMControllerTestSuite) authServerUpgradeCR(oldConfig, newConfig string) csmv1.ContainerStorageModule {
	csm := shared.MakeModuleCSM(csmName, suite.namespace, newConfig)
	csm.Spec.Modules = getAuthProxyServer()
	csm.Spec.Modules[0].ConfigVersion = newConfig
	csm.ObjectMeta.Finalizers = []string{CSMFinalizerName}
	csm.Annotations[configVersionKey] = oldConfig
	return csm
}

func (suite *CSMControllerTestSuite) TestEvaluateUpgradeDecision_AuthorizationV1V2SwitchIsRejected() {
	reconciler := suite.createReconciler()

	for name, versions := range map[string][2]string{
		"v1 to v2": {"v1.0.0", shared.AuthServerConfigVersion},
		"v2 to v1": {shared.AuthServerConfigVersion, "v1.0.0"},
	} {
		csm := suite.authServerUpgradeCR(versions[0], versions[1])
		decision, err := reconciler.evaluateUpgradeDecision(ctx, &csm, operatorConfig)
		require.Error(suite.T(), err, name)
		assert.False(suite.T(), decision.Allowed, name)
		assert.Contains(suite.T(), err.Error(), "v1 and v2", name)
		assert.Contains(suite.T(), err.Error(), "outside the operator", name)

		allowed, err := reconciler.checkUpgrade(ctx, &csm, operatorConfig)
		assert.False(suite.T(), allowed, name)
		assert.Error(suite.T(), err, name)
	}
}

func (suite *CSMControllerTestSuite) TestReconcile_AuthorizationV1V2SwitchFailsWithoutSnapshot() {
	csm := suite.authServerUpgradeCR("v1.0.0", shared.AuthServerConfigVersion)
	require.NoError(suite.T(), suite.fakeClient.Create(ctx, &csm))

	reconciler := suite.createReconciler()
	_, err := reconciler.Reconcile(ctx, req)
	require.Error(suite.T(), err)
	assert.Contains(suite.T(), err.Error(), "failed upgrade check")

	annotations := suite.storedAnnotations()
	assert.NotContains(suite.T(), annotations, preUpgradeSnapshotKey)
	assert.NotContains(suite.T(), annotations, upgradeRollbackEligibleKey)

	stored := &csmv1.ContainerStorageModule{}
	require.NoError(suite.T(), suite.fakeClient.Get(ctx, types.NamespacedName{Name: csmName, Namespace: suite.namespace}, stored))
	assert.Equal(suite.T(), constants.Failed, stored.Status.State)
}

func (suite *CSMControllerTestSuite) TestEvaluateUpgradeDecision_FreshInstallIsAllowed() {
	csm := shared.MakeCSM(csmName, suite.namespace, configVersion)
	csm.Spec.Driver.CSIDriverType = csmv1.PowerStore
	reconciler := suite.createReconciler()

	decision, err := reconciler.evaluateUpgradeDecision(ctx, &csm, operatorConfig)
	require.NoError(suite.T(), err)
	assert.True(suite.T(), decision.Allowed)
	assert.False(suite.T(), decision.SkipUpgrade)
	assert.False(suite.T(), decision.RollbackEligible)
}

// retriedSkipUpgradeCR builds a CR whose skip upgrade already reached SyncCSM: the previously
// applied configuration was rewritten to the target version, but the config version annotation
// still holds the old config because the sync did not finish.
func (suite *CSMControllerTestSuite) retriedSkipUpgradeCR(marker, previouslyAppliedVersion string) csmv1.ContainerStorageModule {
	latestCSM, _ := suite.latestRelease("powerstore")
	floorConfig := suite.releases().SkipUpgradeFloorConfigVersion("powerstore")
	require.NotEmpty(suite.T(), floorConfig)
	csm := suite.newUpgradeCR(floorConfig, previouslyAppliedVersion)
	csm.Spec.Version = latestCSM
	csm.Spec.Driver.ConfigVersion = ""
	if marker != "" {
		csm.Annotations[upgradeRollbackEligibleKey] = marker
	}
	return csm
}

func (suite *CSMControllerTestSuite) TestEvaluateUpgradeDecision_ResumesAcceptedSkipUpgradeAfterPartialSync() {
	reconciler := suite.createReconciler()

	csm := suite.retriedSkipUpgradeCR("false", shared.CSMVersion)
	decision, err := reconciler.evaluateUpgradeDecision(ctx, &csm, operatorConfig)
	require.NoError(suite.T(), err)
	assert.True(suite.T(), decision.Allowed)
	assert.True(suite.T(), decision.SkipUpgrade)
	assert.False(suite.T(), decision.RollbackEligible)

	allowed, err := reconciler.checkUpgrade(ctx, &csm, operatorConfig)
	require.NoError(suite.T(), err)
	assert.True(suite.T(), allowed)
}

func (suite *CSMControllerTestSuite) TestEvaluateUpgradeDecision_RetryWithoutSkipMarkerIsNotResumed() {
	reconciler := suite.createReconciler()

	for _, marker := range []string{"", "true"} {
		csm := suite.retriedSkipUpgradeCR(marker, shared.CSMVersion)
		decision, err := reconciler.evaluateUpgradeDecision(ctx, &csm, operatorConfig)
		require.Error(suite.T(), err, "marker %q must not resume a skip upgrade", marker)
		assert.False(suite.T(), decision.Allowed)
	}
}

func (suite *CSMControllerTestSuite) TestEvaluateUpgradeDecision_StaleSkipMarkerDoesNotAllowDifferentSource() {
	reconciler := suite.createReconciler()

	// The previously applied version differs from spec.version, so the sync never ran for this
	// target; the policy must be re-evaluated and a source below the floor is still rejected.
	csm := suite.retriedSkipUpgradeCR("false", "v1.15.0")
	decision, err := reconciler.evaluateUpgradeDecision(ctx, &csm, operatorConfig)
	require.Error(suite.T(), err)
	assert.False(suite.T(), decision.Allowed)
	assert.Contains(suite.T(), err.Error(), "v1.16.0")
}

// A CR rejected by the upgrade policy keeps failing prechecks, but it must still be deletable.
func (suite *CSMControllerTestSuite) TestReconcileDeleteRejectedUpgradeRemovesFinalizer() {
	sec := shared.MakeSecret(csmName+"-creds", suite.namespace, configVersion)
	require.NoError(suite.T(), suite.fakeClient.Create(ctx, sec))

	csm := suite.newUpgradeCR("v2.15.0", "v1.15.0")
	csm.Spec.Driver.CSIDriverType = csmv1.PowerScale
	require.NoError(suite.T(), suite.fakeClient.Create(ctx, &csm))

	reconciler := suite.createReconciler()
	_, err := reconciler.Reconcile(ctx, req)
	require.Error(suite.T(), err, "a below-floor source must be rejected while the CR is live")
	assert.Contains(suite.T(), err.Error(), "failed upgrade check")

	suite.deleteCSM(csmName)

	_, err = reconciler.Reconcile(ctx, req)
	require.NoError(suite.T(), err)

	stored := &csmv1.ContainerStorageModule{}
	err = suite.fakeClient.Get(ctx, types.NamespacedName{Namespace: suite.namespace, Name: csmName}, stored)
	if err == nil {
		assert.NotContains(suite.T(), stored.Finalizers, CSMFinalizerName)
	} else {
		assert.True(suite.T(), apierrors.IsNotFound(err), "unexpected error: %v", err)
	}
}

func (suite *CSMControllerTestSuite) TestSetUpgradeRollbackEligible_SetsOnceAndNeverOverwrites() {
	csm := shared.MakeCSM(csmName, suite.namespace, configVersion)
	csm.Annotations = nil

	assert.True(suite.T(), setUpgradeRollbackEligible(&csm, false))
	assert.Equal(suite.T(), "false", csm.Annotations[upgradeRollbackEligibleKey])

	assert.False(suite.T(), setUpgradeRollbackEligible(&csm, true))
	assert.Equal(suite.T(), "false", csm.Annotations[upgradeRollbackEligibleKey])

	eligible := shared.MakeCSM(csmName, suite.namespace, configVersion)
	assert.True(suite.T(), setUpgradeRollbackEligible(&eligible, true))
	assert.Equal(suite.T(), "true", eligible.Annotations[upgradeRollbackEligibleKey])
}

// rollbackCR returns a PowerStore CR mid-upgrade with a valid in-window snapshot.
func (suite *CSMControllerTestSuite) rollbackCR(eligibleMarker string) csmv1.ContainerStorageModule {
	_, targetConfig := suite.latestRelease("powerstore")
	oldestConfig := suite.releases().MinUpgradeFrom("powerstore", targetConfig)
	require.NotEmpty(suite.T(), oldestConfig, "no minUpgradeFrom recorded for powerstore %s", targetConfig)

	csm := shared.MakeCSM(csmName, suite.namespace, targetConfig)
	csm.Spec.Driver.CSIDriverType = csmv1.PowerStore
	csm.ObjectMeta.Finalizers = []string{CSMFinalizerName}

	oldSpec := csm.Spec
	oldSpec.Driver.ConfigVersion = oldestConfig
	snapshotBytes, err := json.Marshal(oldSpec)
	require.NoError(suite.T(), err)

	csm.Annotations[preUpgradeSnapshotKey] = string(snapshotBytes)
	csm.Annotations[configVersionKey] = targetConfig
	if eligibleMarker != "" {
		csm.Annotations[upgradeRollbackEligibleKey] = eligibleMarker
	}
	return csm
}

func (suite *CSMControllerTestSuite) storedAnnotations() map[string]string {
	stored := &csmv1.ContainerStorageModule{}
	err := suite.fakeClient.Get(ctx, types.NamespacedName{Name: csmName, Namespace: suite.namespace}, stored)
	require.NoError(suite.T(), err)
	return stored.Annotations
}

func (suite *CSMControllerTestSuite) TestHandleUpgradeFailure_RollsBackWhenEligible() {
	csm := suite.rollbackCR("true")
	require.NoError(suite.T(), suite.fakeClient.Create(ctx, &csm))
	reconciler := suite.createReconciler()

	reconciler.handleUpgradeFailure(ctx, &csm, operatorConfig, true)

	annotations := suite.storedAnnotations()
	assert.NotContains(suite.T(), annotations, preUpgradeSnapshotKey)
	assert.NotContains(suite.T(), annotations, upgradeRollbackEligibleKey)
	assert.True(suite.T(), anyContains(drainEvents(reconciler), "starting automatic rollback"))
}

func (suite *CSMControllerTestSuite) TestHandleUpgradeFailure_NoRollbackForSkipUpgradeEvenWithSnapshot() {
	csm := suite.rollbackCR("false")
	require.NoError(suite.T(), suite.fakeClient.Create(ctx, &csm))
	reconciler := suite.createReconciler()

	reconciler.handleUpgradeFailure(ctx, &csm, operatorConfig, true)

	annotations := suite.storedAnnotations()
	assert.Contains(suite.T(), annotations, preUpgradeSnapshotKey, "stale snapshot must not trigger rollback")
	events := drainEvents(reconciler)
	assert.False(suite.T(), anyContains(events, "starting automatic rollback"))
	assert.True(suite.T(), anyContains(events, "not available for skip upgrades"))
	assert.True(suite.T(), anyContains(events, "correct the problem"))
	assert.False(suite.T(), anyContains(events, "restore"), "must not recommend restoring the previous version")
}

func (suite *CSMControllerTestSuite) TestHandleUpgradeFailure_SkipUpgradeWarnsOnlyOnFirstFailure() {
	csm := suite.rollbackCR("false")
	require.NoError(suite.T(), suite.fakeClient.Create(ctx, &csm))
	reconciler := suite.createReconciler()

	reconciler.handleUpgradeFailure(ctx, &csm, operatorConfig, false)

	assert.Empty(suite.T(), drainEvents(reconciler))
}

func (suite *CSMControllerTestSuite) TestHandleUpgradeFailure_NoRollbackWithoutExplicitMarker() {
	csm := suite.rollbackCR("")
	require.NoError(suite.T(), suite.fakeClient.Create(ctx, &csm))
	reconciler := suite.createReconciler()

	reconciler.handleUpgradeFailure(ctx, &csm, operatorConfig, true)

	assert.Contains(suite.T(), suite.storedAnnotations(), preUpgradeSnapshotKey)
	events := drainEvents(reconciler)
	assert.False(suite.T(), anyContains(events, "starting automatic rollback"))
	assert.True(suite.T(), anyContains(events, "no rollback eligibility is recorded"), "the user must be told why nothing was rolled back")

	reconciler.handleUpgradeFailure(ctx, &csm, operatorConfig, false)
	assert.Empty(suite.T(), drainEvents(reconciler), "the event is emitted only on the first failure")
}

// A CR left mid-upgrade by an older operator has a snapshot but no marker. The upgrade policy is
// evaluated for it on the first reconcile and the resulting eligibility is recorded; an in-window
// source keeps the snapshot written by the older operator and stays rollback eligible.
func (suite *CSMControllerTestSuite) TestReconcile_MidUpgradeFromOlderOperatorGetsMarker() {
	sourceCSM, sourceConfig, _ := suite.inWindowUpgrade("powerscale")
	suite.makeFakeCSM(csmName, suite.namespace, true, []csmv1.Module{})

	stored := &csmv1.ContainerStorageModule{}
	require.NoError(suite.T(), suite.fakeClient.Get(ctx, types.NamespacedName{Name: csmName, Namespace: suite.namespace}, stored))
	snapshotSpec := stored.Spec
	snapshotSpec.Driver.ConfigVersion = sourceConfig
	snapshotBytes, err := json.Marshal(snapshotSpec)
	require.NoError(suite.T(), err)

	_, stored.Spec.Driver.ConfigVersion = suite.latestRelease("powerscale")
	stored.Annotations[configVersionKey] = sourceConfig
	stored.Annotations[previouslyAppliedCustomResource] = previouslyAppliedWithVersion(sourceCSM)
	stored.Annotations[preUpgradeSnapshotKey] = string(snapshotBytes)
	require.NotContains(suite.T(), stored.Annotations, upgradeRollbackEligibleKey)
	require.NoError(suite.T(), suite.fakeClient.Update(ctx, stored))

	reconciler := suite.createReconciler()
	_, _ = reconciler.Reconcile(ctx, req)

	annotations := suite.storedAnnotations()
	assert.Equal(suite.T(), "true", annotations[upgradeRollbackEligibleKey])
	assert.Equal(suite.T(), string(snapshotBytes), annotations[preUpgradeSnapshotKey], "the older operator's snapshot must be kept")
}

func (suite *CSMControllerTestSuite) TestHandleUpgradeFailure_EligibleWithoutSnapshotDoesNothing() {
	csm := suite.rollbackCR("true")
	delete(csm.Annotations, preUpgradeSnapshotKey)
	require.NoError(suite.T(), suite.fakeClient.Create(ctx, &csm))
	reconciler := suite.createReconciler()

	reconciler.handleUpgradeFailure(ctx, &csm, operatorConfig, true)

	assert.Empty(suite.T(), drainEvents(reconciler))
}

func (suite *CSMControllerTestSuite) TestClearPreUpgradeSnapshot_ClearsMarkerOfSkipUpgrade() {
	csm := suite.newUpgradeCR("v2.16.0", "")
	csm.Annotations[upgradeRollbackEligibleKey] = "false"
	require.NoError(suite.T(), suite.fakeClient.Create(ctx, &csm))
	reconciler := suite.createReconciler()

	require.NoError(suite.T(), reconciler.clearPreUpgradeSnapshot(ctx, &csm))

	assert.NotContains(suite.T(), suite.storedAnnotations(), upgradeRollbackEligibleKey)
}

func (suite *CSMControllerTestSuite) autoUpgradeCR(specVersion, annotatedConfig string) csmv1.ContainerStorageModule {
	csm := shared.MakeCSM(csmName, suite.namespace, "")
	csm.Spec.Driver.CSIDriverType = csmv1.PowerStore
	csm.Spec.Driver.ConfigVersion = ""
	csm.Spec.Version = specVersion
	csm.Status.State = constants.Succeeded
	csm.ObjectMeta.Finalizers = []string{CSMFinalizerName}
	if annotatedConfig != "" {
		csm.Annotations[configVersionKey] = annotatedConfig
	}
	return csm
}

func (suite *CSMControllerTestSuite) TestHandleAutoUpgrade_SkipUpgradeFromUnlistedRelease() {
	csm := suite.autoUpgradeCR("v1.16.3", "v2.16.0")
	require.NoError(suite.T(), suite.fakeClient.Create(ctx, &csm))
	reconciler := suite.createReconciler()

	upgraded, err := reconciler.handleAutoUpgrade(ctx, &csm, operatorConfig)
	require.NoError(suite.T(), err)
	assert.True(suite.T(), upgraded)

	stored := &csmv1.ContainerStorageModule{}
	require.NoError(suite.T(), suite.fakeClient.Get(ctx, types.NamespacedName{Name: csmName, Namespace: suite.namespace}, stored))
	assert.Equal(suite.T(), shared.CSMVersion, stored.Spec.Version)
}

// authServerAutoUpgradeCR builds a standalone Authorization proxy-server CR: no driver type, with
// spec.version set, which is what spec.upgrade: auto operates on.
func (suite *CSMControllerTestSuite) authServerAutoUpgradeCR(specVersion, annotatedConfig string) csmv1.ContainerStorageModule {
	csm := shared.MakeModuleCSM(csmName, suite.namespace, "")
	csm.Spec.Modules = getAuthProxyServer()
	csm.Spec.Modules[0].ConfigVersion = ""
	csm.Spec.Version = specVersion
	csm.Spec.Upgrade = csmv1.UpgradePolicyAuto
	csm.Status.State = constants.Succeeded
	csm.ObjectMeta.Finalizers = []string{CSMFinalizerName}
	csm.Annotations[configVersionKey] = annotatedConfig
	return csm
}

func (suite *CSMControllerTestSuite) TestHandleAutoUpgrade_StandaloneAuthorizationProxyServerSkipUpgrade() {
	floorConfig := suite.releases().SkipUpgradeFloorConfigVersion("authorization-proxy-server")
	require.NotEmpty(suite.T(), floorConfig)
	csm := suite.authServerAutoUpgradeCR("v1.16.3", floorConfig)
	require.NoError(suite.T(), suite.fakeClient.Create(ctx, &csm))
	reconciler := suite.createReconciler()

	upgraded, err := reconciler.handleAutoUpgrade(ctx, &csm, operatorConfig)
	require.NoError(suite.T(), err)
	assert.True(suite.T(), upgraded)

	stored := &csmv1.ContainerStorageModule{}
	require.NoError(suite.T(), suite.fakeClient.Get(ctx, types.NamespacedName{Name: csmName, Namespace: suite.namespace}, stored))
	assert.Equal(suite.T(), shared.CSMVersion, stored.Spec.Version)
	assert.True(suite.T(), anyContains(drainEvents(reconciler), "Auto-upgrade initiated"))
}

func (suite *CSMControllerTestSuite) TestHandleAutoUpgrade_StandaloneAuthorizationProxyServerBelowFloorIsBlocked() {
	csm := suite.authServerAutoUpgradeCR("v1.15.0", "v2.3.0")
	require.NoError(suite.T(), suite.fakeClient.Create(ctx, &csm))
	reconciler := suite.createReconciler()

	upgraded, err := reconciler.handleAutoUpgrade(ctx, &csm, operatorConfig)
	require.NoError(suite.T(), err)
	assert.False(suite.T(), upgraded)

	stored := &csmv1.ContainerStorageModule{}
	require.NoError(suite.T(), suite.fakeClient.Get(ctx, types.NamespacedName{Name: csmName, Namespace: suite.namespace}, stored))
	assert.Equal(suite.T(), "v1.15.0", stored.Spec.Version)
	events := drainEvents(reconciler)
	assert.True(suite.T(), anyContains(events, "manually upgrade"))
	assert.False(suite.T(), anyContains(events, "no version mapping found"))
}

func (suite *CSMControllerTestSuite) TestHandleAutoUpgrade_StandaloneAuthorizationProxyServerAlreadyLatest() {
	_, latestConfig := suite.latestRelease("authorization-proxy-server")
	csm := suite.authServerAutoUpgradeCR(shared.CSMVersion, latestConfig)
	reconciler := suite.createReconciler()

	upgraded, err := reconciler.handleAutoUpgrade(ctx, &csm, operatorConfig)
	require.NoError(suite.T(), err)
	assert.False(suite.T(), upgraded)
	assert.Empty(suite.T(), drainEvents(reconciler))
}

func (suite *CSMControllerTestSuite) TestHandleAutoUpgrade_NoDriverAndNoAuthorizationServerStillErrors() {
	csm := shared.MakeModuleCSM(csmName, suite.namespace, "")
	csm.Spec.Modules = getAuthModule()
	csm.Spec.Version = "v1.16.3"
	csm.Status.State = constants.Succeeded
	reconciler := suite.createReconciler()

	upgraded, err := reconciler.handleAutoUpgrade(ctx, &csm, operatorConfig)
	require.Error(suite.T(), err, "a CR with neither a driver nor the proxy server has no entity to upgrade")
	assert.False(suite.T(), upgraded)
}

func (suite *CSMControllerTestSuite) TestHandleAutoUpgrade_BelowFloorIsBlockedWithGuidance() {
	csm := suite.autoUpgradeCR("v1.15.0", "v2.15.0")
	require.NoError(suite.T(), suite.fakeClient.Create(ctx, &csm))
	reconciler := suite.createReconciler()

	upgraded, err := reconciler.handleAutoUpgrade(ctx, &csm, operatorConfig)
	require.NoError(suite.T(), err)
	assert.False(suite.T(), upgraded)

	stored := &csmv1.ContainerStorageModule{}
	require.NoError(suite.T(), suite.fakeClient.Get(ctx, types.NamespacedName{Name: csmName, Namespace: suite.namespace}, stored))
	assert.Equal(suite.T(), "v1.15.0", stored.Spec.Version)
	events := drainEvents(reconciler)
	assert.True(suite.T(), anyContains(events, "v1.16.0"))
	assert.True(suite.T(), anyContains(events, "manually upgrade"))
}

func (suite *CSMControllerTestSuite) TestHandleAutoUpgrade_SkipsWhenSkipUpgradeInProgress() {
	csm := suite.autoUpgradeCR("v1.16.3", "v2.16.0")
	csm.Annotations[upgradeRollbackEligibleKey] = "false"

	reconciler := suite.createReconciler()
	upgraded, err := reconciler.handleAutoUpgrade(ctx, &csm, operatorConfig)
	require.NoError(suite.T(), err)
	assert.False(suite.T(), upgraded)
}

func (suite *CSMControllerTestSuite) TestHandleAutoUpgrade_PowerScaleUsesPowerScaleEntity() {
	csm := suite.autoUpgradeCR("v1.16.3", "v2.16.0")
	csm.Spec.Driver.CSIDriverType = csmv1.PowerScale
	require.NoError(suite.T(), suite.fakeClient.Create(ctx, &csm))
	reconciler := suite.createReconciler()

	upgraded, err := reconciler.handleAutoUpgrade(ctx, &csm, operatorConfig)
	require.NoError(suite.T(), err)
	assert.True(suite.T(), upgraded)
}

func (suite *CSMControllerTestSuite) reconcileUpgrade(oldConfig, previouslyApplied string) map[string]string {
	suite.makeFakeCSM(csmName, suite.namespace, true, []csmv1.Module{})

	stored := &csmv1.ContainerStorageModule{}
	require.NoError(suite.T(), suite.fakeClient.Get(ctx, types.NamespacedName{Name: csmName, Namespace: suite.namespace}, stored))
	stored.Annotations[configVersionKey] = oldConfig
	stored.Annotations[previouslyAppliedCustomResource] = previouslyApplied
	// makeFakeCSM builds a PowerScale CR; target the latest PowerScale config of the release file.
	_, stored.Spec.Driver.ConfigVersion = suite.latestRelease("powerscale")
	require.NoError(suite.T(), suite.fakeClient.Update(ctx, stored))

	reconciler := suite.createReconciler()
	_, _ = reconciler.Reconcile(ctx, req)
	return suite.storedAnnotations()
}

func (suite *CSMControllerTestSuite) TestReconcile_SkipUpgradeCreatesNoSnapshotAndIsNotRollbackEligible() {
	annotations := suite.reconcileUpgrade("v2.16.0", previouslyAppliedWithVersion("v1.16.3"))

	assert.NotContains(suite.T(), annotations, preUpgradeSnapshotKey)
	assert.Equal(suite.T(), "false", annotations[upgradeRollbackEligibleKey])
}

func (suite *CSMControllerTestSuite) TestReconcile_InWindowUpgradeCreatesSnapshotAndIsRollbackEligible() {
	sourceCSM, sourceConfig, _ := suite.inWindowUpgrade("powerscale")
	annotations := suite.reconcileUpgrade(sourceConfig, previouslyAppliedWithVersion(sourceCSM))

	assert.Contains(suite.T(), annotations, preUpgradeSnapshotKey)
	assert.Equal(suite.T(), "true", annotations[upgradeRollbackEligibleKey])
}

// A skip upgrade whose sync fails after SyncCSM rewrote the previously applied configuration to the
// target version must be accepted again on retry; the retry must not read the target as its own
// source and reject the CR because the old config version is below minUpgradeFrom.
func (suite *CSMControllerTestSuite) TestReconcile_SkipUpgradeRetryAfterPartialSyncIsAccepted() {
	latestCSM, latestConfig := suite.latestRelease("powerscale")
	floorConfig := suite.releases().SkipUpgradeFloorConfigVersion("powerscale")
	require.NotEmpty(suite.T(), floorConfig)

	suite.makeFakeCSM(csmName, suite.namespace, true, []csmv1.Module{})
	key := types.NamespacedName{Name: csmName, Namespace: suite.namespace}
	stored := &csmv1.ContainerStorageModule{}
	require.NoError(suite.T(), suite.fakeClient.Get(ctx, key, stored))
	stored.Spec.Version = latestCSM
	stored.Spec.Driver.ConfigVersion = ""
	stored.Annotations[configVersionKey] = floorConfig
	stored.Annotations[previouslyAppliedCustomResource] = previouslyAppliedWithVersion("v1.16.3")
	require.NoError(suite.T(), suite.fakeClient.Update(ctx, stored))

	// First reconcile: the skip upgrade is accepted, then applying the driver fails after
	// SyncCSM saved the previously applied configuration.
	apiFailFunc = func(method string, obj runtime.Object) error {
		if dp, ok := obj.(*appsv1.Deployment); ok && method == "Create" && strings.Contains(dp.Name, "controller") {
			return errors.New("injected sync error after the previously applied configuration was saved")
		}
		return nil
	}
	defer func() { apiFailFunc = nil }()

	reconciler := suite.createReconciler()
	_, err := reconciler.Reconcile(ctx, req)
	require.Error(suite.T(), err)

	require.NoError(suite.T(), suite.fakeClient.Get(ctx, key, stored))
	require.Equal(suite.T(), "false", stored.Annotations[upgradeRollbackEligibleKey], "the skip upgrade must have been accepted")
	require.Equal(suite.T(), latestCSM, operatorutils.GetPreviouslyAppliedVersion(stored),
		"precondition: the failed sync rewrote the previously applied version to the target")
	require.Equal(suite.T(), floorConfig, stored.Annotations[configVersionKey],
		"precondition: the config version annotation only advances after a successful sync")

	// Retry once the cause is fixed.
	apiFailFunc = nil
	_, err = reconciler.Reconcile(ctx, req)
	require.NoError(suite.T(), err, "the retry of an accepted skip upgrade must not be rejected")

	require.NoError(suite.T(), suite.fakeClient.Get(ctx, key, stored))
	assert.Equal(suite.T(), latestConfig, stored.Annotations[configVersionKey], "the upgrade must complete on retry")
	assert.NotContains(suite.T(), stored.Annotations, preUpgradeSnapshotKey)
	assert.Equal(suite.T(), "false", stored.Annotations[upgradeRollbackEligibleKey])
}

func (suite *CSMControllerTestSuite) TestReconcile_BelowFloorIsRejectedWithoutSnapshot() {
	annotations := suite.reconcileUpgrade("v2.15.0", previouslyAppliedWithVersion("v1.15.0"))

	assert.NotContains(suite.T(), annotations, preUpgradeSnapshotKey)
	assert.NotContains(suite.T(), annotations, upgradeRollbackEligibleKey)

	stored := &csmv1.ContainerStorageModule{}
	require.NoError(suite.T(), suite.fakeClient.Get(ctx, types.NamespacedName{Name: csmName, Namespace: suite.namespace}, stored))
	assert.Equal(suite.T(), constants.Failed, stored.Status.State)
}

func (suite *CSMControllerTestSuite) TestHandlePodsUpdate_CapsStatusForSkipUpgradeMarker() {
	suite.makeFakeCSM(csmName, suite.namespace, true, []csmv1.Module{})
	reconciler := suite.createReconciler()

	storedCSM := &csmv1.ContainerStorageModule{}
	require.NoError(suite.T(), suite.fakeClient.Get(ctx, types.NamespacedName{Name: csmName, Namespace: suite.namespace}, storedCSM))
	storedCSM.Annotations[upgradeRollbackEligibleKey] = "false"
	storedCSM.Status.State = constants.Succeeded
	require.NoError(suite.T(), suite.fakeClient.Update(ctx, storedCSM))

	pod := shared.MakePod("test-pod", suite.namespace)
	pod.Labels[constants.CsmLabel] = csmName
	pod.Labels[constants.CsmNamespaceLabel] = suite.namespace
	pod.Status.Phase = corev1.PodRunning

	reconciler.handlePodsUpdate(nil, &pod)

	stored := &csmv1.ContainerStorageModule{}
	require.NoError(suite.T(), suite.fakeClient.Get(ctx, types.NamespacedName{Name: csmName, Namespace: suite.namespace}, stored))
	assert.NotEqual(suite.T(), constants.Succeeded, stored.Status.State, "status must stay capped while a skip upgrade is in progress")
}

func (suite *CSMControllerTestSuite) TestReconcile_AutoUpgradeRunsBeforeVersionResolution() {
	// v1.16.3 is no longer listed in csm-releases.yaml, so resolving it would fail;
	// auto-upgrade must move the CR to the latest release before that happens.
	csm := suite.autoUpgradeCR("v1.16.3", "v2.16.0")
	csm.Spec.Upgrade = csmv1.UpgradePolicyAuto
	require.NoError(suite.T(), suite.fakeClient.Create(ctx, &csm))

	reconciler := suite.createReconciler()
	result, err := reconciler.Reconcile(ctx, req)
	require.NoError(suite.T(), err)
	assert.True(suite.T(), result.Requeue)

	stored := &csmv1.ContainerStorageModule{}
	require.NoError(suite.T(), suite.fakeClient.Get(ctx, types.NamespacedName{Name: csmName, Namespace: suite.namespace}, stored))
	assert.Equal(suite.T(), shared.CSMVersion, stored.Spec.Version)
	assert.True(suite.T(), anyContains(drainEvents(reconciler), "Auto-upgrade initiated"))
}

func (suite *CSMControllerTestSuite) TestReconcile_ManualPolicyDoesNotAutoUpgrade() {
	csm := suite.autoUpgradeCR("v1.16.3", "v2.16.0")
	csm.Spec.Upgrade = csmv1.UpgradePolicyManual
	require.NoError(suite.T(), suite.fakeClient.Create(ctx, &csm))

	reconciler := suite.createReconciler()
	_, _ = reconciler.Reconcile(ctx, req)

	stored := &csmv1.ContainerStorageModule{}
	require.NoError(suite.T(), suite.fakeClient.Get(ctx, types.NamespacedName{Name: csmName, Namespace: suite.namespace}, stored))
	assert.Equal(suite.T(), "v1.16.3", stored.Spec.Version)
}
