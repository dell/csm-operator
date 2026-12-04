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
	"slices"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	admissionv1 "k8s.io/api/admissionregistration/v1"
	rbacv1 "k8s.io/api/rbac/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/client-go/kubernetes"
	"k8s.io/client-go/kubernetes/fake"
	k8stesting "k8s.io/client-go/testing"
	"sigs.k8s.io/yaml"
)

// bindingFor returns a binding named after the policy it references; actions default to Deny.
func bindingFor(policyName string, actions ...admissionv1.ValidationAction) *admissionv1.ValidatingAdmissionPolicyBinding {
	if len(actions) == 0 {
		actions = []admissionv1.ValidationAction{admissionv1.Deny}
	}
	return &admissionv1.ValidatingAdmissionPolicyBinding{
		ObjectMeta: metav1.ObjectMeta{Name: policyName + "-binding"},
		Spec:       admissionv1.ValidatingAdmissionPolicyBindingSpec{PolicyName: policyName, ValidationActions: actions},
	}
}

func policyOnly(name string) *admissionv1.ValidatingAdmissionPolicy {
	return &admissionv1.ValidatingAdmissionPolicy{ObjectMeta: metav1.ObjectMeta{Name: name}}
}

func TestCheckAuthzBoundaryPolicy(t *testing.T) {
	ctx := context.Background()

	t.Run("present", func(t *testing.T) {
		cs := fake.NewSimpleClientset(policyOnly(AuthzBoundaryPolicyName), bindingFor(AuthzBoundaryPolicyName))
		state, err := CheckAuthzBoundaryPolicy(ctx, cs)
		assert.NoError(t, err)
		assert.Equal(t, AuthzBoundaryPolicyPresent, state)
	})

	t.Run("missing", func(t *testing.T) {
		state, err := CheckAuthzBoundaryPolicy(ctx, fake.NewSimpleClientset())
		assert.NoError(t, err)
		assert.Equal(t, AuthzBoundaryPolicyMissing, state)
	})

	t.Run("forbidden is unknown, not missing", func(t *testing.T) {
		cs := fake.NewSimpleClientset()
		cs.PrependReactor("get", "validatingadmissionpolicies", func(k8stesting.Action) (bool, runtime.Object, error) {
			return true, nil, apierrors.NewForbidden(schema.GroupResource{Resource: "validatingadmissionpolicies"}, AuthzBoundaryPolicyName, assert.AnError)
		})
		state, err := CheckAuthzBoundaryPolicy(ctx, cs)
		assert.Error(t, err)
		assert.Equal(t, AuthzBoundaryPolicyUnknown, state)
	})

	t.Run("nil client is unknown", func(t *testing.T) {
		state, err := CheckAuthzBoundaryPolicy(ctx, nil)
		assert.NoError(t, err)
		assert.Equal(t, AuthzBoundaryPolicyUnknown, state)
	})

	t.Run("client that panics is unknown, not a crash", func(t *testing.T) {
		// An empty Clientset has nil typed sub-clients and panics on use.
		state, err := CheckAuthzBoundaryPolicy(ctx, &kubernetes.Clientset{})
		assert.Error(t, err)
		assert.Equal(t, AuthzBoundaryPolicyUnknown, state)
	})
}

func policyWithExclusion(expression string) *admissionv1.ValidatingAdmissionPolicy {
	return &admissionv1.ValidatingAdmissionPolicy{
		ObjectMeta: metav1.ObjectMeta{Name: AuthzBoundaryPolicyName},
		Spec: admissionv1.ValidatingAdmissionPolicySpec{
			MatchConditions: []admissionv1.MatchCondition{
				{Name: "create-or-spec-change", Expression: "request.operation == 'CREATE'"},
				{Name: AuthzBoundaryExclusionConditionName, Expression: expression},
			},
		},
	}
}

