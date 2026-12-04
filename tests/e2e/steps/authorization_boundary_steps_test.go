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
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/kubernetes"
	"k8s.io/client-go/rest"
	"sigs.k8s.io/yaml"
)

// Source policy paths relative to this package (the production constants are relative to tests/e2e).
var (
	testPolicyK8s = filepath.Join("..", authzBoundaryPolicyK8s)
	testPolicyOCP = filepath.Join("..", authzBoundaryPolicyOCP)
)

func TestRenderAuthzBoundaryPolicyResolvesOperatorIdentity(t *testing.T) {
	t.Setenv("OPERATOR_NAMESPACE", "openshift-operators")
	t.Setenv("OPERATOR_SA_NAME", "custom-manager")

	const identity = "system:serviceaccount:openshift-operators:custom-manager"
	for _, path := range []string{testPolicyK8s, testPolicyOCP} {
		rendered, err := renderAuthzBoundaryPolicy(path)
		if err != nil {
			t.Fatalf("render %s: %v", path, err)
		}
		if strings.Contains(rendered, "<OPERATOR_") {
			t.Errorf("%s: unresolved <OPERATOR_...> placeholder after render", path)
		}
		if got := strings.Count(rendered, identity); got != 1 {
			t.Errorf("%s: expected 1 exclusion naming %q, found %d", path, identity, got)
		}
	}
}

func TestRenderAuthzBoundaryPolicyDefaultIdentity(t *testing.T) {
	t.Setenv("OPERATOR_NAMESPACE", "")
	t.Setenv("OPERATOR_SA_NAME", "")

	rendered, err := renderAuthzBoundaryPolicy(testPolicyK8s)
	if err != nil {
		t.Fatalf("render: %v", err)
	}
	const want = "system:serviceaccount:dell-csm-operator:dell-csm-operator-manager-service-account"
	if !strings.Contains(rendered, want) {
		t.Errorf("default render does not name %q", want)
	}
}

func TestResolveOperatorIdentity(t *testing.T) {
	got := resolveOperatorIdentity("a <OPERATOR_NAMESPACE> b <OPERATOR_SA_NAME> c <OPERATOR_NAMESPACE>", "ns", "sa")
	if want := "a ns b sa c ns"; got != want {
		t.Errorf("got %q, want %q", got, want)
	}
}

type tenantManifestDoc struct {
	Kind     string `json:"kind"`
	Metadata struct {
		Name      string `json:"name"`
		Namespace string `json:"namespace"`
	} `json:"metadata"`
	Rules []struct {
		APIGroups []string `json:"apiGroups"`
		Resources []string `json:"resources"`
		Verbs     []string `json:"verbs"`
	} `json:"rules"`
	RoleRef struct {
		Kind string `json:"kind"`
		Name string `json:"name"`
	} `json:"roleRef"`
	Subjects []struct {
		Kind      string `json:"kind"`
		Name      string `json:"name"`
		Namespace string `json:"namespace"`
	} `json:"subjects"`
}

func parseTenantManifest(t *testing.T, manifest string) map[string][]tenantManifestDoc {
	t.Helper()
	byKind := map[string][]tenantManifestDoc{}
	for _, raw := range strings.Split(manifest, "\n---\n") {
		raw = strings.TrimPrefix(strings.TrimSpace(raw), "---")
		if strings.TrimSpace(raw) == "" {
			continue
		}
		var d tenantManifestDoc
		if err := yaml.Unmarshal([]byte(raw), &d); err != nil {
			t.Fatalf("manifest document does not parse: %v\n%s", err, raw)
		}
		byKind[d.Kind] = append(byKind[d.Kind], d)
	}
	return byKind
}

