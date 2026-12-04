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

package steps

import (
	"encoding/json"
	"strings"
	"testing"

	csmv1 "github.com/dell/csm-operator/api/v1"
	"github.com/dell/csm-operator/pkg/constants"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
)

const (
	testTargetVersion = "v1.19.0"
	testTargetConfig  = "v2.19.0"
	testSourceVersion = "v1.16.3"
)

func liveSkipUpgradeCR() *csmv1.ContainerStorageModule {
	forceRemove := true
	return &csmv1.ContainerStorageModule{
		ObjectMeta: metav1.ObjectMeta{
			Name:      "powerstore",
			Namespace: "powerstore",
			Annotations: map[string]string{
				configVersionAnnotation:                            testTargetConfig,
				csmVersionAnnotation:                               testTargetVersion,
				previouslyAppliedAnnotation:                        `{"spec":{"version":"v1.18.1"}}`,
				"kubectl.kubernetes.io/last-applied-configuration": "{}",
			},
			ManagedFields: []metav1.ManagedFieldsEntry{{Manager: "kubectl"}},
		},
		Spec: csmv1.ContainerStorageModuleSpec{
			Version: testTargetVersion,
			Driver: csmv1.Driver{
				CSIDriverType:     csmv1.PowerStore,
				ForceRemoveDriver: &forceRemove,
			},
			Modules: []csmv1.Module{{Name: csmv1.Replication, Enabled: true}},
		},
		Status: csmv1.ContainerStorageModuleStatus{State: constants.Succeeded},
	}
}

func TestPreviouslyAppliedSnapshotIsTheFullCRWithTheSourceVersion(t *testing.T) {
	live := liveSkipUpgradeCR()

	out, err := previouslyAppliedSnapshot(live, testSourceVersion)
	if err != nil {
		t.Fatalf("previouslyAppliedSnapshot() error = %v", err)
	}

	var applied csmv1.ContainerStorageModule
	if err := json.Unmarshal([]byte(out), &applied); err != nil {
		t.Fatalf("snapshot is not a CR: %v", err)
	}
	if applied.Spec.Version != testSourceVersion {
		t.Errorf("spec.version = %q, want %q", applied.Spec.Version, testSourceVersion)
	}
	if applied.Spec.Driver.CSIDriverType != csmv1.PowerStore {
		t.Errorf("driver type = %q, the rest of the spec must be preserved", applied.Spec.Driver.CSIDriverType)
	}
	if applied.Spec.Driver.ForceRemoveDriver == nil || !*applied.Spec.Driver.ForceRemoveDriver {
		t.Errorf("forceRemoveDriver must keep the live value")
	}
	if len(applied.Spec.Modules) != 1 || applied.Spec.Modules[0].Name != csmv1.Replication {
		t.Errorf("modules = %+v, want the live modules so no module looks removed", applied.Spec.Modules)
	}
	if applied.Status.State != "" {
		t.Errorf("status must not be recorded, got state %q", applied.Status.State)
	}
	if len(applied.ManagedFields) != 0 {
		t.Errorf("managed fields must not be recorded")
	}
	for _, key := range []string{previouslyAppliedAnnotation, "kubectl.kubernetes.io/last-applied-configuration"} {
		if _, exists := applied.Annotations[key]; exists {
			t.Errorf("annotation %s must not be nested in the snapshot", key)
		}
	}
	if applied.Annotations[configVersionAnnotation] != testTargetConfig {
		t.Errorf("other annotations must be kept")
	}
}

func TestPreviouslyAppliedSnapshotDoesNotModifyTheLiveCR(t *testing.T) {
	live := liveSkipUpgradeCR()

	if _, err := previouslyAppliedSnapshot(live, testSourceVersion); err != nil {
		t.Fatalf("previouslyAppliedSnapshot() error = %v", err)
	}

	if live.Spec.Version != testTargetVersion {
		t.Errorf("live spec.version changed to %q", live.Spec.Version)
	}
	if _, exists := live.Annotations[previouslyAppliedAnnotation]; !exists {
		t.Errorf("live previously applied annotation was removed")
	}
	if live.Status.State != constants.Succeeded || len(live.ManagedFields) != 1 {
		t.Errorf("live status or managed fields were cleared")
	}
}

