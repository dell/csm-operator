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
	"fmt"
	"slices"
	"strings"

	admissionv1 "k8s.io/api/admissionregistration/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/kubernetes"

	"github.com/dell/csm-operator/pkg/logger"
)

const (
	// AuthzBoundaryPolicyName is the ValidatingAdmissionPolicy that restricts
	// ContainerStorageModule create/update to authorized principals.
	// See config/authorization-boundary-policy.
	AuthzBoundaryPolicyName = "csm-authorization-boundary.storage.dell.com"

	// AuthzBoundaryOCPPolicyName is the OpenShift overlay ValidatingAdmissionPolicy that adds
	// the privileged-SCC `use` check. It is required in addition to AuthzBoundaryPolicyName on
	// OpenShift. See config/authorization-boundary-policy/ocp.
	AuthzBoundaryOCPPolicyName = "csm-authorization-boundary-ocp.storage.dell.com"

	// AuthzBoundaryExclusionConditionName is the matchCondition in the policy that excludes
	// the operator's own ServiceAccount. Its expression carries
	// system:serviceaccount:<operator namespace>:<operator ServiceAccount>.
	AuthzBoundaryExclusionConditionName = "exclude-operator-sa"

	// AuthzBoundaryPolicyMissingMessage is the warning surfaced (startup log and CR
	// Event) when the policy is not installed, so protection is never silently off.
	AuthzBoundaryPolicyMissingMessage = "WARNING: authorization-boundary ValidatingAdmissionPolicy is NOT installed; " +
		"ContainerStorageModule creation is not restricted to authorized principals. " +
		"Apply deploy/authorization-boundary-policy.yaml (deploy/authorization-boundary-policy-ocp.yaml on OpenShift) " +
		"from the csm-operator repository. The shipped files exclude the operator ServiceAccount " +
		"dell-csm-operator-manager-service-account in namespace dell-csm-operator; for any other operator " +
		"namespace or ServiceAccount, render them first with " +
		"'make static-policy OPERATOR_NAMESPACE=<namespace> OPERATOR_SA_NAME=<serviceaccount>' " +
		"(see config/authorization-boundary-policy/README.md). The operator re-checks on every reconcile; no restart is needed."
)

// AuthzBoundaryOCPPolicyMissingMessage is the warning surfaced (startup log and CR Event) when
// running on OpenShift without the OpenShift overlay policy, so the missing privileged-SCC check
// is never silent.
const AuthzBoundaryOCPPolicyMissingMessage = "WARNING: running on OpenShift but the OpenShift authorization-boundary " +
	"ValidatingAdmissionPolicy is NOT installed; ContainerStorageModule creation is not restricted to " +
	"principals that may use the privileged SCC. Apply deploy/authorization-boundary-policy-ocp.yaml " +
	"(it contains both the base and the OpenShift policy), rendered with 'make static-policy " +
	"OPERATOR_NAMESPACE=<namespace> OPERATOR_SA_NAME=<serviceaccount>' for a non-default operator namespace " +
	"or ServiceAccount (see config/authorization-boundary-policy/README.md)."

// AuthzBoundaryPolicyNotEnforcedMessage is the warning surfaced (startup log and CR Event) when the
// policy exists but no ValidatingAdmissionPolicyBinding makes it deny: a policy without a binding,
// or with a binding that only audits or warns, enforces nothing.
const AuthzBoundaryPolicyNotEnforcedMessage = "WARNING: authorization-boundary ValidatingAdmissionPolicy is installed but NOT enforced; " +
	"no ValidatingAdmissionPolicyBinding references it with validationActions that include Deny, so " +
	"ContainerStorageModule creation is not restricted to authorized principals. Apply the binding that ships in " +
	"deploy/authorization-boundary-policy.yaml (deploy/authorization-boundary-policy-ocp.yaml on OpenShift), or add a " +
	"binding with validationActions: [Deny] for the policy " + AuthzBoundaryPolicyName + " " +
	"(see config/authorization-boundary-policy/README.md)."

// AuthzBoundaryOCPPolicyNotEnforcedMessage is AuthzBoundaryPolicyNotEnforcedMessage for the OpenShift overlay policy.
const AuthzBoundaryOCPPolicyNotEnforcedMessage = "WARNING: running on OpenShift and the OpenShift authorization-boundary " +
	"ValidatingAdmissionPolicy is installed but NOT enforced; no ValidatingAdmissionPolicyBinding references it with " +
	"validationActions that include Deny, so the privileged-SCC check is not applied. Apply the binding that ships in " +
	"deploy/authorization-boundary-policy-ocp.yaml, or add a binding with validationActions: [Deny] for the policy " +
	AuthzBoundaryOCPPolicyName + " (see config/authorization-boundary-policy/README.md)."

// AuthzBoundaryPolicyState is the observed install state of the policy.
type AuthzBoundaryPolicyState int

const (
	// AuthzBoundaryPolicyUnknown means presence could not be determined
	// (e.g. RBAC forbidden, API unavailable).
	AuthzBoundaryPolicyUnknown AuthzBoundaryPolicyState = iota
	// AuthzBoundaryPolicyPresent means the policy is installed.
	AuthzBoundaryPolicyPresent
	// AuthzBoundaryPolicyMissing means the policy is definitively not installed.
	AuthzBoundaryPolicyMissing
	// AuthzBoundaryPolicyNotEnforced means the policy is installed but no binding for it
	// includes Deny in validationActions, so nothing is denied.
	AuthzBoundaryPolicyNotEnforced
)