// The tenant must be self-sufficient: its ClusterRoleBinding must reference a ClusterRole that the
// same manifest creates. Binding to the operator's containerstoragemodule-editor-role, which is not
// part of the operator install, left the tenant without any access, so RBAC rejected every request
// before the policy under test was evaluated.
func TestMinimalRightsTenantManifest(t *testing.T) {
	for _, tc := range []struct{ sa, ns string }{
		{"test-user", "csm-authz-boundary-tenant"},
		{"tenant-b", "other-ns"},
	} {
		t.Run(tc.sa, func(t *testing.T) {
			docs := parseTenantManifest(t, minimalRightsTenantManifest(tc.sa, tc.ns))
			for _, kind := range []string{"Namespace", "ServiceAccount", "Role", "RoleBinding", "ClusterRole", "ClusterRoleBinding"} {
				if len(docs[kind]) != 1 {
					t.Fatalf("expected exactly one %s, found %d", kind, len(docs[kind]))
				}
			}

			clusterRole, crb := docs["ClusterRole"][0], docs["ClusterRoleBinding"][0]
			if crb.RoleRef.Kind != "ClusterRole" || crb.RoleRef.Name != clusterRole.Metadata.Name {
				t.Errorf("ClusterRoleBinding references %s/%s, want the ClusterRole %q defined in the same manifest",
					crb.RoleRef.Kind, crb.RoleRef.Name, clusterRole.Metadata.Name)
			}
			if crb.RoleRef.Name == "containerstoragemodule-editor-role" {
				t.Errorf("tenant must not depend on the operator-shipped containerstoragemodule-editor-role")
			}
			if want := tc.sa + "-csm-editor"; clusterRole.Metadata.Name != want || crb.Metadata.Name != want {
				t.Errorf("ClusterRole/Binding names = %q/%q, want %q (deleteMinimalRightsTenant removes that name)",
					clusterRole.Metadata.Name, crb.Metadata.Name, want)
			}
			if len(crb.Subjects) != 1 || crb.Subjects[0].Kind != "ServiceAccount" || crb.Subjects[0].Name != tc.sa || crb.Subjects[0].Namespace != tc.ns {
				t.Errorf("ClusterRoleBinding subject = %+v, want ServiceAccount %s/%s", crb.Subjects, tc.ns, tc.sa)
			}

			// Minimal rights: CSM access only, none of the cluster rights the policy checks, no wildcards.
			allowedResources := map[string]bool{"containerstoragemodules": true, "containerstoragemodules/status": true}
			for _, r := range clusterRole.Rules {
				if len(r.APIGroups) != 1 || r.APIGroups[0] != "storage.dell.com" {
					t.Errorf("ClusterRole rule has apiGroups %v, want only storage.dell.com", r.APIGroups)
				}
				for _, res := range r.Resources {
					if !allowedResources[res] {
						t.Errorf("ClusterRole grants unexpected resource %q", res)
					}
				}
				for _, v := range r.Verbs {
					if v == "*" {
						t.Errorf("ClusterRole must not use wildcard verbs")
					}
				}
			}
			for _, r := range docs["Role"][0].Rules {
				if len(r.Resources) != 1 || r.Resources[0] != "secrets" {
					t.Errorf("namespaced Role grants %v, want only secrets", r.Resources)
				}
			}
		})
	}
}

func TestParseCanI(t *testing.T) {
	tests := []struct {
		name        string
		stdout      string
		wantAllowed bool
		wantOK      bool
	}{
		{"yes", "yes\n", true, true},
		{"no", "no\n", false, true},
		{"warning before the answer", "Warning: resource 'nodes' is not namespace scoped\n\nno\n", false, true},
		{"empty output is not an answer", "", false, false},
		{"unexpected output is not an answer", "error: something else\n", false, false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			allowed, ok := parseCanI(tt.stdout)
			if allowed != tt.wantAllowed || ok != tt.wantOK {
				t.Errorf("parseCanI(%q) = (%v, %v), want (%v, %v)", tt.stdout, allowed, ok, tt.wantAllowed, tt.wantOK)
			}
		})
	}
}

