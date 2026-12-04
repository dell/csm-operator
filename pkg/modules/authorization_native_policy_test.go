// Copyright (c) 2026 Dell Inc. or its subsidiaries. All Rights Reserved.
//
// Licensed under the Apache License, Version 2.0 (the "License");
// you may not use this file except in compliance with the License.
// You may obtain a copy of the License at
//
//  http://www.apache.org/licenses/LICENSE-2.0

package modules

import (
	"context"
	"errors"
	"testing"

	csmv1 "github.com/dell/csm-operator/api/v1"
	"github.com/dell/csm-operator/pkg/operatorutils"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	rbacv1 "k8s.io/api/rbac/v1"
	k8serrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	ctrlClient "sigs.k8s.io/controller-runtime/pkg/client"
	ctrlClientFake "sigs.k8s.io/controller-runtime/pkg/client/fake"
	"sigs.k8s.io/controller-runtime/pkg/client/interceptor"
)

func authCRWithConfigVersion(version string) csmv1.ContainerStorageModule {
	cr := CsmAuthorizationCR()
	for i := range cr.Spec.Modules {
		if cr.Spec.Modules[i].Name == csmv1.AuthorizationServer {
			cr.Spec.Modules[i].ConfigVersion = version
		}
	}
	return cr
}

func containerNames(d appsv1.Deployment) []string {
	var names []string
	for _, c := range d.Spec.Template.Spec.Containers {
		names = append(names, c.Name)
	}
	return names
}

func TestGetProxyServerScaffoldWithoutOpaSidecars(t *testing.T) {
	deploy := getProxyServerScaffold("csm", "sentinel", "ns", "proxy:latest", "", "", "config", "redis", "password", 1, 3)
	assert.Equal(t, []string{"proxy-server"}, containerNames(deploy))

	// Both images are required for the sidecars.
	deploy = getProxyServerScaffold("csm", "sentinel", "ns", "proxy:latest", "opa:latest", "", "config", "redis", "password", 1, 3)
	assert.Equal(t, []string{"proxy-server"}, containerNames(deploy))

	deploy = getProxyServerScaffold("csm", "sentinel", "ns", "proxy:latest", "opa:latest", "kube-mgmt:latest", "config", "redis", "password", 1, 3)
	assert.Equal(t, []string{"proxy-server", "opa", "kube-mgmt"}, containerNames(deploy))
	assert.Equal(t, "opa:latest", deploy.Spec.Template.Spec.Containers[1].Image)
	assert.Equal(t, "kube-mgmt:latest", deploy.Spec.Template.Spec.Containers[2].Image)
	assert.Contains(t, deploy.Spec.Template.Spec.Containers[2].Args, "--namespaces=ns")
}

func TestUsesNativePolicyEvaluator(t *testing.T) {
	tests := map[string]struct {
		version string
		want    bool
		wantErr bool
	}{
		"v2.5.0":  {version: "v2.5.0", want: false},
		"v2.6.1":  {version: "v2.6.1", want: false},
		"v2.7.0":  {version: "v2.7.0", want: true},
		"v2.8.0":  {version: "v2.8.0", want: true},
		"invalid": {version: "not-a-version", wantErr: true},
	}
	for name, tt := range tests {
		t.Run(name, func(t *testing.T) {
			got, err := usesNativePolicyEvaluator(tt.version)
			if tt.wantErr {
				assert.Error(t, err)
				return
			}
			require.NoError(t, err)
			assert.Equal(t, tt.want, got)
		})
	}
}

