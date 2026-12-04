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

// These tests run the shipped authorization-boundary policy, its binding and the shipped CRD
// against a REAL kube-apiserver (and etcd), so the CEL, the authorizer, the binding semantics and the
// CRD validation are evaluated by Kubernetes itself rather than matched as strings.
//
// They need the kube-apiserver and etcd binaries. Set KUBEBUILDER_ASSETS to the directory that holds
// them (`make test` does, through setup-envtest). Without it the tests are skipped.

import (
	"context"
	"crypto/rand"
	"crypto/rsa"
	"crypto/x509"
	"encoding/pem"
	"fmt"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	admissionv1 "k8s.io/api/admissionregistration/v1"
	corev1 "k8s.io/api/core/v1"
	rbacv1 "k8s.io/api/rbac/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/client-go/dynamic"
	"k8s.io/client-go/kubernetes"
	"k8s.io/client-go/rest"
	"sigs.k8s.io/yaml"
)

const (
	apiTestNamespace = "t1"
	operatorUser     = "system:serviceaccount:dell-csm-operator:dell-csm-operator-manager-service-account"
	csmCRDName       = "containerstoragemodules.storage.dell.com"
)

var (
	csmGVR = schema.GroupVersionResource{Group: "storage.dell.com", Version: "v1", Resource: "containerstoragemodules"}
	crdGVR = schema.GroupVersionResource{Group: "apiextensions.k8s.io", Version: "v1", Resource: "customresourcedefinitions"}
)

type testCluster struct {
	t      *testing.T
	host   string
	tokens map[string]string
}

func freePort(t *testing.T) int {
	t.Helper()
	l, err := net.Listen("tcp", "127.0.0.1:0")
	require.NoError(t, err)
	defer l.Close()
	return l.Addr().(*net.TCPAddr).Port
}

// startTestCluster launches etcd and kube-apiserver from KUBEBUILDER_ASSETS and returns once ready.
func startTestCluster(t *testing.T) *testCluster {
	t.Helper()
	assets := os.Getenv("KUBEBUILDER_ASSETS")
	if assets == "" {
		t.Skip("KUBEBUILDER_ASSETS is not set; skipping the real kube-apiserver tests")
	}
	for _, bin := range []string{"etcd", "kube-apiserver"} {
		// #nosec G703 -- test-only: KUBEBUILDER_ASSETS is never used by a request
		if _, err := os.Stat(filepath.Join(assets, bin)); err != nil {
			t.Skipf("%s not found in KUBEBUILDER_ASSETS (%s)", bin, assets)
		}
	}
	dir := t.TempDir()

	key, err := rsa.GenerateKey(rand.Reader, 2048)
	require.NoError(t, err)
	keyFile := filepath.Join(dir, "sa.key")
	require.NoError(t, os.WriteFile(keyFile, pem.EncodeToMemory(&pem.Block{Type: "RSA PRIVATE KEY", Bytes: x509.MarshalPKCS1PrivateKey(key)}), 0o600))

	tokens := map[string]string{
		"admin": "admin-token", "tenant-min": "min-token", "tenant-three": "three-token", "tenant-full": "full-token",
		"tenant-cosi": "cosi-token", "tenant-cosi-full": "cosifull-token", operatorUser: "operator-token",
		"tenant-certmgr": "certmgr-token", "tenant-auth": "auth-token", "tenant-full-certmgr": "fullcertmgr-token",
	}
	var csv strings.Builder
	for user, tok := range tokens {
		groups := ""
		if user == "admin" {
			groups = "system:masters"
		}
		fmt.Fprintf(&csv, "%s,%s,uid-%s,\"%s\"\n", tok, user, tok, groups)
	}
	tokenFile := filepath.Join(dir, "tokens.csv")
	require.NoError(t, os.WriteFile(tokenFile, []byte(csv.String()), 0o600))

	etcdClient, etcdPeer, apiPort := freePort(t), freePort(t), freePort(t)
	start := func(name string, args ...string) {
		logFile, err := os.Create(filepath.Join(dir, name+".log"))
		require.NoError(t, err)
		// #nosec G204 G702 -- test-only: runs the etcd and kube-apiserver binaries from KUBEBUILDER_ASSETS
		cmd := exec.Command(filepath.Join(assets, name), args...)
		cmd.Stdout, cmd.Stderr = logFile, logFile
		require.NoError(t, cmd.Start())
		t.Cleanup(func() {
			_ = cmd.Process.Kill()
			_ = cmd.Wait()
			_ = logFile.Close()
			if t.Failed() {
				if b, err := os.ReadFile(logFile.Name()); err == nil && len(b) > 0 {
					if len(b) > 3000 {
						b = b[len(b)-3000:]
					}
					t.Logf("%s log tail:\n%s", name, b)
				}
			}
		})
	}
	etcdURL := fmt.Sprintf("http://127.0.0.1:%d", etcdClient)
	start("etcd", "--data-dir", filepath.Join(dir, "etcd"), "--unsafe-no-fsync=true",
		"--listen-client-urls", etcdURL, "--advertise-client-urls", etcdURL,
		"--listen-peer-urls", fmt.Sprintf("http://127.0.0.1:%d", etcdPeer))
	start("kube-apiserver", "--etcd-servers="+etcdURL, fmt.Sprintf("--secure-port=%d", apiPort), "--bind-address=127.0.0.1",
		"--cert-dir="+filepath.Join(dir, "certs"), "--service-cluster-ip-range=10.96.0.0/24",
		"--service-account-issuer=https://kubernetes.default.svc", "--service-account-key-file="+keyFile,
		"--service-account-signing-key-file="+keyFile, "--api-audiences=https://kubernetes.default.svc",
		"--authorization-mode=RBAC", "--token-auth-file="+tokenFile, "--disable-admission-plugins=ServiceAccount", "--allow-privileged=true")

	c := &testCluster{t: t, host: fmt.Sprintf("https://127.0.0.1:%d", apiPort), tokens: tokens}
	admin := c.kube("admin")
	ready := false
	for deadline := time.Now().Add(120 * time.Second); time.Now().Before(deadline); time.Sleep(time.Second) {
		if _, err := admin.Discovery().RESTClient().Get().AbsPath("/readyz").DoRaw(context.Background()); err == nil {
			ready = true
			break
		}
	}
	require.True(t, ready, "kube-apiserver did not become ready")
	return c
}

