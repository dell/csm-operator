//  Copyright © 2026 Dell Inc. or its subsidiaries. All Rights Reserved.
//
//  Licensed under the Apache License, Version 2.0 (the "License");
//  you may not use this file except in compliance with the License.
//  You may obtain a copy of the License at
//       http://www.apache.org/licenses/LICENSE-2.0
//  Unless required by applicable law or agreed to in writing, software
//  distributed under the License is distributed on an "AS IS" BASIS,
//  WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied.
//  See the License for the specific language governing permissions and
//  limitations under the License.

package operatorutils

import (
	"context"
	"os"
	"path/filepath"
	"testing"

	csmv1 "github.com/dell/csm-operator/api/v1"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
)

const upgradePolicyReleases = `upgradePolicy:
  skipUpgradeFloor: v1.16.0
  skipUpgradeFloorConfigVersions:
    powerflex: v2.16.0
    authorization-proxy-server: v2.4.0
v1.19.0:
  powerflex:
    version: v2.19.0
    minUpgradeFrom: v2.17.0
  authorization-proxy-server:
    version: v2.7.0
    minUpgradeFrom: v2.5.0
v1.18.0:
  powerflex:
    version: v2.18.0
    minUpgradeFrom: v2.16.0
  authorization-proxy-server:
    version: v2.6.0
    minUpgradeFrom: v2.4.0
v1.17.0:
  powerflex:
    version: v2.17.0
    minUpgradeFrom: v2.15.0
  authorization-proxy-server:
    version: v2.5.0
    minUpgradeFrom: v2.3.0
`

const noPolicyReleases = `v1.19.0:
  powerflex:
    version: v2.19.0
    minUpgradeFrom: v2.17.0
v1.18.0:
  powerflex:
    version: v2.18.0
    minUpgradeFrom: v2.16.0
`

func writeReleases(t *testing.T, content string) OperatorConfig {
	t.Helper()
	dir := t.TempDir()
	require.NoError(t, os.MkdirAll(filepath.Join(dir, "common"), 0o755))
	require.NoError(t, os.WriteFile(filepath.Join(dir, "common", "csm-releases.yaml"), []byte(content), 0o600))
	return OperatorConfig{ConfigDirectory: dir}
}

func TestEvaluateUpgrade(t *testing.T) {
	ctx := context.Background()
	op := writeReleases(t, upgradePolicyReleases)
	noPolicyOp := writeReleases(t, noPolicyReleases)

	tests := []struct {
		name          string
		op            OperatorConfig
		component     csmv1.DriverType
		auth          bool
		sourceCSM     string
		oldConfig     string
		newConfig     string
		wantAllowed   bool
		wantSkip      bool
		wantRollback  bool
		wantErrSubstr string
	}{
		{name: "source below floor is rejected with guidance", op: op, component: csmv1.PowerFlex,
			sourceCSM: "v1.15.1", oldConfig: "v2.15.1", newConfig: "v2.19.0",
			wantErrSubstr: "v1.16.0"},
		{name: "source at floor outside window is a skip upgrade", op: op, component: csmv1.PowerFlex,
			sourceCSM: "v1.16.0", oldConfig: "v2.16.0", newConfig: "v2.19.0",
			wantAllowed: true, wantSkip: true},
		{name: "unlisted patch above floor outside window is a skip upgrade", op: op, component: csmv1.PowerFlex,
			sourceCSM: "v1.16.3", oldConfig: "v2.16.1", newConfig: "v2.19.0",
			wantAllowed: true, wantSkip: true},
		{name: "source in window n-2 is validated and rollback eligible", op: op, component: csmv1.PowerFlex,
			sourceCSM: "v1.17.0", oldConfig: "v2.17.0", newConfig: "v2.19.0",
			wantAllowed: true, wantRollback: true},
		{name: "source in window n-1 is validated and rollback eligible", op: op, component: csmv1.PowerFlex,
			sourceCSM: "v1.18.0", oldConfig: "v2.18.0", newConfig: "v2.19.0",
			wantAllowed: true, wantRollback: true},
		{name: "source in window failing minUpgradeFrom is rejected", op: op, component: csmv1.PowerFlex,
			sourceCSM: "v1.17.0", oldConfig: "v2.16.5", newConfig: "v2.19.0",
			wantErrSubstr: "not valid"},
		{name: "unparsable source version is an error", op: op, component: csmv1.PowerFlex,
			sourceCSM: "garbage", oldConfig: "v2.17.0", newConfig: "v2.19.0",
			wantErrSubstr: "garbage"},
		{name: "known source outside window needs no source config version", op: op, component: csmv1.PowerFlex,
			sourceCSM: "v1.16.3", oldConfig: "", newConfig: "v2.19.0",
			wantAllowed: true, wantSkip: true},
		{name: "known source below floor needs no source config version", op: op, component: csmv1.PowerFlex,
			sourceCSM: "v1.15.0", oldConfig: "", newConfig: "v2.19.0",
			wantErrSubstr: "v1.16.0"},
		{name: "known source in window without source config version is rejected", op: op, component: csmv1.PowerFlex,
			sourceCSM: "v1.18.0", oldConfig: "", newConfig: "v2.19.0",
			wantErrSubstr: "no upgrade path"},
		{name: "same config version is a modification", op: op, component: csmv1.PowerFlex,
			sourceCSM: "v1.19.0", oldConfig: "v2.19.0", newConfig: "v2.19.0",
			wantAllowed: true},
		{name: "downgrade keeps legacy validation", op: op, component: csmv1.PowerFlex,
			sourceCSM: "v1.19.0", oldConfig: "v2.19.0", newConfig: "v2.18.0",
			wantAllowed: true, wantRollback: true},
		{name: "config-only below floor is rejected", op: op, component: csmv1.PowerFlex,
			oldConfig: "v2.15.0", newConfig: "v2.19.0",
			wantErrSubstr: "v1.16.0"},
		{name: "config-only at floor is a skip upgrade", op: op, component: csmv1.PowerFlex,
			oldConfig: "v2.16.0", newConfig: "v2.19.0",
			wantAllowed: true, wantSkip: true},
		{name: "config-only unlisted config above floor is a skip upgrade", op: op, component: csmv1.PowerFlex,
			oldConfig: "v2.16.1", newConfig: "v2.19.0",
			wantAllowed: true, wantSkip: true},
		{name: "config-only in window is validated and rollback eligible", op: op, component: csmv1.PowerFlex,
			oldConfig: "v2.17.0", newConfig: "v2.19.0",
			wantAllowed: true, wantRollback: true},
		{name: "authorization below floor is rejected", op: op, auth: true,
			oldConfig: "v2.3.0", newConfig: "v2.7.0", wantErrSubstr: "v1.16.0"},
		{name: "authorization at floor is a skip upgrade", op: op, auth: true,
			oldConfig: "v2.4.0", newConfig: "v2.7.0", wantAllowed: true, wantSkip: true},
		{name: "authorization in window is rollback eligible", op: op, auth: true,
			oldConfig: "v2.5.0", newConfig: "v2.7.0", wantAllowed: true, wantRollback: true},
		{name: "no policy falls back to legacy validation (allowed)", op: noPolicyOp, component: csmv1.PowerFlex,
			sourceCSM: "v1.17.0", oldConfig: "v2.17.0", newConfig: "v2.19.0",
			wantAllowed: true, wantRollback: true},
		{name: "no policy falls back to legacy validation (rejected)", op: noPolicyOp, component: csmv1.PowerFlex,
			sourceCSM: "v1.15.0", oldConfig: "v2.15.0", newConfig: "v2.19.0",
			wantErrSubstr: "not valid"},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var (
				decision UpgradeDecision
				err      error
			)
			if tt.auth {
				decision, err = EvaluateUpgrade(ctx, tt.sourceCSM, tt.oldConfig, tt.newConfig, csmv1.Authorization, tt.op)
			} else {
				decision, err = EvaluateUpgrade(ctx, tt.sourceCSM, tt.oldConfig, tt.newConfig, tt.component, tt.op)
			}
			if tt.wantErrSubstr != "" {
				require.Error(t, err)
				assert.Contains(t, err.Error(), tt.wantErrSubstr)
				assert.False(t, decision.Allowed)
				assert.NotEmpty(t, decision.Reason)
				return
			}
			require.NoError(t, err)
			assert.Equal(t, tt.wantAllowed, decision.Allowed)
			assert.Equal(t, tt.wantSkip, decision.SkipUpgrade)
			assert.Equal(t, tt.wantRollback, decision.RollbackEligible)
		})
	}
}