func TestOperatorExclusionMatchesNamespace(t *testing.T) {
	const expr = "request.userInfo.username != 'system:serviceaccount:openshift-operators:dell-csm-operator-manager-service-account'"

	tests := []struct {
		name      string
		policy    *admissionv1.ValidatingAdmissionPolicy
		namespace string
		want      bool
	}{
		{"matching namespace", policyWithExclusion(expr), "openshift-operators", true},
		{"different namespace", policyWithExclusion(expr), "dell-csm-operator", false},
		{"namespace that is only a prefix does not match", policyWithExclusion(expr), "openshift", false},
		{"namespace that is only a suffix does not match", policyWithExclusion(expr), "operators", false},
		{"nil policy", nil, "openshift-operators", false},
		{"policy without exclusion condition", &admissionv1.ValidatingAdmissionPolicy{}, "openshift-operators", false},
		{
			"namespace named only in another condition does not match",
			&admissionv1.ValidatingAdmissionPolicy{Spec: admissionv1.ValidatingAdmissionPolicySpec{
				MatchConditions: []admissionv1.MatchCondition{{Name: "other", Expression: expr}},
			}},
			"openshift-operators", false,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			assert.Equal(t, tt.want, OperatorExclusionMatchesNamespace(tt.policy, tt.namespace))
		})
	}
}

func TestCheckAuthzBoundaryOCPPolicy(t *testing.T) {
	ctx := context.Background()

	t.Run("present", func(t *testing.T) {
		state, err := CheckAuthzBoundaryOCPPolicy(ctx, fake.NewSimpleClientset(policyOnly(AuthzBoundaryOCPPolicyName), bindingFor(AuthzBoundaryOCPPolicyName)))
		assert.NoError(t, err)
		assert.Equal(t, AuthzBoundaryPolicyPresent, state)
	})

	t.Run("base policy alone does not satisfy it", func(t *testing.T) {
		state, err := CheckAuthzBoundaryOCPPolicy(ctx, fake.NewSimpleClientset(policyOnly(AuthzBoundaryPolicyName), bindingFor(AuthzBoundaryPolicyName)))
		assert.NoError(t, err)
		assert.Equal(t, AuthzBoundaryPolicyMissing, state)
	})

	t.Run("forbidden is unknown, not missing", func(t *testing.T) {
		cs := fake.NewSimpleClientset()
		cs.PrependReactor("get", "validatingadmissionpolicies", func(k8stesting.Action) (bool, runtime.Object, error) {
			return true, nil, apierrors.NewForbidden(schema.GroupResource{Resource: "validatingadmissionpolicies"}, AuthzBoundaryOCPPolicyName, assert.AnError)
		})
		state, err := CheckAuthzBoundaryOCPPolicy(ctx, cs)
		assert.Error(t, err)
		assert.Equal(t, AuthzBoundaryPolicyUnknown, state)
	})

	t.Run("nil client is unknown", func(t *testing.T) {
		state, err := CheckAuthzBoundaryOCPPolicy(ctx, nil)
		assert.NoError(t, err)
		assert.Equal(t, AuthzBoundaryPolicyUnknown, state)
	})
}

func TestCheckAuthzBoundaryPolicyExclusion(t *testing.T) {
	ctx := context.Background()
	expr := "request.userInfo.username != 'system:serviceaccount:dell-csm-operator:dell-csm-operator-manager-service-account'"

	t.Run("present and exclusion matches", func(t *testing.T) {
		state, matches, err := CheckAuthzBoundaryPolicyExclusion(ctx, fake.NewSimpleClientset(policyWithExclusion(expr), bindingFor(AuthzBoundaryPolicyName)), "dell-csm-operator")
		assert.NoError(t, err)
		assert.Equal(t, AuthzBoundaryPolicyPresent, state)
		assert.True(t, matches)
	})

	t.Run("present but exclusion names another namespace", func(t *testing.T) {
		state, matches, err := CheckAuthzBoundaryPolicyExclusion(ctx, fake.NewSimpleClientset(policyWithExclusion(expr), bindingFor(AuthzBoundaryPolicyName)), "openshift-operators")
		assert.NoError(t, err)
		assert.Equal(t, AuthzBoundaryPolicyPresent, state)
		assert.False(t, matches)
	})

	t.Run("missing", func(t *testing.T) {
		state, matches, err := CheckAuthzBoundaryPolicyExclusion(ctx, fake.NewSimpleClientset(), "dell-csm-operator")
		assert.NoError(t, err)
		assert.Equal(t, AuthzBoundaryPolicyMissing, state)
		assert.False(t, matches)
	})

	t.Run("forbidden is unknown", func(t *testing.T) {
		cs := fake.NewSimpleClientset()
		cs.PrependReactor("get", "validatingadmissionpolicies", func(k8stesting.Action) (bool, runtime.Object, error) {
			return true, nil, apierrors.NewForbidden(schema.GroupResource{Resource: "validatingadmissionpolicies"}, AuthzBoundaryPolicyName, assert.AnError)
		})
		state, matches, err := CheckAuthzBoundaryPolicyExclusion(ctx, cs, "dell-csm-operator")
		assert.Error(t, err)
		assert.Equal(t, AuthzBoundaryPolicyUnknown, state)
		assert.False(t, matches)
	})

	t.Run("nil client is unknown", func(t *testing.T) {
		state, matches, err := CheckAuthzBoundaryPolicyExclusion(ctx, nil, "dell-csm-operator")
		assert.NoError(t, err)
		assert.Equal(t, AuthzBoundaryPolicyUnknown, state)
		assert.False(t, matches)
	})
}