func (c *testCluster) config(user string) *rest.Config {
	return &rest.Config{Host: c.host, BearerToken: c.tokens[user], TLSClientConfig: rest.TLSClientConfig{Insecure: true}, QPS: 100, Burst: 200}
}

func (c *testCluster) kube(user string) kubernetes.Interface {
	cs, err := kubernetes.NewForConfig(c.config(user))
	require.NoError(c.t, err)
	return cs
}

func (c *testCluster) dyn(user string) dynamic.Interface {
	d, err := dynamic.NewForConfig(c.config(user))
	require.NoError(c.t, err)
	return d
}

func eventually(t *testing.T, timeout time.Duration, what string, cond func() bool) {
	t.Helper()
	for deadline := time.Now().Add(timeout); time.Now().Before(deadline); time.Sleep(500 * time.Millisecond) {
		if cond() {
			return
		}
	}
	t.Fatalf("timed out after %s waiting for: %s", timeout, what)
}

func readYAMLDocs(t *testing.T, rel string) [][]byte {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join("..", "..", rel)) // #nosec G304 -- fixed in-repo artifact
	require.NoError(t, err)
	var docs [][]byte
	for _, d := range strings.Split(string(raw), "\n---") {
		if strings.TrimSpace(d) != "" {
			docs = append(docs, []byte(d))
		}
	}
	return docs
}

func stripCEL(o interface{}) {
	switch v := o.(type) {
	case map[string]interface{}:
		delete(v, "x-kubernetes-validations")
		for _, x := range v {
			stripCEL(x)
		}
	case []interface{}:
		for _, x := range v {
			stripCEL(x)
		}
	}
}

func shippedCSMCRD(t *testing.T, withCEL bool) *unstructured.Unstructured {
	t.Helper()
	for _, d := range readYAMLDocs(t, "deploy/crds/storage.dell.com.crds.all.yaml") {
		u := &unstructured.Unstructured{}
		if yaml.Unmarshal(d, &u.Object) != nil || u.GetName() != csmCRDName {
			continue
		}
		if !withCEL {
			stripCEL(u.Object)
		}
		return u
	}
	t.Fatalf("CRD %s not found", csmCRDName)
	return nil
}