// CheckAuthzBoundaryPolicy reports whether the authorization-boundary policy is installed and
// enforced. Best-effort and read-only: only a definitive NotFound is Missing; a policy that no
// binding turns into a Deny is NotEnforced; any other error (including being unable to list the
// bindings) is Unknown so a transient/RBAC failure never raises a false alarm.
func CheckAuthzBoundaryPolicy(ctx context.Context, k8sClient kubernetes.Interface) (AuthzBoundaryPolicyState, error) {
	state, _, err := getAuthzBoundaryPolicy(ctx, k8sClient, AuthzBoundaryPolicyName)
	return state, err
}

// CheckAuthzBoundaryOCPPolicy is CheckAuthzBoundaryPolicy for the OpenShift overlay policy.
// Callers should invoke it only when running on OpenShift: the policy must not be installed
// on vanilla Kubernetes, where the security.openshift.io API group does not exist.
func CheckAuthzBoundaryOCPPolicy(ctx context.Context, k8sClient kubernetes.Interface) (AuthzBoundaryPolicyState, error) {
	state, _, err := getAuthzBoundaryPolicy(ctx, k8sClient, AuthzBoundaryOCPPolicyName)
	return state, err
}

// CheckAuthzBoundaryPolicyExclusion is CheckAuthzBoundaryPolicy that, when the policy is
// present, also reports whether its operator-ServiceAccount exclusion names
// operatorNamespace (see OperatorExclusionMatchesNamespace). exclusionMatches is only
// meaningful when the returned state is AuthzBoundaryPolicyPresent. It performs the same
// single Get as CheckAuthzBoundaryPolicy.
func CheckAuthzBoundaryPolicyExclusion(ctx context.Context, k8sClient kubernetes.Interface, operatorNamespace string) (state AuthzBoundaryPolicyState, exclusionMatches bool, err error) {
	state, policy, err := getAuthzBoundaryPolicy(ctx, k8sClient, AuthzBoundaryPolicyName)
	if state != AuthzBoundaryPolicyPresent {
		return state, false, err
	}
	return state, OperatorExclusionMatchesNamespace(policy, operatorNamespace), nil
}

// OperatorExclusionMatchesNamespace reports whether the policy's operator-ServiceAccount
// exclusion matchCondition names a ServiceAccount in operatorNamespace. A policy without
// that condition reports false. This is advisory: it compares the namespace only, because
// the operator is not given its ServiceAccount name.
func OperatorExclusionMatchesNamespace(policy *admissionv1.ValidatingAdmissionPolicy, operatorNamespace string) bool {
	if policy == nil {
		return false
	}
	want := "system:serviceaccount:" + operatorNamespace + ":"
	for _, mc := range policy.Spec.MatchConditions {
		if mc.Name == AuthzBoundaryExclusionConditionName {
			return strings.Contains(mc.Expression, want)
		}
	}
	return false
}

func getAuthzBoundaryPolicy(ctx context.Context, k8sClient kubernetes.Interface, name string) (state AuthzBoundaryPolicyState, policy *admissionv1.ValidatingAdmissionPolicy, err error) {
	if k8sClient == nil {
		return AuthzBoundaryPolicyUnknown, nil, nil
	}
	// Advisory check on the startup/reconcile path: a partially-initialised or stubbed
	// client must degrade to Unknown, never crash the operator.
	defer func() {
		if r := recover(); r != nil {
			state, policy, err = AuthzBoundaryPolicyUnknown, nil, fmt.Errorf("authorization-boundary policy check panicked: %v", r)
		}
	}()
	policy, err = k8sClient.AdmissionregistrationV1().ValidatingAdmissionPolicies().Get(ctx, name, metav1.GetOptions{})
	switch {
	case err == nil:
	case apierrors.IsNotFound(err):
		return AuthzBoundaryPolicyMissing, nil, nil
	default:
		return AuthzBoundaryPolicyUnknown, nil, err
	}

	// A policy without a binding that denies enforces nothing. Bindings are matched by the policy
	// they reference, not by name, so a renamed binding is still recognised.
	bindings, listErr := k8sClient.AdmissionregistrationV1().ValidatingAdmissionPolicyBindings().List(ctx, metav1.ListOptions{})
	if listErr != nil {
		return AuthzBoundaryPolicyUnknown, nil, fmt.Errorf("listing ValidatingAdmissionPolicyBindings: %w", listErr)
	}
	enforced, narrowed := PolicyEnforcedByBindings(bindings.Items, name)
	if !enforced {
		return AuthzBoundaryPolicyNotEnforced, policy, nil
	}
	if narrowed {
		logger.GetLogger(ctx).Infow("authorization-boundary policy binding narrows matchResources; "+
			"ContainerStorageModules outside the selection are not restricted", "policy", name)
	}
	return AuthzBoundaryPolicyPresent, policy, nil
}

// PolicyEnforcedByBindings reports whether at least one binding references policyName with Deny
// among its validationActions. narrowed is true when every such binding limits what it matches with
// selectors or excluded resource rules (an administrator's choice: reported, not an error).
func PolicyEnforcedByBindings(bindings []admissionv1.ValidatingAdmissionPolicyBinding, policyName string) (enforced, narrowed bool) {
	selects := func(ls *metav1.LabelSelector) bool {
		return ls != nil && (len(ls.MatchLabels) > 0 || len(ls.MatchExpressions) > 0)
	}
	allNarrow := true
	for _, b := range bindings {
		if b.Spec.PolicyName != policyName || !slices.Contains(b.Spec.ValidationActions, admissionv1.Deny) {
			continue
		}
		enforced = true
		m := b.Spec.MatchResources
		if m == nil || !(selects(m.NamespaceSelector) || selects(m.ObjectSelector) || len(m.ExcludeResourceRules) > 0) {
			allNarrow = false
		}
	}
	return enforced, enforced && allNarrow
}