func TestApplyDeleteAuthorizationProxyServerV2OpaSidecars(t *testing.T) {
	tests := map[string]struct {
		version string
		want    []string
	}{
		"v2.6.1 keeps the opa sidecars": {version: "v2.6.1", want: []string{"proxy-server", "opa", "kube-mgmt"}},
		"v2.7.0 drops the opa sidecars": {version: "v2.7.0", want: []string{"proxy-server"}},
		"v2.5.0 keeps the opa sidecars": {version: "v2.5.0", want: []string{"proxy-server", "opa", "kube-mgmt"}},
		"later versions drop sidecars":  {version: "v2.8.0", want: []string{"proxy-server"}},
	}
	for name, tt := range tests {
		t.Run(name, func(t *testing.T) {
			cr := authCRWithConfigVersion(tt.version)
			auth, err := getAuthorizationModule(cr)
			require.NoError(t, err)

			client := ctrlClientFake.NewClientBuilder().Build()
			require.NoError(t, applyDeleteAuthorizationProxyServerV2(context.TODO(), false, cr, client, auth, operatorutils.VersionSpec{}, operatorConfig))

			deploy := &appsv1.Deployment{}
			require.NoError(t, client.Get(context.TODO(), types.NamespacedName{Name: "proxy-server", Namespace: cr.Namespace}, deploy))
			assert.Equal(t, tt.want, containerNames(*deploy))
		})
	}

	t.Run("invalid version", func(t *testing.T) {
		cr := authCRWithConfigVersion("not-a-version")
		auth, err := getAuthorizationModule(cr)
		require.NoError(t, err)
		err = applyDeleteAuthorizationProxyServerV2(context.TODO(), false, cr, ctrlClientFake.NewClientBuilder().Build(), auth, operatorutils.VersionSpec{}, operatorConfig)
		assert.ErrorContains(t, err, "checking authorization version")
	})
}

// legacyOpaObjects returns the objects created by authorization versions before v2.7.0
// for the OPA and kube-mgmt sidecars; the opa-viewer binding targets bindingNamespace.
func legacyOpaObjects(namespace, bindingNamespace string) []ctrlClient.Object {
	objs := []ctrlClient.Object{
		&rbacv1.ClusterRole{ObjectMeta: metav1.ObjectMeta{Name: "csm-auth-view"}},
		&rbacv1.ClusterRoleBinding{
			ObjectMeta: metav1.ObjectMeta{Name: "opa-viewer"},
			RoleRef:    rbacv1.RoleRef{Kind: "ClusterRole", Name: "csm-auth-view", APIGroup: rbacv1.GroupName},
			Subjects:   []rbacv1.Subject{{Kind: rbacv1.GroupKind, Name: "system:serviceaccounts:" + bindingNamespace, APIGroup: rbacv1.GroupName}},
		},
		&rbacv1.Role{
			ObjectMeta: metav1.ObjectMeta{Name: "configmap-modifier", Namespace: namespace},
			Rules:      []rbacv1.PolicyRule{{APIGroups: []string{""}, Resources: []string{"configmaps"}, Verbs: []string{"update", "patch"}}},
		},
		&rbacv1.RoleBinding{
			ObjectMeta: metav1.ObjectMeta{Name: "opa-configmap-modifier", Namespace: namespace},
			RoleRef:    rbacv1.RoleRef{Kind: "Role", Name: "configmap-modifier", APIGroup: rbacv1.GroupName},
		},
	}
	for _, name := range legacyOpaPolicyConfigMaps {
		objs = append(objs, &corev1.ConfigMap{ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: namespace, Labels: map[string]string{opaPolicyLabel: "rego"}}})
	}
	return objs
}

func exists(t *testing.T, client ctrlClient.Client, obj ctrlClient.Object, name, namespace string) bool {
	t.Helper()
	err := client.Get(context.TODO(), types.NamespacedName{Name: name, Namespace: namespace}, obj)
	if k8serrors.IsNotFound(err) {
		return false
	}
	require.NoError(t, err)
	return true
}

