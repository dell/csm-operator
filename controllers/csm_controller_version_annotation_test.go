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

package controllers

import (
	"context"
	"testing"

	csmv1 "github.com/dell/csm-operator/api/v1"
	operatorutils "github.com/dell/csm-operator/pkg/operatorutils"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
)

func versionedPowerStoreCR(csmVersion string) *csmv1.ContainerStorageModule {
	return &csmv1.ContainerStorageModule{
		ObjectMeta: metav1.ObjectMeta{Name: "powerstore", Namespace: "test"},
		Spec: csmv1.ContainerStorageModuleSpec{
			Version: csmVersion,
			Driver:  csmv1.Driver{CSIDriverType: csmv1.PowerStore},
		},
	}
}

func TestApplyConfigVersionAnnotationsFromUsesSyncedSpec(t *testing.T) {
	ctx := context.Background()
	op := operatorutils.OperatorConfig{ConfigDirectory: "../operatorconfig"}

	oldCR := versionedPowerStoreCR("v1.18.1")
	newCR := versionedPowerStoreCR("v1.19.0")
	oldConfigVersion, err := operatorutils.GetVersion(ctx, oldCR, op)
	require.NoError(t, err)
	newConfigVersion, err := operatorutils.GetVersion(ctx, newCR, op)
	require.NoError(t, err)
	require.NotEqual(t, oldConfigVersion, newConfigVersion)

	t.Run("spec modified during sync keeps the synced version so the next reconcile detects the upgrade", func(t *testing.T) {
		// latest is what the API server holds now (already the new spec); old is what was synced.
		latest := newCR.DeepCopy()
		synced := oldCR.DeepCopy()

		changed := applyConfigVersionAnnotationsFrom(ctx, latest, synced, op)
		assert.True(t, changed)
		assert.Equal(t, oldConfigVersion, latest.Annotations[configVersionKey])
		assert.Equal(t, "v1.18.1", latest.Annotations[CSMVersionKey])

		// The next reconcile sees the new spec against the old annotation: an upgrade.
		assert.True(t, operatorutils.IsUpgradeInProgress(ctx, latest, op))
	})

	t.Run("unmodified spec stamps its own version", func(t *testing.T) {
		latest := newCR.DeepCopy()
		changed := applyConfigVersionAnnotations(ctx, latest, op)
		assert.True(t, changed)
		assert.Equal(t, newConfigVersion, latest.Annotations[configVersionKey])
		assert.Equal(t, "v1.19.0", latest.Annotations[CSMVersionKey])
		assert.False(t, operatorutils.IsUpgradeInProgress(ctx, latest, op))
	})

	t.Run("existing annotation is left alone when synced version matches", func(t *testing.T) {
		latest := oldCR.DeepCopy()
		latest.Annotations = map[string]string{configVersionKey: oldConfigVersion}
		assert.False(t, applyConfigVersionAnnotationsFrom(ctx, latest, oldCR.DeepCopy(), op))
		assert.Equal(t, oldConfigVersion, latest.Annotations[configVersionKey])
	})

	t.Run("unresolvable synced version does not annotate", func(t *testing.T) {
		latest := newCR.DeepCopy()
		synced := versionedPowerStoreCR("v0.0.1")
		assert.False(t, applyConfigVersionAnnotationsFrom(ctx, latest, synced, op))
		assert.NotContains(t, latest.Annotations, configVersionKey)
	})
}