// A policy without a binding that denies enforces nothing. Each case below was run against a real
// Kubernetes API server: the CR create by an unauthorized tenant was admitted in every one of them
// except the Deny binding.
func TestCheckAuthzBoundaryPolicyBindings(t *testing.T) {
	ctx := context.Background()
	deny, audit, warn := admissionv1.Deny, admissionv1.Audit, admissionv1.Warn
	narrowed := bindingFor(AuthzBoundaryPolicyName)
	narrowed.Spec.MatchResources = &admissionv1.MatchResources{NamespaceSelector: &metav1.LabelSelector{MatchLabels: map[string]string{"team": "a"}}}
	other := bindingFor("some-other-policy")

	tests := []struct {
		name string
		objs []runtime.Object
		want AuthzBoundaryPolicyState
	}{
		{"policy only, no binding", []runtime.Object{policyOnly(AuthzBoundaryPolicyName)}, AuthzBoundaryPolicyNotEnforced},
		{"binding with Deny", []runtime.Object{policyOnly(AuthzBoundaryPolicyName), bindingFor(AuthzBoundaryPolicyName, deny)}, AuthzBoundaryPolicyPresent},
		{"binding with Deny and Audit", []runtime.Object{policyOnly(AuthzBoundaryPolicyName), bindingFor(AuthzBoundaryPolicyName, deny, audit)}, AuthzBoundaryPolicyPresent},
		{"binding with Audit only", []runtime.Object{policyOnly(AuthzBoundaryPolicyName), bindingFor(AuthzBoundaryPolicyName, audit)}, AuthzBoundaryPolicyNotEnforced},
		{"binding with Warn only", []runtime.Object{policyOnly(AuthzBoundaryPolicyName), bindingFor(AuthzBoundaryPolicyName, warn)}, AuthzBoundaryPolicyNotEnforced},
		{"binding with Warn and Audit", []runtime.Object{policyOnly(AuthzBoundaryPolicyName), bindingFor(AuthzBoundaryPolicyName, warn, audit)}, AuthzBoundaryPolicyNotEnforced},
		{"binding references another policy", []runtime.Object{policyOnly(AuthzBoundaryPolicyName), other}, AuthzBoundaryPolicyNotEnforced},
		{"binding with a different name is still recognised", []runtime.Object{policyOnly(AuthzBoundaryPolicyName), func() runtime.Object {
			b := bindingFor(AuthzBoundaryPolicyName)
			b.Name = "renamed-by-the-admin"
			return b
		}()}, AuthzBoundaryPolicyPresent},
		{"unrelated bindings do not count", []runtime.Object{policyOnly(AuthzBoundaryPolicyName), other, bindingFor(AuthzBoundaryPolicyName, audit)}, AuthzBoundaryPolicyNotEnforced},
		{"a narrowed Deny binding still counts as enforced", []runtime.Object{policyOnly(AuthzBoundaryPolicyName), narrowed}, AuthzBoundaryPolicyPresent},
		{"binding without a policy is Missing", []runtime.Object{bindingFor(AuthzBoundaryPolicyName)}, AuthzBoundaryPolicyMissing},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			state, err := CheckAuthzBoundaryPolicy(ctx, fake.NewSimpleClientset(tt.objs...))
			assert.NoError(t, err)
			assert.Equal(t, tt.want, state)
		})
	}

	t.Run("OpenShift policy: binding is required for it too", func(t *testing.T) {
		state, err := CheckAuthzBoundaryOCPPolicy(ctx, fake.NewSimpleClientset(policyOnly(AuthzBoundaryOCPPolicyName), bindingFor(AuthzBoundaryPolicyName)))
		assert.NoError(t, err)
		assert.Equal(t, AuthzBoundaryPolicyNotEnforced, state, "the base binding must not satisfy the OpenShift policy")
	})

	t.Run("exclusion check reports NotEnforced and never a match", func(t *testing.T) {
		state, matches, err := CheckAuthzBoundaryPolicyExclusion(ctx, fake.NewSimpleClientset(policyWithExclusion("x")), "dell-csm-operator")
		assert.NoError(t, err)
		assert.Equal(t, AuthzBoundaryPolicyNotEnforced, state)
		assert.False(t, matches)
	})

	t.Run("not being able to list bindings is Unknown, never a false alarm", func(t *testing.T) {
		cs := fake.NewSimpleClientset(policyOnly(AuthzBoundaryPolicyName))
		cs.PrependReactor("list", "validatingadmissionpolicybindings", func(k8stesting.Action) (bool, runtime.Object, error) {
			return true, nil, apierrors.NewForbidden(schema.GroupResource{Resource: "validatingadmissionpolicybindings"}, "", assert.AnError)
		})
		state, err := CheckAuthzBoundaryPolicy(ctx, cs)
		assert.Error(t, err)
		assert.Equal(t, AuthzBoundaryPolicyUnknown, state)
	})
}