// Messages are the ones captured from a real cluster: an RBAC rejection (which still mentions the
// ContainerStorageModule kind, and previously satisfied the deny assertion) and genuine policy denials.
func TestIsAuthzBoundaryDenial(t *testing.T) {
	const rbacRejection = `Error from server (Forbidden): error when retrieving current configuration of:
Resource: "storage.dell.com/v1, Resource=containerstoragemodules", GroupVersionKind: "storage.dell.com/v1, Kind=ContainerStorageModule"
Name: "authz-boundary-powerflex", Namespace: "csm-authz-boundary-tenant"
containerstoragemodules.storage.dell.com "authz-boundary-powerflex" is forbidden: User "system:serviceaccount:csm-authz-boundary-tenant:test-user" cannot get resource "containerstoragemodules" in API group "storage.dell.com" in the namespace "csm-authz-boundary-tenant": RBAC: clusterrole.rbac.authorization.k8s.io "containerstoragemodule-editor-role" not found`
	const policyDenial = `The containerstoragemodules "verify-pflex" is invalid: : ValidatingAdmissionPolicy 'csm-authorization-boundary.storage.dell.com' with binding 'csm-authorization-boundary-binding.storage.dell.com' denied request: requester may not create ClusterRoleBindings; creating a ContainerStorageModule provisions cluster-scoped RBAC (cluster-admin-equivalent operation)`
	const ocpPolicyDenial = `ValidatingAdmissionPolicy 'csm-authorization-boundary-ocp.storage.dell.com' with binding 'csm-authorization-boundary-ocp-binding.storage.dell.com' denied request: requester may not use the privileged SCC`

	if isAuthzBoundaryDenial(rbacRejection) {
		t.Error("an RBAC rejection must not count as an authorization-boundary denial")
	}
	if !isAuthzBoundaryDenial(policyDenial) {
		t.Error("a policy denial must be recognised")
	}
	if !isAuthzBoundaryDenial(ocpPolicyDenial) {
		t.Error("an OpenShift policy denial must be recognised")
	}
	if isAuthzBoundaryDenial("") {
		t.Error("empty output is not a denial")
	}
}

// isDeniedByPolicy must tell the OpenShift policy from the base policy, which the prefix match in
// isAuthzBoundaryDenial cannot. The messages are in the form the API server prints.
func TestIsDeniedByPolicy(t *testing.T) {
	const baseDenial = `ValidatingAdmissionPolicy 'csm-authorization-boundary.storage.dell.com' with binding 'csm-authorization-boundary-binding.storage.dell.com' denied request: requester may not create ClusterRoleBindings`
	const ocpDenial = `ValidatingAdmissionPolicy 'csm-authorization-boundary-ocp.storage.dell.com' with binding 'csm-authorization-boundary-ocp-binding.storage.dell.com' denied request: requester may not use the privileged SCC; CSM node DaemonSets require it`

	if !isDeniedByPolicy(ocpDenial, authzBoundaryOCPPolicyName, authzBoundaryOCPDenialMessage) {
		t.Error("an OpenShift policy denial must be recognised")
	}
	if isDeniedByPolicy(baseDenial, authzBoundaryOCPPolicyName, authzBoundaryOCPDenialMessage) {
		t.Error("a base policy denial must not count as an OpenShift policy denial")
	}
	if !isAuthzBoundaryDenial(baseDenial) {
		t.Error("control: the broad matcher accepts the base policy denial, which is why it cannot prove the OpenShift policy")
	}
	// the right policy name with the wrong message (or the reverse) is not enough
	if isDeniedByPolicy(`ValidatingAdmissionPolicy 'csm-authorization-boundary-ocp.storage.dell.com' denied request: something else`, authzBoundaryOCPPolicyName, authzBoundaryOCPDenialMessage) {
		t.Error("the message must match too")
	}
	if isDeniedByPolicy("requester may not use the privileged SCC", authzBoundaryOCPPolicyName, authzBoundaryOCPDenialMessage) {
		t.Error("the policy name must match too")
	}
	if isDeniedByPolicy("", authzBoundaryOCPPolicyName, authzBoundaryOCPDenialMessage) {
		t.Error("empty output is not a denial")
	}
}

// The name and message the e2e asserts on must be the ones the shipped OpenShift policy carries.
func TestOCPDenialConstantsMatchShippedPolicy(t *testing.T) {
	raw, err := os.ReadFile(testPolicyOCP)
	if err != nil {
		t.Fatal(err)
	}
	// the policy YAML folds its message across lines, so compare on whitespace-normalised text
	text := strings.Join(strings.Fields(string(raw)), " ")
	if !strings.Contains(text, "name: "+authzBoundaryOCPPolicyName) {
		t.Errorf("policy name %q not found in %s", authzBoundaryOCPPolicyName, testPolicyOCP)
	}
	if !strings.Contains(text, authzBoundaryOCPDenialMessage) {
		t.Errorf("denial message %q not found in %s", authzBoundaryOCPDenialMessage, testPolicyOCP)
	}
}