func TestInstallPoliciesNativePolicyEvaluator(t *testing.T) {
	t.Run("v2.7.0 installs only the roles and redis configmaps and removes legacy opa resources", func(t *testing.T) {
		cr := authCRWithConfigVersion("v2.7.0")
		client := ctrlClientFake.NewClientBuilder().WithObjects(legacyOpaObjects(cr.Namespace, cr.Namespace)...).Build()

		require.NoError(t, InstallPolicies(context.TODO(), false, operatorConfig, cr, client))

		assert.True(t, exists(t, client, &corev1.ConfigMap{}, "common", cr.Namespace))
		assert.True(t, exists(t, client, &corev1.ConfigMap{}, "redis-csm-cm", cr.Namespace))
		for _, name := range legacyOpaPolicyConfigMaps {
			assert.False(t, exists(t, client, &corev1.ConfigMap{}, name, cr.Namespace), name)
		}
		assert.False(t, exists(t, client, &rbacv1.Role{}, "configmap-modifier", cr.Namespace))
		assert.False(t, exists(t, client, &rbacv1.RoleBinding{}, "opa-configmap-modifier", cr.Namespace))
		assert.False(t, exists(t, client, &rbacv1.ClusterRoleBinding{}, "opa-viewer", ""))
		assert.False(t, exists(t, client, &rbacv1.ClusterRole{}, "csm-auth-view", ""))
	})

	t.Run("v2.7.0 fresh install is a no-op cleanup", func(t *testing.T) {
		cr := authCRWithConfigVersion("v2.7.0")
		client := ctrlClientFake.NewClientBuilder().Build()
		require.NoError(t, InstallPolicies(context.TODO(), false, operatorConfig, cr, client))
		assert.True(t, exists(t, client, &corev1.ConfigMap{}, "common", cr.Namespace))
		assert.False(t, exists(t, client, &corev1.ConfigMap{}, "volumes-create", cr.Namespace))
	})

	t.Run("v2.7.0 uninstall also removes legacy opa resources", func(t *testing.T) {
		cr := authCRWithConfigVersion("v2.7.0")
		client := ctrlClientFake.NewClientBuilder().WithObjects(legacyOpaObjects(cr.Namespace, cr.Namespace)...).Build()
		require.NoError(t, InstallPolicies(context.TODO(), true, operatorConfig, cr, client))
		assert.False(t, exists(t, client, &corev1.ConfigMap{}, "volumes-create", cr.Namespace))
		assert.False(t, exists(t, client, &rbacv1.ClusterRoleBinding{}, "opa-viewer", ""))
	})

	t.Run("v2.7.0 keeps the opa-viewer binding of another namespace", func(t *testing.T) {
		cr := authCRWithConfigVersion("v2.7.0")
		client := ctrlClientFake.NewClientBuilder().WithObjects(legacyOpaObjects(cr.Namespace, "other")...).Build()
		require.NoError(t, InstallPolicies(context.TODO(), false, operatorConfig, cr, client))
		assert.True(t, exists(t, client, &rbacv1.ClusterRoleBinding{}, "opa-viewer", ""))
		assert.True(t, exists(t, client, &rbacv1.ClusterRole{}, "csm-auth-view", ""))
		assert.False(t, exists(t, client, &rbacv1.Role{}, "configmap-modifier", cr.Namespace))
	})

	t.Run("v2.6.1 still installs the rego policy configmaps", func(t *testing.T) {
		cr := authCRWithConfigVersion("v2.6.1")
		client := ctrlClientFake.NewClientBuilder().Build()
		require.NoError(t, InstallPolicies(context.TODO(), false, operatorConfig, cr, client))
		for _, name := range legacyOpaPolicyConfigMaps {
			assert.True(t, exists(t, client, &corev1.ConfigMap{}, name, cr.Namespace), name)
		}
	})

	t.Run("invalid version", func(t *testing.T) {
		cr := authCRWithConfigVersion("v2.7.0")
		client := ctrlClientFake.NewClientBuilder().Build()
		require.NoError(t, InstallPolicies(context.TODO(), false, operatorConfig, cr, client))
		cr = authCRWithConfigVersion("not-a-version")
		assert.Error(t, InstallPolicies(context.TODO(), false, operatorConfig, cr, client))
	})
}

func TestRemoveLegacyOpaResourcesErrors(t *testing.T) {
	t.Run("get opa-viewer fails", func(t *testing.T) {
		client := ctrlClientFake.NewClientBuilder().WithInterceptorFuncs(interceptor.Funcs{
			Get: func(ctx context.Context, c ctrlClient.WithWatch, key ctrlClient.ObjectKey, obj ctrlClient.Object, opts ...ctrlClient.GetOption) error {
				if _, ok := obj.(*rbacv1.ClusterRoleBinding); ok {
					return errors.New("boom")
				}
				return c.Get(ctx, key, obj, opts...)
			},
		}).Build()
		assert.ErrorContains(t, removeLegacyOpaResources(context.TODO(), "ns", false, client), "getting clusterrolebinding opa-viewer")
	})

	t.Run("delete fails", func(t *testing.T) {
		client := ctrlClientFake.NewClientBuilder().WithObjects(legacyOpaObjects("ns", "ns")...).WithInterceptorFuncs(interceptor.Funcs{
			Delete: func(context.Context, ctrlClient.WithWatch, ctrlClient.Object, ...ctrlClient.DeleteOption) error {
				return errors.New("boom")
			},
		}).Build()
		assert.ErrorContains(t, removeLegacyOpaResources(context.TODO(), "ns", false, client), "removing legacy opa resource")
	})
}