func TestPolicyEnforcedByBindings(t *testing.T) {
	sel := &metav1.LabelSelector{MatchLabels: map[string]string{"a": "b"}}
	narrow := func(policy string) admissionv1.ValidatingAdmissionPolicyBinding {
		b := *bindingFor(policy)
		b.Spec.MatchResources = &admissionv1.MatchResources{ObjectSelector: sel}
		return b
	}
	plain := *bindingFor(AuthzBoundaryPolicyName)
	empty := *bindingFor(AuthzBoundaryPolicyName)
	empty.Spec.MatchResources = &admissionv1.MatchResources{}

	enforced, narrowed := PolicyEnforcedByBindings(nil, AuthzBoundaryPolicyName)
	assert.False(t, enforced)
	assert.False(t, narrowed)

	enforced, narrowed = PolicyEnforcedByBindings([]admissionv1.ValidatingAdmissionPolicyBinding{plain}, AuthzBoundaryPolicyName)
	assert.True(t, enforced)
	assert.False(t, narrowed)

	enforced, narrowed = PolicyEnforcedByBindings([]admissionv1.ValidatingAdmissionPolicyBinding{empty}, AuthzBoundaryPolicyName)
	assert.True(t, enforced)
	assert.False(t, narrowed, "an empty matchResources selects everything")

	enforced, narrowed = PolicyEnforcedByBindings([]admissionv1.ValidatingAdmissionPolicyBinding{narrow(AuthzBoundaryPolicyName)}, AuthzBoundaryPolicyName)
	assert.True(t, enforced)
	assert.True(t, narrowed)

	enforced, narrowed = PolicyEnforcedByBindings([]admissionv1.ValidatingAdmissionPolicyBinding{narrow(AuthzBoundaryPolicyName), plain}, AuthzBoundaryPolicyName)
	assert.True(t, enforced)
	assert.False(t, narrowed, "one unrestricted Deny binding covers everything")
}

func TestAuthzBoundaryNotEnforcedMessages(t *testing.T) {
	assert.Contains(t, AuthzBoundaryPolicyNotEnforcedMessage, "Deny")
	assert.Contains(t, AuthzBoundaryPolicyNotEnforcedMessage, AuthzBoundaryPolicyName)
	assert.Contains(t, AuthzBoundaryOCPPolicyNotEnforcedMessage, AuthzBoundaryOCPPolicyName)
}