func shippedBaseBindingAndPolicy(t *testing.T) (*admissionv1.ValidatingAdmissionPolicy, *admissionv1.ValidatingAdmissionPolicyBinding) {
	t.Helper()
	var pol *admissionv1.ValidatingAdmissionPolicy
	var bind *admissionv1.ValidatingAdmissionPolicyBinding
	for _, d := range readYAMLDocs(t, "deploy/authorization-boundary-policy.yaml") {
		var k struct{ Kind string }
		require.NoError(t, yaml.Unmarshal(d, &k))
		switch k.Kind {
		case "ValidatingAdmissionPolicy":
			pol = &admissionv1.ValidatingAdmissionPolicy{}
			require.NoError(t, yaml.Unmarshal(d, pol))
		case "ValidatingAdmissionPolicyBinding":
			bind = &admissionv1.ValidatingAdmissionPolicyBinding{}
			require.NoError(t, yaml.Unmarshal(d, bind))
		}
	}
	require.NotNil(t, pol)
	require.NotNil(t, bind)
	return pol, bind
}

func (c *testCluster) installCRD(u *unstructured.Unstructured) {
	c.t.Helper()
	d := c.dyn("admin").Resource(crdGVR)
	existing, err := d.Get(context.Background(), u.GetName(), metav1.GetOptions{})
	if err == nil {
		u.SetResourceVersion(existing.GetResourceVersion())
		_, err = d.Update(context.Background(), u, metav1.UpdateOptions{})
	} else {
		_, err = d.Create(context.Background(), u, metav1.CreateOptions{})
	}
	require.NoError(c.t, err)
	eventually(c.t, 60*time.Second, "the ContainerStorageModule CRD to be served", func() bool {
		_, err := c.dyn("admin").Resource(csmGVR).Namespace(apiTestNamespace).List(context.Background(), metav1.ListOptions{})
		return err == nil
	})
}

func (c *testCluster) setupRBAC() {
	c.t.Helper()
	ctx := context.Background()
	admin := c.kube("admin")
	_, err := admin.CoreV1().Namespaces().Create(ctx, &corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: apiTestNamespace}}, metav1.CreateOptions{})
	require.NoError(c.t, err)
	role := func(name string, rules ...rbacv1.PolicyRule) {
		_, err := admin.RbacV1().ClusterRoles().Create(ctx, &rbacv1.ClusterRole{ObjectMeta: metav1.ObjectMeta{Name: name}, Rules: rules}, metav1.CreateOptions{})
		require.NoError(c.t, err)
	}
	bind := func(user string, roles ...string) {
		for _, r := range roles {
			_, err := admin.RbacV1().ClusterRoleBindings().Create(ctx, &rbacv1.ClusterRoleBinding{
				ObjectMeta: metav1.ObjectMeta{Name: user + "-" + r},
				RoleRef:    rbacv1.RoleRef{APIGroup: "rbac.authorization.k8s.io", Kind: "ClusterRole", Name: r},
				Subjects:   []rbacv1.Subject{{APIGroup: "rbac.authorization.k8s.io", Kind: "User", Name: user}},
			}, metav1.CreateOptions{})
			require.NoError(c.t, err)
		}
	}
	rule := func(group, verbs string, resources ...string) rbacv1.PolicyRule {
		return rbacv1.PolicyRule{APIGroups: []string{group}, Resources: resources, Verbs: strings.Split(verbs, ",")}
	}
	role("csm-editor", rule("storage.dell.com", "*", "containerstoragemodules"))
	// exactly the three rights the policy has always checked
	role("three-rights", rule("rbac.authorization.k8s.io", "create", "clusterrolebindings"), rule("", "patch", "nodes"), rule("", "create", "persistentvolumes"))
	// what the PowerFlex ClusterRole additionally grants
	role("powerflex-extra", rule("apiextensions.k8s.io", "create,delete", "customresourcedefinitions"), rule("", "create", "namespaces"), rule("", "create,delete,patch", "configmaps"))
	// what the COSI ClusterRole grants
	role("cosi-secrets", rule("", "create,delete,update", "secrets"))

	// what the shared cert-manager ClusterRoles grant (provisioned by the proxy server module, or by an
	// observability cert-manager component on any CR), and what the authorization module adds on top
	role("certmgr-rights",
		rule("", "get,list,create,update", "secrets"), rule("", "create", "pods"),
		rule("apiextensions.k8s.io", "update", "customresourcedefinitions"),
		rule("admissionregistration.k8s.io", "update", "validatingwebhookconfigurations", "mutatingwebhookconfigurations"),
		rule("apiregistration.k8s.io", "update", "apiservices"), rule("certificates.k8s.io", "update", "certificatesigningrequests"))
	role("authsrv-rights", rule("", "create,update", "configmaps"), rule("apps", "create", "deployments"))

	bind("tenant-certmgr", "csm-editor", "three-rights", "certmgr-rights")
	bind("tenant-auth", "csm-editor", "three-rights", "certmgr-rights", "authsrv-rights")
	bind("tenant-full-certmgr", "csm-editor", "three-rights", "powerflex-extra", "certmgr-rights")
	bind("tenant-min", "csm-editor")
	bind("tenant-three", "csm-editor", "three-rights")
	bind("tenant-full", "csm-editor", "three-rights", "powerflex-extra")
	bind("tenant-cosi", "csm-editor", "cosi-secrets")
	bind("tenant-cosi-full", "csm-editor", "three-rights", "cosi-secrets")
	bind(operatorUser, "csm-editor")
}