func completedSkipUpgradeCR() *csmv1.ContainerStorageModule {
	live := liveSkipUpgradeCR()
	live.Annotations[previouslyAppliedAnnotation] = `{"spec":{"version":"` + testTargetVersion + `"}}`
	return live
}

func TestCheckSkipUpgradeCompleted(t *testing.T) {
	tests := []struct {
		name    string
		mutate  func(*csmv1.ContainerStorageModule)
		wantErr string
	}{
		{name: "completed upgrade", mutate: func(*csmv1.ContainerStorageModule) {}},
		{
			name:    "operator has not bumped spec.version yet (auto-upgrade)",
			mutate:  func(cr *csmv1.ContainerStorageModule) { cr.Spec.Version = testSourceVersion },
			wantErr: "spec.version",
		},
		{
			name:    "config version annotation still the spoofed one",
			mutate:  func(cr *csmv1.ContainerStorageModule) { cr.Annotations[configVersionAnnotation] = "v2.16.0" },
			wantErr: configVersionAnnotation,
		},
		{
			name:    "CSM version annotation still the spoofed one",
			mutate:  func(cr *csmv1.ContainerStorageModule) { cr.Annotations[csmVersionAnnotation] = testSourceVersion },
			wantErr: csmVersionAnnotation,
		},
		{
			name: "sync has not rewritten the previously applied version",
			mutate: func(cr *csmv1.ContainerStorageModule) {
				cr.Annotations[previouslyAppliedAnnotation] = `{"spec":{"version":"` + testSourceVersion + `"}}`
			},
			wantErr: "previously applied version",
		},
		{
			name:    "not Succeeded yet",
			mutate:  func(cr *csmv1.ContainerStorageModule) { cr.Status.State = constants.Pending },
			wantErr: "expected Succeeded",
		},
		{
			name:    "snapshot present",
			mutate:  func(cr *csmv1.ContainerStorageModule) { cr.Annotations[preUpgradeSnapshotAnnotation] = "{}" },
			wantErr: "PreUpgradeSnapshot",
		},
		{
			name:    "rollback marker left behind",
			mutate:  func(cr *csmv1.ContainerStorageModule) { cr.Annotations[upgradeRollbackEligibleAnnotation] = "false" },
			wantErr: upgradeRollbackEligibleAnnotation,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			cr := completedSkipUpgradeCR()
			tt.mutate(cr)

			err := checkSkipUpgradeCompleted(cr, testTargetVersion, testTargetConfig)

			if tt.wantErr == "" {
				if err != nil {
					t.Fatalf("checkSkipUpgradeCompleted() unexpected error: %v", err)
				}
				return
			}
			if err == nil || !strings.Contains(err.Error(), tt.wantErr) {
				t.Fatalf("checkSkipUpgradeCompleted() error = %v, want it to mention %q", err, tt.wantErr)
			}
		})
	}
}

func TestCheckSkipUpgradeCompletedRejectsACRThatWasNeverReconciled(t *testing.T) {
	// A freshly spoofed CR is Succeeded with no snapshot and no marker, exactly like a completed
	// one; only the version evidence can tell them apart.
	spoofed := liveSkipUpgradeCR()
	spoofed.Annotations[configVersionAnnotation] = "v2.16.0"
	spoofed.Annotations[csmVersionAnnotation] = testSourceVersion
	spoofed.Annotations[previouslyAppliedAnnotation] = `{"spec":{"version":"` + testSourceVersion + `"}}`

	if err := checkSkipUpgradeCompleted(spoofed, testTargetVersion, testTargetConfig); err == nil {
		t.Fatal("a spoofed CR the operator has not reconciled must not count as a completed upgrade")
	}
}

func TestSpoofedSource(t *testing.T) {
	cr := liveSkipUpgradeCR()
	t.Cleanup(func() { spoofedSources.Delete(spoofedSourceKey(cr)) })

	if got := spoofedSource(cr); got != "v1.18.1" {
		t.Errorf("without a simulate step spoofedSource() = %q, want the previously applied version v1.18.1", got)
	}

	spoofedSources.Store(spoofedSourceKey(cr), testSourceVersion)
	cr.Annotations[previouslyAppliedAnnotation] = `{"spec":{"version":"` + testTargetVersion + `"}}`
	if got := spoofedSource(cr); got != testSourceVersion {
		t.Errorf("spoofedSource() = %q, want the remembered source %q even after the operator rewrote the annotation", got, testSourceVersion)
	}
}