func TestClusterRoleBindingOnlyForNamespace(t *testing.T) {
	group := func(name string) rbacv1.Subject {
		return rbacv1.Subject{Kind: rbacv1.GroupKind, Name: name}
	}
	tests := map[string]struct {
		subjects []rbacv1.Subject
		want     bool
	}{
		"no subjects":       {want: false},
		"matching group":    {subjects: []rbacv1.Subject{group("system:serviceaccounts:ns")}, want: true},
		"other namespace":   {subjects: []rbacv1.Subject{group("system:serviceaccounts:other")}, want: false},
		"mixed namespaces":  {subjects: []rbacv1.Subject{group("system:serviceaccounts:ns"), group("system:serviceaccounts:other")}, want: false},
		"service account":   {subjects: []rbacv1.Subject{{Kind: rbacv1.ServiceAccountKind, Name: "system:serviceaccounts:ns"}}, want: false},
		"duplicate matches": {subjects: []rbacv1.Subject{group("system:serviceaccounts:ns"), group("system:serviceaccounts:ns")}, want: true},
	}
	for name, tt := range tests {
		t.Run(name, func(t *testing.T) {
			assert.Equal(t, tt.want, clusterRoleBindingOnlyForNamespace(&rbacv1.ClusterRoleBinding{Subjects: tt.subjects}, "ns"))
		})
	}
}

func TestRemoveLegacyOpaResourcesOnlyRemovesOwnedObjects(t *testing.T) {
	objs := []ctrlClient.Object{
		// Same names as the legacy objects, but not created by the OPA deployment.
		&corev1.ConfigMap{ObjectMeta: metav1.ObjectMeta{Name: "volumes-create", Namespace: "ns"}},
		&rbacv1.Role{
			ObjectMeta: metav1.ObjectMeta{Name: "configmap-modifier", Namespace: "ns"},
			Rules:      []rbacv1.PolicyRule{{APIGroups: []string{""}, Resources: []string{"pods"}, Verbs: []string{"get"}}},
		},
		&rbacv1.RoleBinding{
			ObjectMeta: metav1.ObjectMeta{Name: "opa-configmap-modifier", Namespace: "ns"},
			RoleRef:    rbacv1.RoleRef{Kind: "Role", Name: "something-else", APIGroup: rbacv1.GroupName},
		},
		// Owned by the legacy deployment.
		&corev1.ConfigMap{ObjectMeta: metav1.ObjectMeta{Name: "volumes-delete", Namespace: "ns", Labels: map[string]string{opaPolicyLabel: "rego"}}},
	}
	client := ctrlClientFake.NewClientBuilder().WithObjects(objs...).Build()

	require.NoError(t, removeLegacyOpaResources(context.TODO(), "ns", false, client))

	assert.True(t, exists(t, client, &corev1.ConfigMap{}, "volumes-create", "ns"))
	assert.True(t, exists(t, client, &rbacv1.Role{}, "configmap-modifier", "ns"))
	assert.True(t, exists(t, client, &rbacv1.RoleBinding{}, "opa-configmap-modifier", "ns"))
	assert.False(t, exists(t, client, &corev1.ConfigMap{}, "volumes-delete", "ns"))
}