func csmObject(name, driver, configVersion string, mutate ...func(spec map[string]interface{})) *unstructured.Unstructured {
	spec := map[string]interface{}{"driver": map[string]interface{}{
		"csiDriverType": driver, "configVersion": configVersion, "forceRemoveDriver": true,
		"common": map[string]interface{}{"imagePullPolicy": "IfNotPresent"},
	}}
	for _, m := range mutate {
		m(spec)
	}
	return &unstructured.Unstructured{Object: map[string]interface{}{
		"apiVersion": "storage.dell.com/v1", "kind": "ContainerStorageModule",
		"metadata": map[string]interface{}{"name": name, "namespace": apiTestNamespace}, "spec": spec,
	}}
}

func (c *testCluster) create(user string, u *unstructured.Unstructured) error {
	_, err := c.dyn(user).Resource(csmGVR).Namespace(apiTestNamespace).Create(context.Background(), u.DeepCopy(), metav1.CreateOptions{})
	return err
}

func (c *testCluster) deleteCR(name string) {
	err := c.dyn("admin").Resource(csmGVR).Namespace(apiTestNamespace).Delete(context.Background(), name, metav1.DeleteOptions{})
	if err != nil && !apierrors.IsNotFound(err) {
		c.t.Fatalf("deleting %s: %v", name, err)
	}
	eventually(c.t, 30*time.Second, name+" to be gone", func() bool {
		_, err := c.dyn("admin").Resource(csmGVR).Namespace(apiTestNamespace).Get(context.Background(), name, metav1.GetOptions{})
		return apierrors.IsNotFound(err)
	})
}

func (c *testCluster) patch(user, name, patch string) error {
	_, err := c.dyn(user).Resource(csmGVR).Namespace(apiTestNamespace).Patch(context.Background(), name, types.MergePatchType, []byte(patch), metav1.PatchOptions{})
	return err
}

func isPolicyDenial(err error) bool {
	return err != nil && strings.Contains(err.Error(), "ValidatingAdmissionPolicy '"+AuthzBoundaryPolicyName+"'")
}

// createAdmitted creates the CR as user and reports whether it was admitted, removing it again.
func (c *testCluster) createAdmitted(user string, u *unstructured.Unstructured) (bool, error) {
	err := c.create(user, u)
	if err == nil {
		c.deleteCR(u.GetName())
		return true, nil
	}
	return false, err
}

func (c *testCluster) policyState() AuthzBoundaryPolicyState {
	state, err := CheckAuthzBoundaryPolicy(context.Background(), c.kube("admin"))
	require.NoError(c.t, err)
	return state
}