// The binding check needs the operator to list bindings. The verb must be present in every place
// RBAC is defined or generated, or an upgraded operator silently degrades to "Unknown".
func TestAuthzBoundaryRBACIsConsistent(t *testing.T) {
	allows := func(rules []rbacv1.PolicyRule, resource, verb string) bool {
		for _, r := range rules {
			if !slices.Contains(r.APIGroups, "admissionregistration.k8s.io") || !slices.Contains(r.Resources, resource) {
				continue
			}
			if slices.Contains(r.Verbs, verb) || slices.Contains(r.Verbs, "*") {
				return true
			}
		}
		return false
	}
	check := func(t *testing.T, where string, rules []rbacv1.PolicyRule) {
		t.Helper()
		assert.True(t, allows(rules, "validatingadmissionpolicies", "get"), "%s: get validatingadmissionpolicies", where)
		assert.True(t, allows(rules, "validatingadmissionpolicybindings", "list"), "%s: list validatingadmissionpolicybindings", where)
	}
	clusterRoleRules := func(t *testing.T, rel string) (out [][]rbacv1.PolicyRule) {
		raw, err := os.ReadFile(filepath.Join("..", "..", rel)) // #nosec G304 -- fixed in-repo artifact
		if err != nil {
			t.Fatalf("read %s: %v", rel, err)
		}
		for _, doc := range strings.Split(string(raw), "\n---\n") {
			var cr rbacv1.ClusterRole
			if err := yaml.Unmarshal([]byte(doc), &cr); err == nil && cr.Kind == "ClusterRole" && allows(cr.Rules, "validatingwebhookconfigurations", "create") {
				out = append(out, cr.Rules)
			}
		}
		return out
	}

	for _, rel := range []string{"config/rbac/role.yaml", "deploy/operator.yaml"} {
		rulesets := clusterRoleRules(t, rel)
		if assert.NotEmpty(t, rulesets, "the operator ClusterRole must be found in %s", rel) {
			for _, rules := range rulesets {
				check(t, rel, rules)
			}
		}
	}

	raw, err := os.ReadFile(filepath.Join("..", "..", "bundle", "manifests", "dell-csm-operator.clusterserviceversion.yaml"))
	if err != nil {
		t.Fatal(err)
	}
	var csv struct {
		Spec struct {
			Install struct {
				Spec struct {
					ClusterPermissions []struct {
						Rules []rbacv1.PolicyRule `json:"rules"`
					} `json:"clusterPermissions"`
				} `json:"spec"`
			} `json:"install"`
		} `json:"spec"`
	}
	if err := yaml.Unmarshal(raw, &csv); err != nil {
		t.Fatal(err)
	}
	if assert.NotEmpty(t, csv.Spec.Install.Spec.ClusterPermissions, "CSV clusterPermissions") {
		found := false
		for _, cp := range csv.Spec.Install.Spec.ClusterPermissions {
			if allows(cp.Rules, "validatingwebhookconfigurations", "create") {
				found = true
				check(t, "CSV clusterPermissions", cp.Rules)
			}
		}
		assert.True(t, found, "the operator permissions must be found in the CSV")
	}

	marker, err := os.ReadFile(filepath.Join("..", "..", "controllers", "csm_controller.go"))
	if err != nil {
		t.Fatal(err)
	}
	assert.Contains(t, string(marker), `resources=validatingadmissionpolicies,verbs=get`)
	assert.Contains(t, string(marker), `resources=validatingadmissionpolicybindings,verbs=list`)
}

func TestAuthzBoundaryPolicyMissingMessage(t *testing.T) {
	// The message is the only place an admin is told how to deal with a non-default install.
	assert.NotContains(t, AuthzBoundaryPolicyMissingMessage, "then restart the operator")
	for _, want := range []string{"OPERATOR_NAMESPACE", "OPERATOR_SA_NAME", "config/authorization-boundary-policy/README.md"} {
		assert.Contains(t, AuthzBoundaryPolicyMissingMessage, want)
	}
}