func TestRemoveLegacyOpaResourcesWaitsForProxyServerRollout(t *testing.T) {
	two := int32(2)
	deploy := func(updated, available int32, observed int64) *appsv1.Deployment {
		return &appsv1.Deployment{
			ObjectMeta: metav1.ObjectMeta{Name: "proxy-server", Namespace: "ns", Generation: 3},
			Spec:       appsv1.DeploymentSpec{Replicas: &two},
			Status:     appsv1.DeploymentStatus{ObservedGeneration: observed, Replicas: 2, UpdatedReplicas: updated, AvailableReplicas: available},
		}
	}
	tests := map[string]struct {
		deploy      *appsv1.Deployment
		isDeleting  bool
		wantRemoved bool
	}{
		"rollout in progress":          {deploy: deploy(1, 2, 3), wantRemoved: false},
		"new pods not yet available":   {deploy: deploy(2, 1, 3), wantRemoved: false},
		"generation not yet observed":  {deploy: deploy(2, 2, 2), wantRemoved: false},
		"rolled out":                   {deploy: deploy(2, 2, 3), wantRemoved: true},
		"rollout in progress deleting": {deploy: deploy(1, 2, 3), isDeleting: true, wantRemoved: true},
	}
	for name, tt := range tests {
		t.Run(name, func(t *testing.T) {
			objs := append(legacyOpaObjects("ns", "ns"), tt.deploy)
			client := ctrlClientFake.NewClientBuilder().WithObjects(objs...).Build()

			require.NoError(t, removeLegacyOpaResources(context.TODO(), "ns", tt.isDeleting, client))

			assert.Equal(t, !tt.wantRemoved, exists(t, client, &corev1.ConfigMap{}, "volumes-create", "ns"))
			assert.Equal(t, !tt.wantRemoved, exists(t, client, &rbacv1.ClusterRoleBinding{}, "opa-viewer", ""))
		})
	}

	t.Run("get deployment fails", func(t *testing.T) {
		client := ctrlClientFake.NewClientBuilder().WithInterceptorFuncs(interceptor.Funcs{
			Get: func(ctx context.Context, c ctrlClient.WithWatch, key ctrlClient.ObjectKey, obj ctrlClient.Object, opts ...ctrlClient.GetOption) error {
				if _, ok := obj.(*appsv1.Deployment); ok {
					return errors.New("boom")
				}
				return c.Get(ctx, key, obj, opts...)
			},
		}).Build()
		assert.ErrorContains(t, removeLegacyOpaResources(context.TODO(), "ns", false, client), "getting proxy-server deployment")
	})
}

func TestUsesGRPCTLS(t *testing.T) {
	tests := map[string]struct {
		version string
		want    bool
		wantErr bool
	}{
		"v2.6.2":  {version: "v2.6.2", want: false},
		"v2.7.0":  {version: "v2.7.0", want: true},
		"v2.8.0":  {version: "v2.8.0", want: true},
		"invalid": {version: "not-a-version", wantErr: true},
	}
	for name, tt := range tests {
		t.Run(name, func(t *testing.T) {
			got, err := usesGRPCTLS(tt.version)
			if tt.wantErr {
				assert.Error(t, err)
				return
			}
			require.NoError(t, err)
			assert.Equal(t, tt.want, got)
		})
	}
}

func TestMountGRPCTLS(t *testing.T) {
	for name, deploy := range map[string]appsv1.Deployment{
		"proxy-server":    getProxyServerScaffold("csm", "sentinel", "ns", "proxy:latest", "", "", "config", "redis", "password", 1, 3),
		"storage-service": getStorageServiceScaffold("csm", "ns", "img", 1, "config"),
		"tenant-service":  getTenantServiceScaffold("csm", "ns", "sentinel", "img", "config", "redis", "password", 1, 3),
	} {
		t.Run(name, func(t *testing.T) {
			mountGRPCTLS(&deploy)
			spec := deploy.Spec.Template.Spec
			var found bool
			for _, v := range spec.Volumes {
				if v.Name == AuthGRPCTLSVolume {
					found = true
					assert.Equal(t, AuthGRPCTLSSecret, v.Secret.SecretName)
				}
			}
			assert.True(t, found)
			var mounted bool
			for _, m := range spec.Containers[0].VolumeMounts {
				if m.Name == AuthGRPCTLSVolume {
					mounted = true
					assert.Equal(t, AuthGRPCTLSMountPath, m.MountPath)
					assert.True(t, m.ReadOnly)
				}
			}
			assert.True(t, mounted)
		})
	}
}

func TestMarshalWithGRPCTLS(t *testing.T) {
	deploy := getTenantServiceScaffold("csm", "ns", "sentinel", "img", "config", "redis", "password", 1, 3)
	out, err := marshalWithGRPCTLS(&deploy, "v2.7.0")
	require.NoError(t, err)
	assert.Contains(t, string(out), AuthGRPCTLSSecret)

	deploy = getTenantServiceScaffold("csm", "ns", "sentinel", "img", "config", "redis", "password", 1, 3)
	out, err = marshalWithGRPCTLS(&deploy, "v2.6.2")
	require.NoError(t, err)
	assert.NotContains(t, string(out), AuthGRPCTLSSecret)

	_, err = marshalWithGRPCTLS(&deploy, "not-a-version")
	assert.Error(t, err)
}