func TestEvaluateUpgradeBelowFloorGuidance(t *testing.T) {
	op := writeReleases(t, upgradePolicyReleases)

	_, err := EvaluateUpgrade(context.Background(), "v1.15.1", "v2.15.1", "v2.19.0", csmv1.PowerFlex, op)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "manually upgrade")
	assert.Contains(t, err.Error(), "v1.15.1")
}

func TestEvaluateUpgradeMissingReleasesFile(t *testing.T) {
	_, err := EvaluateUpgrade(context.Background(), "v1.16.0", "v2.16.0", "v2.19.0", csmv1.PowerFlex,
		OperatorConfig{ConfigDirectory: t.TempDir()})
	assert.Error(t, err)
}

func TestGetPreviouslyAppliedVersion(t *testing.T) {
	cr := func(annotations map[string]string) *csmv1.ContainerStorageModule {
		return &csmv1.ContainerStorageModule{ObjectMeta: metav1.ObjectMeta{Annotations: annotations}}
	}

	assert.Equal(t, "v1.16.0", GetPreviouslyAppliedVersion(cr(map[string]string{
		PreviouslyAppliedConfigurationKey: `{"spec":{"version":"v1.16.0"}}`,
	})))
	assert.Empty(t, GetPreviouslyAppliedVersion(cr(map[string]string{
		PreviouslyAppliedConfigurationKey: `{"spec":{"driver":{"configVersion":"v2.15.0"}}}`,
	})))
	assert.Empty(t, GetPreviouslyAppliedVersion(cr(map[string]string{PreviouslyAppliedConfigurationKey: "not-json"})))
	assert.Empty(t, GetPreviouslyAppliedVersion(cr(map[string]string{PreviouslyAppliedConfigurationKey: ""})))
	assert.Empty(t, GetPreviouslyAppliedVersion(cr(nil)))
}

func TestUpgradeInProgressMarker(t *testing.T) {
	assert.False(t, HasUpgradeInProgressMarker(nil))
	assert.False(t, HasUpgradeInProgressMarker(map[string]string{"other": "x"}))
	assert.True(t, HasUpgradeInProgressMarker(map[string]string{preUpgradeSnapshotKey: "{}"}))
	assert.True(t, HasUpgradeInProgressMarker(map[string]string{UpgradeRollbackEligibleKey: "false"}))
	assert.True(t, HasUpgradeInProgressMarker(map[string]string{UpgradeRollbackEligibleKey: "true"}))
}