func TestAuthorizationBoundaryPolicyAgainstARealAPIServer(t *testing.T) {
	c := startTestCluster(t)
	ctx := context.Background()
	admin := c.kube("admin")
	c.installCRD(shippedCSMCRD(t, true))
	c.setupRBAC()
	pol, shippedBinding := shippedBaseBindingAndPolicy(t)

	powerflex := csmObject("cr1", "powerflex", "v2.19.0")
	cosi := csmObject("cr-cosi", "cosi", "v1.3.0")

	denyBinding := func() *admissionv1.ValidatingAdmissionPolicyBinding { return shippedBinding.DeepCopy() }
	setBinding := func(b *admissionv1.ValidatingAdmissionPolicyBinding) {
		t.Helper()
		bindings := admin.AdmissionregistrationV1().ValidatingAdmissionPolicyBindings()
		require.NoError(t, bindings.DeleteCollection(ctx, metav1.DeleteOptions{}, metav1.ListOptions{}))
		if b != nil {
			b.ResourceVersion = ""
			_, err := bindings.Create(ctx, b, metav1.CreateOptions{})
			require.NoError(t, err)
		}
	}
	waitDenied := func(user string, u *unstructured.Unstructured) {
		t.Helper()
		eventually(t, 60*time.Second, "the policy to deny "+user, func() bool {
			ok, err := c.createAdmitted(user, u)
			return !ok && isPolicyDenial(err)
		})
	}
	waitAdmitted := func(user string, u *unstructured.Unstructured) {
		t.Helper()
		eventually(t, 60*time.Second, "the policy to admit "+user, func() bool {
			ok, _ := c.createAdmitted(user, u)
			return ok
		})
	}

	t.Run("baseline: with no policy the editor role alone is enough to create a CR (the exposure)", func(t *testing.T) {
		assert.Equal(t, AuthzBoundaryPolicyMissing, c.policyState())
		ok, err := c.createAdmitted("tenant-min", powerflex)
		assert.True(t, ok, "%v", err)
	})

	t.Run("a policy without a binding enforces nothing, and the operator says so", func(t *testing.T) {
		_, err := admin.AdmissionregistrationV1().ValidatingAdmissionPolicies().Create(ctx, pol.DeepCopy(), metav1.CreateOptions{})
		require.NoError(t, err)
		assert.Equal(t, AuthzBoundaryPolicyNotEnforced, c.policyState())
		time.Sleep(5 * time.Second) // give the policy time to be picked up; it must still admit
		ok, err := c.createAdmitted("tenant-min", powerflex)
		assert.True(t, ok, "a policy with no binding must not deny: %v", err)
	})

	t.Run("bindings that do not deny enforce nothing", func(t *testing.T) {
		// first prove the Deny binding is live, then replace it, so "admitted" cannot be a propagation lag
		for _, tc := range []struct {
			name       string
			mutate     func(*admissionv1.ValidatingAdmissionPolicyBinding)
			wantState  AuthzBoundaryPolicyState
			wantDenied bool
		}{
			{"Audit only", func(b *admissionv1.ValidatingAdmissionPolicyBinding) {
				b.Spec.ValidationActions = []admissionv1.ValidationAction{admissionv1.Audit}
			}, AuthzBoundaryPolicyNotEnforced, false},
			{"Warn only", func(b *admissionv1.ValidatingAdmissionPolicyBinding) {
				b.Spec.ValidationActions = []admissionv1.ValidationAction{admissionv1.Warn}
			}, AuthzBoundaryPolicyNotEnforced, false},
			{"Warn and Audit", func(b *admissionv1.ValidatingAdmissionPolicyBinding) {
				b.Spec.ValidationActions = []admissionv1.ValidationAction{admissionv1.Warn, admissionv1.Audit}
			}, AuthzBoundaryPolicyNotEnforced, false},
			{"references another policy", func(b *admissionv1.ValidatingAdmissionPolicyBinding) {
				b.Spec.PolicyName = "some-other-policy"
			}, AuthzBoundaryPolicyNotEnforced, false},
			{"renamed binding that denies is still enforced", func(b *admissionv1.ValidatingAdmissionPolicyBinding) {
				b.Name = "renamed-by-the-admin"
			}, AuthzBoundaryPolicyPresent, true},
		} {
			t.Run(tc.name, func(t *testing.T) {
				setBinding(denyBinding())
				waitDenied("tenant-min", powerflex)
				b := denyBinding()
				tc.mutate(b)
				setBinding(b)
				assert.Equal(t, tc.wantState, c.policyState())
				if tc.wantDenied {
					time.Sleep(3 * time.Second)
					waitDenied("tenant-min", powerflex)
				} else {
					waitAdmitted("tenant-min", powerflex)
				}
			})
		}
	})

	setBinding(denyBinding())
	waitDenied("tenant-min", powerflex)

	t.Run("the shipped policy and binding: operator reports it present", func(t *testing.T) {
		assert.Equal(t, AuthzBoundaryPolicyPresent, c.policyState())
	})

	t.Run("create: what each principal needs, per driver", func(t *testing.T) {
		for _, tc := range []struct {
			user       string
			cr         *unstructured.Unstructured
			wantDenied bool
			wantInMsg  string
		}{
			{"tenant-min", powerflex, true, "ClusterRoleBindings"},
			{"tenant-three", powerflex, true, "CustomResourceDefinitions"}, // the gap closed by the per-driver checks
			{"tenant-full", powerflex, false, ""},
			{"tenant-min", cosi, true, "ClusterRoleBindings"},
			{"tenant-cosi", cosi, true, "ClusterRoleBindings"}, // COSI keeps the three original checks (documented over-restriction)
			{"tenant-three", cosi, true, "secrets"},
			{"tenant-cosi-full", cosi, false, ""},
		} {
			t.Run(tc.user+"/"+tc.cr.GetName(), func(t *testing.T) {
				ok, err := c.createAdmitted(tc.user, tc.cr)
				if tc.wantDenied {
					assert.False(t, ok)
					assert.True(t, isPolicyDenial(err), "expected a policy denial, got: %v", err)
					if err != nil {
						assert.Contains(t, err.Error(), tc.wantInMsg)
					}
				} else {
					assert.True(t, ok, "expected admission, got: %v", err)
				}
			})
		}
	})

	t.Run("create: modules that confer cluster RBAC are checked, with or without a driver", func(t *testing.T) {
		component := func(name string) map[string]interface{} {
			return map[string]interface{}{"name": name, "enabled": true}
		}
		module := func(name string, enabled bool, comps ...string) map[string]interface{} {
			m := map[string]interface{}{"name": name, "enabled": enabled}
			var cs []interface{}
			for _, c := range comps {
				cs = append(cs, component(c))
			}
			if cs != nil {
				m["components"] = cs
			}
			return m
		}
		// the authorization proxy server CR has no spec.driver, so no driver check applies to it
		proxyServer := func(name string, enabled bool) *unstructured.Unstructured {
			return &unstructured.Unstructured{Object: map[string]interface{}{
				"apiVersion": "storage.dell.com/v1", "kind": "ContainerStorageModule",
				"metadata": map[string]interface{}{"name": name, "namespace": apiTestNamespace},
				"spec":     map[string]interface{}{"modules": []interface{}{module("authorization-proxy-server", enabled, "cert-manager", "proxy-server")}},
			}}
		}
		withObservability := func(name string, comps ...string) *unstructured.Unstructured {
			return csmObject(name, "powerflex", "v2.19.0", func(spec map[string]interface{}) {
				spec["modules"] = []interface{}{module("observability", true, comps...)}
			})
		}
		for _, tc := range []struct {
			user       string
			cr         *unstructured.Unstructured
			wantDenied bool
			wantInMsg  string
		}{
			// proxy server: the three original rights are NOT enough (the gap this closes)
			{"tenant-three", proxyServer("ps", true), true, "secrets"},
			{"tenant-min", proxyServer("ps", true), true, "ClusterRoleBindings"},
			// the cert-manager rights alone are not enough: the module also grants configmaps and deployments
			{"tenant-certmgr", proxyServer("ps", true), true, "configmaps"},
			{"tenant-auth", proxyServer("ps", true), false, ""},
			// a disabled module deploys nothing, so it confers nothing
			{"tenant-three", proxyServer("ps-off", false), false, ""},
			// observability's cert-manager component provisions the same ClusterRoles on a CR that has a driver
			{"tenant-full", withObservability("obs-cm", "cert-manager"), true, "secrets"},
			{"tenant-full-certmgr", withObservability("obs-cm", "cert-manager"), false, ""},
			// observability without the cert-manager component provisions none of them
			{"tenant-full", withObservability("obs", "metrics-powerflex"), false, ""},
		} {
			t.Run(tc.user+"/"+tc.cr.GetName(), func(t *testing.T) {
				ok, err := c.createAdmitted(tc.user, tc.cr)
				if tc.wantDenied {
					assert.False(t, ok)
					assert.True(t, isPolicyDenial(err), "expected a policy denial, got: %v", err)
					if err != nil {
						assert.Contains(t, err.Error(), tc.wantInMsg)
					}
				} else {
					assert.True(t, ok, "expected admission, got: %v", err)
				}
			})
		}
	})

	t.Run("update: spec, annotations, labels and the operator exclusion on an existing CR", func(t *testing.T) {
		require.NoError(t, c.create("admin", powerflex))
		defer c.deleteCR("cr1")

		specPatch := func(v string) string {
			return `{"spec":{"driver":{"common":{"imagePullPolicy":"` + v + `"}}}}`
		}
		err := c.patch("tenant-min", "cr1", specPatch("Always"))
		assert.True(t, isPolicyDenial(err), "tenant-min spec change must be denied: %v", err)
		err = c.patch("tenant-three", "cr1", specPatch("Always"))
		assert.True(t, isPolicyDenial(err), "tenant-three spec change must be denied (lacks the CRD right): %v", err)
		assert.NoError(t, c.patch("tenant-full", "cr1", specPatch("Never")), "a principal holding every required right may change spec")

		err = c.patch("tenant-min", "cr1", `{"metadata":{"annotations":{"storage.dell.com/UpgradeRollbackEligible":"true"}}}`)
		assert.True(t, isPolicyDenial(err), "an operator-managed annotation is protected like spec: %v", err)
		assert.NoError(t, c.patch("tenant-min", "cr1", `{"metadata":{"annotations":{"example.com/owner":"me"}}}`), "an annotation outside storage.dell.com/ is not evaluated")
		assert.NoError(t, c.patch("tenant-min", "cr1", `{"metadata":{"labels":{"team":"a"}}}`), "labels are not evaluated")
		assert.NoError(t, c.patch(operatorUser, "cr1", specPatch("IfNotPresent")), "the operator ServiceAccount is excluded")
	})

	t.Run("the CRD rejects image overrides that would bypass the allowlist", func(t *testing.T) {
		authz := func(extra map[string]interface{}, specMutate func(map[string]interface{})) *unstructured.Unstructured {
			return csmObject("bad", "powerflex", "v2.19.0", func(spec map[string]interface{}) {
				if specMutate != nil {
					specMutate(spec)
				}
				comp := map[string]interface{}{"name": "karavi-authorization-proxy"}
				for k, v := range extra {
					comp[k] = v
				}
				spec["modules"] = []interface{}{map[string]interface{}{"name": "authorization", "enabled": false, "configVersion": "v2.7.0", "components": []interface{}{comp}}}
			})
		}
		err := c.create("admin", authz(map[string]interface{}{"proxyService": "evil.example/proxy:1"}, nil))
		require.Error(t, err)
		assert.Contains(t, err.Error(), "forbidden when spec.driver.configVersion is set")

		err = c.create("admin", authz(map[string]interface{}{"opa": "evil.example/opa:1"}, func(spec map[string]interface{}) { spec["version"] = "v2.19.0" }))
		require.Error(t, err)
		assert.Contains(t, err.Error(), "forbidden when")

		err = c.create("admin", authz(map[string]interface{}{"envs": []interface{}{map[string]interface{}{"name": "NGINX_PROXY_IMAGE", "value": "evil.example/nginx:1"}}}, nil))
		require.Error(t, err)
		assert.Contains(t, err.Error(), "NGINX_PROXY_IMAGE is forbidden")
	})

	t.Run("upgrade: a CR stored before the CRD rules existed", func(t *testing.T) {
		// store the offending CR under a CRD without the rules, then install the shipped CRD
		bad := func() *unstructured.Unstructured {
			return csmObject("old", "powerflex", "v2.19.0", func(spec map[string]interface{}) {
				spec["modules"] = []interface{}{map[string]interface{}{"name": "authorization", "enabled": false, "configVersion": "v2.7.0",
					"components": []interface{}{map[string]interface{}{"name": "karavi-authorization-proxy", "proxyService": "quay.io/dell/x:1"}}}}
			})
		}
		require.NoError(t, admin.AdmissionregistrationV1().ValidatingAdmissionPolicyBindings().DeleteCollection(ctx, metav1.DeleteOptions{}, metav1.ListOptions{}))
		c.installCRD(shippedCSMCRD(t, false))
		require.NoError(t, c.create("admin", bad()))
		require.NoError(t, c.patch("admin", "old", `{"metadata":{"finalizers":["storage.dell.com/csm-finalizer"]}}`))
		c.installCRD(shippedCSMCRD(t, true))

		// the rule now rejects this object, but metadata-only changes (ratcheting) must still work
		assert.NoError(t, c.patch("admin", "old", `{"metadata":{"labels":{"x":"y"}}}`), "a label change on a stored invalid CR")
		assert.NoError(t, c.patch("admin", "old", `{"metadata":{"annotations":{"foo":"bar"}}}`), "an annotation change on a stored invalid CR")
		assert.Error(t, c.patch("admin", "old", `{"spec":{"driver":{"forceRemoveDriver":false}}}`), "a spec change that leaves it invalid is rejected")

		// status goes through a different endpoint; record what this Kubernetes version does
		_, statusErr := c.dyn("admin").Resource(csmGVR).Namespace(apiTestNamespace).Patch(ctx, "old", types.MergePatchType,
			[]byte(`{"status":{"state":"Failed"}}`), metav1.PatchOptions{}, "status")
		t.Logf("status update on a stored invalid CR: err=%v", statusErr)

		assert.NoError(t, c.patch("admin", "old", `{"metadata":{"finalizers":null}}`), "finalizer removal on a stored invalid CR")
		assert.NoError(t, c.dyn("admin").Resource(csmGVR).Namespace(apiTestNamespace).Delete(ctx, "old", metav1.DeleteOptions{}), "deleting a stored invalid CR")
		eventually(t, 30*time.Second, "the CR to be gone", func() bool {
			_, err := c.dyn("admin").Resource(csmGVR).Namespace(apiTestNamespace).Get(ctx, "old", metav1.GetOptions{})
			return apierrors.IsNotFound(err)
		})
	})

	t.Run("the OpenShift overlay policy needs its own binding", func(t *testing.T) {
		var ocpPol *admissionv1.ValidatingAdmissionPolicy
		var ocpBind *admissionv1.ValidatingAdmissionPolicyBinding
		for _, d := range readYAMLDocs(t, "deploy/authorization-boundary-policy-ocp.yaml") {
			var k struct{ Kind string }
			require.NoError(t, yaml.Unmarshal(d, &k))
			if k.Kind == "ValidatingAdmissionPolicy" {
				p := &admissionv1.ValidatingAdmissionPolicy{}
				require.NoError(t, yaml.Unmarshal(d, p))
				if p.Name == AuthzBoundaryOCPPolicyName {
					ocpPol = p
				}
			}
			if k.Kind == "ValidatingAdmissionPolicyBinding" {
				b := &admissionv1.ValidatingAdmissionPolicyBinding{}
				require.NoError(t, yaml.Unmarshal(d, b))
				if b.Spec.PolicyName == AuthzBoundaryOCPPolicyName {
					ocpBind = b
				}
			}
		}
		require.NotNil(t, ocpPol)
		require.NotNil(t, ocpBind)
		setBinding(denyBinding()) // the base binding only
		_, err := admin.AdmissionregistrationV1().ValidatingAdmissionPolicies().Create(ctx, ocpPol, metav1.CreateOptions{})
		require.NoError(t, err)
		state, err := CheckAuthzBoundaryOCPPolicy(ctx, admin)
		require.NoError(t, err)
		assert.Equal(t, AuthzBoundaryPolicyNotEnforced, state, "the base binding must not satisfy the OpenShift policy")
		_, err = admin.AdmissionregistrationV1().ValidatingAdmissionPolicyBindings().Create(ctx, ocpBind, metav1.CreateOptions{})
		require.NoError(t, err)
		state, err = CheckAuthzBoundaryOCPPolicy(ctx, admin)
		require.NoError(t, err)
		assert.Equal(t, AuthzBoundaryPolicyPresent, state)
	})

	t.Run("removing the policy is detected", func(t *testing.T) {
		require.NoError(t, admin.AdmissionregistrationV1().ValidatingAdmissionPolicyBindings().DeleteCollection(ctx, metav1.DeleteOptions{}, metav1.ListOptions{}))
		require.NoError(t, admin.AdmissionregistrationV1().ValidatingAdmissionPolicies().DeleteCollection(ctx, metav1.DeleteOptions{}, metav1.ListOptions{}))
		assert.Equal(t, AuthzBoundaryPolicyMissing, c.policyState())
	})
}