// TestShippedAuthzBoundaryPolicyManifests guards the rendered deploy/ artifacts: they must not
// ship an unresolved placeholder (which would silently match no one), and must exclude the
// standard-install operator ServiceAccount in every policy they contain.
func TestShippedAuthzBoundaryPolicyManifests(t *testing.T) {
	const defaultIdentity = "system:serviceaccount:dell-csm-operator:dell-csm-operator-manager-service-account"
	files := map[string]int{ // file -> expected number of policies
		"authorization-boundary-policy.yaml":     1,
		"authorization-boundary-policy-ocp.yaml": 2,
	}
	for name, wantPolicies := range files {
		t.Run(name, func(t *testing.T) {
			raw, err := os.ReadFile(filepath.Join("..", "..", "deploy", name)) // #nosec G304 -- fixed in-repo artifact
			if err != nil {
				t.Fatalf("read %s: %v", name, err)
			}
			assert.NotContains(t, string(raw), "<OPERATOR_", "unresolved placeholder in %s", name)

			policies := 0
			for _, doc := range strings.Split(string(raw), "\n---\n") {
				var obj struct {
					Kind string `json:"kind"`
				}
				if err := yaml.Unmarshal([]byte(doc), &obj); err != nil || obj.Kind != "ValidatingAdmissionPolicy" {
					continue
				}
				policies++
				var policy admissionv1.ValidatingAdmissionPolicy
				if err := yaml.Unmarshal([]byte(doc), &policy); err != nil {
					t.Fatalf("parse policy in %s: %v", name, err)
				}
				assert.True(t, OperatorExclusionMatchesNamespace(&policy, "dell-csm-operator"), "%s: %s exclusion", name, policy.Name)
				var expr string
				for _, mc := range policy.Spec.MatchConditions {
					if mc.Name == AuthzBoundaryExclusionConditionName {
						expr = mc.Expression
					}
				}
				assert.Contains(t, expr, defaultIdentity, "%s: %s", name, policy.Name)

				// Metadata-only updates are skipped, but the operator turns some storage.dell.com/*
				// annotations (PreUpgradeSnapshot with UpgradeRollbackEligible) into a spec write
				// made by its own, excluded, ServiceAccount. The condition must therefore also fire
				// when one of them changes, or a tenant could change spec by annotation.
				var gate string
				for _, mc := range policy.Spec.MatchConditions {
					if mc.Name == "create-or-spec-change" {
						gate = mc.Expression
					}
				}
				assert.Contains(t, gate, "oldObject.spec != object.spec", "%s: %s spec-change clause", name, policy.Name)
				assert.Contains(t, gate, "startsWith('"+MetadataPrefix+"/')", "%s: %s operator-annotation clause", name, policy.Name)
				assert.NotContains(t, gate, "cel.bind", "%s: %s cel.bind is not available in Kubernetes CEL", name, policy.Name)
			}
			assert.Equal(t, wantPolicies, policies, "policy count in %s", name)

			// every policy needs a binding that denies, or it enforces nothing
			var policyNames []string
			var bindings []admissionv1.ValidatingAdmissionPolicyBinding
			for _, doc := range strings.Split(string(raw), "\n---\n") {
				var kind struct {
					Kind string `json:"kind"`
				}
				_ = yaml.Unmarshal([]byte(doc), &kind)
				switch kind.Kind {
				case "ValidatingAdmissionPolicy":
					var p admissionv1.ValidatingAdmissionPolicy
					if assert.NoError(t, yaml.Unmarshal([]byte(doc), &p)) {
						policyNames = append(policyNames, p.Name)
					}
				case "ValidatingAdmissionPolicyBinding":
					var b admissionv1.ValidatingAdmissionPolicyBinding
					if assert.NoError(t, yaml.Unmarshal([]byte(doc), &b)) {
						bindings = append(bindings, b)
					}
				}
			}
			assert.Len(t, bindings, wantPolicies, "binding count in %s", name)
			for _, pn := range policyNames {
				enforced, narrowed := PolicyEnforcedByBindings(bindings, pn)
				assert.True(t, enforced, "%s: policy %s has no binding with Deny", name, pn)
				assert.False(t, narrowed, "%s: the binding for %s must not narrow what the policy covers", name, pn)
			}
			for _, b := range bindings {
				assert.Contains(t, policyNames, b.Spec.PolicyName, "%s: binding %s references a policy that is not in the file", name, b.Name)
			}
		})
	}
}

// The policy protects annotations by the MetadataPrefix prefix, so every annotation the operator
// reads as an input must carry it.
func TestOperatorInputAnnotationsAreUnderProtectedPrefix(t *testing.T) {
	assert.True(t, strings.HasPrefix(UpgradeRollbackEligibleKey, MetadataPrefix+"/"), UpgradeRollbackEligibleKey)
}
