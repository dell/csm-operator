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
	"errors"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime/schema"
	crclient "sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"
	"sigs.k8s.io/controller-runtime/pkg/client/interceptor"
)

const loadTestNamespace = "csm-test-ns"

func allowlistConfigMap(data map[string]string) *corev1.ConfigMap {
	return &corev1.ConfigMap{
		ObjectMeta: metav1.ObjectMeta{Name: ImageAllowlistConfigMapName, Namespace: loadTestNamespace},
		Data:       data,
	}
}

// clientFailingGet returns a client holding objs whose every Get fails with getErr.
func clientFailingGet(getErr error, objs ...crclient.Object) crclient.Client {
	return fake.NewClientBuilder().WithObjects(objs...).WithInterceptorFuncs(interceptor.Funcs{
		Get: func(_ context.Context, _ crclient.WithWatch, _ crclient.ObjectKey, _ crclient.Object, _ ...crclient.GetOption) error {
			return getErr
		},
	}).Build()
}

// A failure to read the allowlist ConfigMap other than NotFound must fail closed: return the
// error and no config, never the broad built-in defaults.
func TestLoadImageAllowlist_NonNotFoundErrorFailsClosed(t *testing.T) {
	configMapGR := schema.GroupResource{Resource: "configmaps"}
	tests := []struct {
		name   string
		getErr error
		isErr  func(error) bool
	}{
		{"forbidden", apierrors.NewForbidden(configMapGR, ImageAllowlistConfigMapName, errors.New("rbac denied")), apierrors.IsForbidden},
		{"internal error", apierrors.NewInternalError(errors.New("etcd unavailable")), apierrors.IsInternalError},
		{"service unavailable", apierrors.NewServiceUnavailable("apiserver overloaded"), apierrors.IsServiceUnavailable},
		{"server timeout", apierrors.NewServerTimeout(configMapGR, "get", 1), apierrors.IsServerTimeout},
		{"unauthorized", apierrors.NewUnauthorized("token expired"), apierrors.IsUnauthorized},
		{"non-API error", errors.New("connection refused"), func(error) bool { return true }},
		{"context deadline exceeded", context.DeadlineExceeded, func(err error) bool { return errors.Is(err, context.DeadlineExceeded) }},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// A hardened (narrow) allowlist exists in the cluster but cannot be read: the
			// operator must not substitute the built-in defaults for it.
			hardened := allowlistConfigMap(map[string]string{ImageAllowlistKey: "allowedRegistries:\n  - registry.internal.example/csm\n"})
			cfg, err := LoadImageAllowlist(context.Background(), clientFailingGet(tt.getErr, hardened), loadTestNamespace)

			require.Error(t, err)
			assert.Nil(t, cfg, "no allowlist (permissive or otherwise) may be returned on a read error")
			assert.ErrorIs(t, err, tt.getErr, "the underlying cause must stay reachable")
			assert.True(t, tt.isErr(err), "the error classification must survive wrapping")
			assert.Contains(t, err.Error(), ImageAllowlistConfigMapName)
			assert.Contains(t, err.Error(), loadTestNamespace)
		})
	}
}

func TestLoadImageAllowlist_NotFoundUsesBuiltInDefaults(t *testing.T) {
	cfg, err := LoadImageAllowlist(context.Background(), fake.NewClientBuilder().Build(), loadTestNamespace)
	require.NoError(t, err)
	require.NotNil(t, cfg)
	assert.Equal(t, defaultAllowedRegistries, cfg.AllowedRegistries)
}

// NotFound is the only read outcome that may yield the defaults: the same client that fails
// closed above must work once the read succeeds.
func TestLoadImageAllowlist_ReadableConfigMapIsHonored(t *testing.T) {
	cm := allowlistConfigMap(map[string]string{ImageAllowlistKey: "allowedRegistries:\n  - registry.internal.example/csm\n"})
	cfg, err := LoadImageAllowlist(context.Background(), fake.NewClientBuilder().WithObjects(cm).Build(), loadTestNamespace)
	require.NoError(t, err)
	require.NotNil(t, cfg)
	assert.Equal(t, []string{"registry.internal.example/csm"}, cfg.AllowedRegistries)
	assert.NotEqual(t, defaultAllowedRegistries, cfg.AllowedRegistries)
}

func TestLoadImageAllowlist_MalformedConfigMapFailsClosed(t *testing.T) {
	cm := allowlistConfigMap(map[string]string{ImageAllowlistKey: "not: [valid yaml"})
	cfg, err := LoadImageAllowlist(context.Background(), fake.NewClientBuilder().WithObjects(cm).Build(), loadTestNamespace)
	require.Error(t, err)
	assert.Nil(t, cfg)
}

func TestLoadImageAllowlist_EmptyNamespaceUsesDefaultNamespace(t *testing.T) {
	cm := &corev1.ConfigMap{
		ObjectMeta: metav1.ObjectMeta{Name: ImageAllowlistConfigMapName, Namespace: DefaultOperatorNamespace},
		Data:       map[string]string{ImageAllowlistKey: "allowedRegistries:\n  - registry.internal.example/csm\n"},
	}
	cfg, err := LoadImageAllowlist(context.Background(), fake.NewClientBuilder().WithObjects(cm).Build(), "")
	require.NoError(t, err)
	assert.Equal(t, []string{"registry.internal.example/csm"}, cfg.AllowedRegistries)
}