// The required-rights tenant holds every right the base policy needs for the scenarios' PowerFlex CR and
// no SCC right; the partial-rights tenant holds only the three original rights. The scenarios depend on
// exactly that split, so pin it.
func TestRequiredAndPartialRightsTenantManifests(t *testing.T) {
	required := requiredRightsRoleManifest("u", "ns")
	partial := partialRightsRoleManifest("u", "ns")

	for _, want := range []string{"clusterrolebindings", "nodes", "persistentvolumes",
		"customresourcedefinitions", "namespaces", "configmaps"} {
		if !strings.Contains(required, want) {
			t.Errorf("required-rights role is missing %s", want)
		}
	}
	for _, want := range []string{"clusterrolebindings", "nodes", "persistentvolumes"} {
		if !strings.Contains(partial, want) {
			t.Errorf("partial-rights role is missing %s", want)
		}
	}
	for _, mustNot := range []string{"customresourcedefinitions", "namespaces", "configmaps"} {
		if strings.Contains(partial, mustNot) {
			t.Errorf("partial-rights role must not grant %s: it exists to be denied for lacking it", mustNot)
		}
	}
	for name, m := range map[string]string{"required-rights": required, "partial-rights": partial} {
		if strings.Contains(m, "securitycontextconstraints") {
			t.Errorf("%s role must not grant any SCC right, or the OpenShift policy would admit it", name)
		}
	}
	if !strings.Contains(required, "name: u-required-rights") || !strings.Contains(partial, "name: u-partial-rights") {
		t.Error("role names must carry the suffix deleteRightsTenant removes")
	}
	scc := privilegedSCCRoleManifest("u", "ns")
	if !strings.Contains(scc, "resourceNames: [\"privileged\"]") || !strings.Contains(scc, `verbs: ["use"]`) {
		t.Error("SCC grant must be `use` on the privileged SCC only")
	}
}

// The rights the e2e tenants hold must match what the policy source requires, or the scenarios would
// pass or fail for the wrong reason. The policy source is the single definition.
func TestTenantRightsMatchThePolicySource(t *testing.T) {
	raw, err := os.ReadFile(testPolicyK8s)
	if err != nil {
		t.Fatal(err)
	}
	text := string(raw)
	for _, r := range append(append([]tenantRight{}, originalThreeRights...), powerflexExtraRights...) {
		name := strings.SplitN(r.resource, ".", 2)[0]
		if !strings.Contains(text, ".resource('"+name+"').check('"+r.verb+"')") {
			t.Errorf("the policy source does not check %s %s, yet the e2e tenants are built around it", r.verb, name)
		}
	}
}

// Every step of every authorization-boundary scenario must be recognised, and by exactly ONE step
// definition: the runner uses the first match, so an overlapping pattern would run the wrong handler.
// The scenarios cannot run without a cluster, so this is where a typo would otherwise surface.
func TestAuthorizationBoundaryScenarioStepsAreRegisteredExactlyOnce(t *testing.T) {
	raw, err := os.ReadFile(filepath.Join("..", "testfiles", "scenarios.yaml"))
	if err != nil {
		t.Fatal(err)
	}
	var scenarios []struct {
		Scenario string   `json:"scenario"`
		Steps    []string `json:"steps"`
	}
	if err := yaml.Unmarshal(raw, &scenarios); err != nil {
		t.Fatal(err)
	}
	runner := &Runner{}
	StepRunnerInit(runner, nil, nil)

	checked := 0
	for _, sc := range scenarios {
		if !strings.HasPrefix(sc.Scenario, "Authorization boundary") {
			continue
		}
		for _, step := range sc.Steps {
			step = strings.Join(strings.Fields(step), " ") // folded YAML strings
			var matches []string
			for _, def := range runner.Definitions {
				if def.Expr.MatchString(step) {
					matches = append(matches, def.Expr.String())
				}
			}
			checked++
			if len(matches) != 1 {
				t.Errorf("scenario %q step %q matches %d step definitions (want exactly 1): %v", sc.Scenario, step, len(matches), matches)
			}
		}
	}
	if checked == 0 {
		t.Fatal("no authorization-boundary scenario steps were checked")
	}
}

func TestHasAPIGroup(t *testing.T) {
	groups := &metav1.APIGroupList{Groups: []metav1.APIGroup{{Name: "apps"}, {Name: openShiftAPIGroup}}}
	if !hasAPIGroup(groups, openShiftAPIGroup) {
		t.Error("the OpenShift API group must be found")
	}
	if hasAPIGroup(&metav1.APIGroupList{Groups: []metav1.APIGroup{{Name: "apps"}}}, openShiftAPIGroup) {
		t.Error("a cluster without the group is not OpenShift")
	}
	if hasAPIGroup(nil, openShiftAPIGroup) {
		t.Error("nil group list is not OpenShift")
	}
}

// discoveryServer serves just enough of the discovery API for ServerGroups().
func discoveryServer(t *testing.T, groups ...string) *Step {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/api":
			_ = json.NewEncoder(w).Encode(metav1.APIVersions{TypeMeta: metav1.TypeMeta{Kind: "APIVersions"}, Versions: []string{"v1"}})
		case "/apis":
			list := metav1.APIGroupList{TypeMeta: metav1.TypeMeta{Kind: "APIGroupList", APIVersion: "v1"}}
			for _, g := range groups {
				list.Groups = append(list.Groups, metav1.APIGroup{Name: g})
			}
			_ = json.NewEncoder(w).Encode(list)
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(srv.Close)
	cs, err := kubernetes.NewForConfig(&rest.Config{Host: srv.URL})
	if err != nil {
		t.Fatal(err)
	}
	return &Step{clientSet: cs}
}

func TestIsOpenShiftCluster(t *testing.T) {
	if got, err := discoveryServer(t, "apps", openShiftAPIGroup).isOpenShiftCluster(); err != nil || !got {
		t.Errorf("OpenShift cluster: got (%v, %v), want (true, nil)", got, err)
	}
	if got, err := discoveryServer(t, "apps").isOpenShiftCluster(); err != nil || got {
		t.Errorf("Kubernetes cluster: got (%v, %v), want (false, nil)", got, err)
	}
}

// On a cluster that is not OpenShift the Given step must return a SKIP: error (which the runner
// records as a skipped scenario), without touching any operator pod.
func TestValidateOpenShiftTestEnvironmentSkipsOnKubernetes(t *testing.T) {
	err := discoveryServer(t, "apps").validateOpenShiftTestEnvironment(Resource{})
	if err == nil || !strings.HasPrefix(err.Error(), "SKIP:") {
		t.Errorf("want a SKIP: error on Kubernetes, got %v", err)
	}
}

// A discovery failure must be an ordinary error, never a silent skip: a skip would hide the
// OpenShift enforcement tests on a cluster where they should have run.
func TestValidateOpenShiftTestEnvironmentDiscoveryFailureIsNotASkip(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		http.Error(w, "boom", http.StatusInternalServerError)
	}))
	defer srv.Close()
	cs, err := kubernetes.NewForConfig(&rest.Config{Host: srv.URL})
	if err != nil {
		t.Fatal(err)
	}
	err = (&Step{clientSet: cs}).validateOpenShiftTestEnvironment(Resource{})
	if err == nil || strings.HasPrefix(err.Error(), "SKIP:") {
		t.Errorf("want a non-skip error when discovery fails, got %v", err)
	}
}

// Every scenario that installs the OpenShift overlay policy, or relies on the privileged-SCC right
// it checks, must begin with the OpenShift Given step, so it skips (rather than fails or tests a
// non-existent API group) on Kubernetes.
func TestOpenShiftOnlyScenariosStartWithOpenShiftGiven(t *testing.T) {
	raw, err := os.ReadFile(filepath.Join("..", "testfiles", "scenarios.yaml"))
	if err != nil {
		t.Fatal(err)
	}
	var scenarios []struct {
		Scenario string   `json:"scenario"`
		Steps    []string `json:"steps"`
	}
	if err := yaml.Unmarshal(raw, &scenarios); err != nil {
		t.Fatal(err)
	}
	found := 0
	for _, sc := range scenarios {
		needsOpenShift := false
		for _, st := range sc.Steps {
			if st == "Install authorization-boundary policy for OpenShift" ||
				strings.HasPrefix(st, "Grant privileged SCC use") ||
				strings.Contains(st, "is denied by the OpenShift policy") {
				needsOpenShift = true
			}
		}
		if !needsOpenShift {
			continue
		}
		found++
		if len(sc.Steps) == 0 || sc.Steps[0] != "Given an OpenShift environment, and CSM operator installed" {
			t.Errorf("scenario %q needs OpenShift but does not start with the OpenShift Given step", sc.Scenario)
		}
	}
	// two required-rights scenarios plus the two minimal-rights scenarios that install the overlay
	if found != 4 {
		t.Errorf("expected 4 OpenShift-only authorization-boundary scenarios, found %d", found)
	}
}
