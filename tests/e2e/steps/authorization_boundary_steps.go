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

package steps

// E2E steps for: the authorization-boundary
// ValidatingAdmissionPolicy. These steps install the policy (with the operator
// namespace substituted), create a minimal-rights tenant that reproduces the PoC
// principal (namespaced secrets + a dedicated ContainerStorageModule ClusterRole only), and
// assert that such a principal is DENIED when creating a ContainerStorageModule
// while an authorized principal (the default cluster-admin kubeconfig) is allowed.
//
// The steps shell out to kubectl so that admission is evaluated against the
// request's userInfo (impersonation via --as), which the controller-runtime
// client cannot exercise.

import (
	"context"
	"fmt"
	"os"
	"strings"

	csmv1 "github.com/dell/csm-operator/api/v1"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/kubernetes/test/e2e/framework/kubectl"
	"sigs.k8s.io/controller-runtime/pkg/client"
)

const (
	// Path to the policy artifacts, relative to tests/e2e/.
	authzBoundaryPolicyK8s = "../../config/authorization-boundary-policy/base/policy-k8s.yaml"
	authzBoundaryPolicyOCP = "../../config/authorization-boundary-policy/ocp/policy-ocp.yaml"
	// operatorNamespacePlaceholder and operatorSAPlaceholder are the tokens in the source
	// policy YAML that carry the operator ServiceAccount identity of the exclusion
	// matchCondition. `make static-policy` substitutes them for the shipped deploy/ files
	// (see config/authorization-boundary-policy/README.md); the e2e run substitutes them here.
	operatorNamespacePlaceholder = "<OPERATOR_NAMESPACE>"
	operatorSAPlaceholder        = "<OPERATOR_SA_NAME>"
	// authzBoundaryOCPPolicyName and authzBoundaryOCPDenialMessage identify a denial by the
	// OpenShift overlay policy (see config/authorization-boundary-policy/ocp/policy-ocp.yaml).
	authzBoundaryBasePolicyName   = "csm-authorization-boundary.storage.dell.com"
	authzBoundaryOCPPolicyName    = "csm-authorization-boundary-ocp.storage.dell.com"
	authzBoundaryOCPDenialMessage = "requester may not use the privileged SCC"
	// defaultOperatorSAName is the operator ServiceAccount name in the standard install.
	defaultOperatorSAName = "dell-csm-operator-manager-service-account"
)

// operatorSANameFromEnv returns the operator ServiceAccount name under test:
// OPERATOR_SA_NAME if set, otherwise dell-csm-operator-manager-service-account.
func operatorSANameFromEnv() string {
	if sa := os.Getenv("OPERATOR_SA_NAME"); sa != "" {
		return sa
	}
	return defaultOperatorSAName
}

// resolveOperatorIdentity substitutes the operator namespace and ServiceAccount
// placeholders in a policy manifest.
func resolveOperatorIdentity(manifest, namespace, saName string) string {
	manifest = strings.ReplaceAll(manifest, operatorNamespacePlaceholder, namespace)
	return strings.ReplaceAll(manifest, operatorSAPlaceholder, saName)
}

// renderAuthzBoundaryPolicy reads a policy file and substitutes the operator
// namespace and ServiceAccount placeholders with the identity the operator under
// test runs as.
func renderAuthzBoundaryPolicy(path string) (string, error) {
	b, err := os.ReadFile(path) // #nosec G304 -- fixed in-repo policy artifact
	if err != nil {
		return "", fmt.Errorf("failed to read policy %s: %v", path, err)
	}
	return resolveOperatorIdentity(string(b), operatorNamespaceFromEnv(), operatorSANameFromEnv()), nil
}

// installAuthzBoundaryPolicy applies the base (vanilla Kubernetes) policy with the
// operator identity substituted into the operator-SA exclusion matchCondition.
func (step *Step) installAuthzBoundaryPolicy(_ Resource) error {
	rendered, err := renderAuthzBoundaryPolicy(authzBoundaryPolicyK8s)
	if err != nil {
		return err
	}
	if _, err := kubectl.RunKubectlInput("", rendered, "apply", "-f", "-"); err != nil {
		return fmt.Errorf("failed to apply authorization-boundary policy: %v", err)
	}
	return nil
}

// installAuthzBoundaryPolicyOCP applies the OpenShift overlay (base + privileged
// SCC `use` check) with the operator identity substituted.
func (step *Step) installAuthzBoundaryPolicyOCP(_ Resource) error {
	if err := step.installAuthzBoundaryPolicy(Resource{}); err != nil {
		return err
	}
	rendered, err := renderAuthzBoundaryPolicy(authzBoundaryPolicyOCP)
	if err != nil {
		return err
	}
	if _, err := kubectl.RunKubectlInput("", rendered, "apply", "-f", "-"); err != nil {
		return fmt.Errorf("failed to apply authorization-boundary OCP overlay: %v", err)
	}
	return nil
}

// uninstallAuthzBoundaryPolicy removes the policy and binding (both variants),
// ignoring not-found so the step is safe whether or not the overlay was applied.
func (step *Step) uninstallAuthzBoundaryPolicy(_ Resource) error {
	for _, path := range []string{authzBoundaryPolicyOCP, authzBoundaryPolicyK8s} {
		rendered, err := renderAuthzBoundaryPolicy(path)
		if err != nil {
			// A missing OCP overlay on a vanilla run is not an error.
			continue
		}
		if _, err := kubectl.RunKubectlInput("", rendered, "delete", "--ignore-not-found", "-f", "-"); err != nil {
			return fmt.Errorf("failed to delete authorization-boundary policy %s: %v", path, err)
		}
	}
	return nil
}

// minimalRightsTenantManifest returns the manifests of the PoC principal: a namespace, a
// ServiceAccount, a namespaced Role granting only secrets with its RoleBinding, and a
// dedicated ClusterRole granting only ContainerStorageModule access with its
// ClusterRoleBinding.
//
// The ClusterRole is created here (named <sa>-csm-editor) instead of binding to the operator's
// containerstoragemodule-editor-role. That role ships in config/rbac only: it is not part of
// deploy/operator.yaml or the OLM bundle, and a binding to a ClusterRole that does not exist
// leaves the tenant without any ContainerStorageModule access. RBAC then rejects every request
// before admission, so the policy under test is never evaluated.
func minimalRightsTenantManifest(saName, namespace string) string {
	return fmt.Sprintf(`---
apiVersion: v1
kind: Namespace
metadata:
  name: %[2]s
---
apiVersion: v1
kind: ServiceAccount
metadata:
  name: %[1]s
  namespace: %[2]s
---
apiVersion: rbac.authorization.k8s.io/v1
kind: Role
metadata:
  name: %[1]s-secrets
  namespace: %[2]s
rules:
  - apiGroups: [""]
    resources: ["secrets"]
    verbs: ["get", "list", "create", "update", "delete"]
---
apiVersion: rbac.authorization.k8s.io/v1
kind: RoleBinding
metadata:
  name: %[1]s-secrets
  namespace: %[2]s
roleRef:
  apiGroup: rbac.authorization.k8s.io
  kind: Role
  name: %[1]s-secrets
subjects:
  - kind: ServiceAccount
    name: %[1]s
    namespace: %[2]s
---
apiVersion: rbac.authorization.k8s.io/v1
kind: ClusterRole
metadata:
  name: %[1]s-csm-editor
rules:
  - apiGroups: ["storage.dell.com"]
    resources: ["containerstoragemodules"]
    verbs: ["get", "list", "watch", "create", "update", "patch", "delete"]
  - apiGroups: ["storage.dell.com"]
    resources: ["containerstoragemodules/status"]
    verbs: ["get"]
---
apiVersion: rbac.authorization.k8s.io/v1
kind: ClusterRoleBinding
metadata:
  name: %[1]s-csm-editor
roleRef:
  apiGroup: rbac.authorization.k8s.io
  kind: ClusterRole
  name: %[1]s-csm-editor
subjects:
  - kind: ServiceAccount
    name: %[1]s
    namespace: %[2]s
`, saName, namespace)
}

// createMinimalRightsTenant provisions the PoC principal (see minimalRightsTenantManifest). The
// resulting SA can create and update ContainerStorageModules but holds none of the amplified
// cluster rights (clusterrolebindings create / nodes patch / persistentvolumes create) that the
// policy requires. It then verifies both facts, so a broken setup fails here with a clear
// message instead of surfacing later as an RBAC rejection that looks like a policy result.
func (step *Step) createMinimalRightsTenant(_ Resource, saName, namespace string) error {
	if _, err := kubectl.RunKubectlInput("", minimalRightsTenantManifest(saName, namespace), "apply", "-f", "-"); err != nil {
		return fmt.Errorf("failed to create minimal-rights tenant %s/%s: %v", namespace, saName, err)
	}
	return verifyMinimalRightsTenant(saName, namespace)
}

// verifyMinimalRightsTenant asserts the tenant can manage ContainerStorageModules in its namespace
// and holds none of the cluster-level rights the authorization-boundary policy checks.
func verifyMinimalRightsTenant(saName, namespace string) error {
	user := fmt.Sprintf("system:serviceaccount:%s:%s", namespace, saName)

	for _, verb := range []string{"get", "create", "patch"} {
		allowed, out, err := canI(user, verb, "containerstoragemodules.storage.dell.com", namespace)
		if err != nil {
			return fmt.Errorf("could not check whether %s may %s containerstoragemodules: %v", user, verb, err)
		}
		if !allowed {
			return fmt.Errorf("tenant %s cannot %s containerstoragemodules in %s, so RBAC would reject its requests before "+
				"the authorization-boundary policy is evaluated; kubectl said: %s", user, verb, namespace, out)
		}
	}
	for _, right := range []struct{ verb, resource string }{
		{"create", "clusterrolebindings.rbac.authorization.k8s.io"},
		{"patch", "nodes"},
		{"create", "persistentvolumes"},
	} {
		allowed, out, err := canI(user, right.verb, right.resource, "")
		if err != nil {
			return fmt.Errorf("could not check whether %s may %s %s: %v", user, right.verb, right.resource, err)
		}
		if allowed {
			return fmt.Errorf("tenant %s unexpectedly holds the cluster right to %s %s, so the policy would admit it; kubectl said: %s",
				user, right.verb, right.resource, out)
		}
	}
	return nil
}

// canI asks the API server whether user may verb resource (namespace may be empty for
// cluster-scoped resources). The first return value is the answer; err is non-nil only when
// no yes/no answer could be obtained.
func canI(user, verb, resource, namespace string) (allowed bool, output string, err error) {
	args := []string{"auth", "can-i", verb, resource, "--as", user}
	if namespace != "" {
		args = append(args, "-n", namespace)
	}
	// kubectl exits non-zero for "no", so the exit status is ignored and the answer is parsed.
	stdout, stderr, _ := kubectl.NewKubectlCommand("", args...).ExecWithFullOutput()
	allowed, ok := parseCanI(stdout)
	if !ok {
		return false, stdout + stderr, fmt.Errorf("unexpected 'kubectl auth can-i' output: %q %q", stdout, stderr)
	}
	return allowed, stdout + stderr, nil
}

// parseCanI reads the yes/no answer of 'kubectl auth can-i': the last non-empty line of stdout
// (warnings, such as a resource not being namespace scoped, precede it).
func parseCanI(stdout string) (allowed, ok bool) {
	lines := strings.Split(strings.TrimSpace(stdout), "\n")
	switch strings.TrimSpace(lines[len(lines)-1]) {
	case "yes":
		return true, true
	case "no":
		return false, true
	}
	return false, false
}

// openShiftAPIGroup exists only on OpenShift. It is the same signal the operator uses to detect
// the platform (k8s.IsOpenShift), so the e2e skips on exactly the clusters the operator treats as
// vanilla Kubernetes.
const openShiftAPIGroup = "security.openshift.io"

// hasAPIGroup reports whether the server advertises the named API group.
func hasAPIGroup(groups *metav1.APIGroupList, name string) bool {
	if groups == nil {
		return false
	}
	for _, g := range groups.Groups {
		if g.Name == name {
			return true
		}
	}
	return false
}

// isOpenShiftCluster asks the API server whether it is OpenShift. The cluster is authoritative,
// not the IS_OPENSHIFT variable: the policy under test behaves according to the API groups that
// really exist.
func (step *Step) isOpenShiftCluster() (bool, error) {
	groups, err := step.clientSet.Discovery().ServerGroups()
	if err != nil {
		return false, fmt.Errorf("could not determine whether the cluster is OpenShift: %v", err)
	}
	return hasAPIGroup(groups, openShiftAPIGroup), nil
}

// validateOpenShiftTestEnvironment is the "Given" step of the OpenShift-only authorization-boundary
// scenarios. On a cluster without the security.openshift.io API group it returns a "SKIP:" error,
// which the runner records as a skipped scenario rather than a failure. It must be the first step
// of such a scenario, so that nothing has been created when it skips. On OpenShift it behaves
// like the standard environment check.
//
// The OpenShift policy checks `use` on a securitycontextconstraints resource that does not exist
// on Kubernetes, and kubectl cannot even express that right there, so the scenarios cannot
// meaningfully run on a vanilla cluster.
func (step *Step) validateOpenShiftTestEnvironment(res Resource) error {
	onOpenShift, err := step.isOpenShiftCluster()
	if err != nil {
		return err
	}
	if !onOpenShift {
		return fmt.Errorf("SKIP: the cluster does not serve the %s API group, so it is not OpenShift; "+
			"the OpenShift authorization-boundary policy is not applicable", openShiftAPIGroup)
	}
	return step.validateTestEnvironment(res)
}

// tenantRoleManifest returns a ClusterRole named <sa>-<suffix> holding the given rules, bound to the
// tenant ServiceAccount.
func tenantRoleManifest(saName, namespace, suffix, rules string) string {
	return fmt.Sprintf(`---
apiVersion: rbac.authorization.k8s.io/v1
kind: ClusterRole
metadata:
  name: %[1]s-%[3]s
rules:
%[4]s---
apiVersion: rbac.authorization.k8s.io/v1
kind: ClusterRoleBinding
metadata:
  name: %[1]s-%[3]s
roleRef:
  apiGroup: rbac.authorization.k8s.io
  kind: ClusterRole
  name: %[1]s-%[3]s
subjects:
  - kind: ServiceAccount
    name: %[1]s
    namespace: %[2]s
`, saName, namespace, suffix, rules)
}

// The three rights the authorization-boundary policy has always required of every requester.
const partialRightsRules = `  - apiGroups: ["rbac.authorization.k8s.io"]
    resources: ["clusterrolebindings"]
    verbs: ["create"]
  - apiGroups: [""]
    resources: ["nodes"]
    verbs: ["patch"]
  - apiGroups: [""]
    resources: ["persistentvolumes"]
    verbs: ["create"]
`

// What the PowerFlex driver ClusterRole grants beyond those three. The policy requires a requester to
// hold it too, because creating the CR confers it on the driver ServiceAccount.
const powerflexExtraRules = `  - apiGroups: ["apiextensions.k8s.io"]
    resources: ["customresourcedefinitions"]
    verbs: ["create", "delete"]
  - apiGroups: [""]
    resources: ["namespaces"]
    verbs: ["create"]
  - apiGroups: [""]
    resources: ["configmaps"]
    verbs: ["create", "delete", "patch"]
`

// requiredRightsRoleManifest grants every right the base policy requires for the PowerFlex CR the
// scenarios use, and nothing else: no securitycontextconstraints rule, so on OpenShift only the
// OpenShift policy can deny this principal.
func requiredRightsRoleManifest(saName, namespace string) string {
	return tenantRoleManifest(saName, namespace, "required-rights", partialRightsRules+powerflexExtraRules)
}

// partialRightsRoleManifest grants only the three original rights. The base policy denies it for a
// PowerFlex CR because it lacks what the PowerFlex ClusterRole grants beyond them.
func partialRightsRoleManifest(saName, namespace string) string {
	return tenantRoleManifest(saName, namespace, "partial-rights", partialRightsRules)
}

type tenantRight struct{ verb, resource string }

var (
	// the rights the base policy has always checked
	originalThreeRights = []tenantRight{
		{"create", "clusterrolebindings.rbac.authorization.k8s.io"}, {"patch", "nodes"}, {"create", "persistentvolumes"},
	}
	// the additional rights it checks for a PowerFlex CR
	powerflexExtraRights = []tenantRight{
		{"create", "customresourcedefinitions.apiextensions.k8s.io"}, {"delete", "customresourcedefinitions.apiextensions.k8s.io"},
		{"create", "namespaces"}, {"create", "configmaps"}, {"delete", "configmaps"}, {"patch", "configmaps"},
	}
)

// verifyTenantRights asserts, with `kubectl auth can-i`, that user holds exactly the given rights and
// none of the ones it must lack, so a broken setup fails here with a clear message instead of
// surfacing later as a policy result for the wrong reason.
func verifyTenantRights(user string, mustHold, mustLack []tenantRight) error {
	for _, r := range mustHold {
		allowed, out, err := canI(user, r.verb, r.resource, "")
		if err != nil {
			return fmt.Errorf("could not check whether %s may %s %s: %v", user, r.verb, r.resource, err)
		}
		if !allowed {
			return fmt.Errorf("tenant %s cannot %s %s but is meant to; kubectl said: %s", user, r.verb, r.resource, out)
		}
	}
	for _, r := range mustLack {
		allowed, out, err := canI(user, r.verb, r.resource, "")
		if err != nil {
			return fmt.Errorf("could not check whether %s may %s %s: %v", user, r.verb, r.resource, err)
		}
		if allowed {
			return fmt.Errorf("tenant %s unexpectedly may %s %s; kubectl said: %s", user, r.verb, r.resource, out)
		}
	}
	return nil
}

// privilegedSCCRoleManifest grants `use` on the privileged SCC (the right the OpenShift policy checks).
func privilegedSCCRoleManifest(saName, namespace string) string {
	return fmt.Sprintf(`---
apiVersion: rbac.authorization.k8s.io/v1
kind: ClusterRole
metadata:
  name: %[1]s-privileged-scc
rules:
  - apiGroups: ["security.openshift.io"]
    resources: ["securitycontextconstraints"]
    resourceNames: ["privileged"]
    verbs: ["use"]
---
apiVersion: rbac.authorization.k8s.io/v1
kind: ClusterRoleBinding
metadata:
  name: %[1]s-privileged-scc
roleRef:
  apiGroup: rbac.authorization.k8s.io
  kind: ClusterRole
  name: %[1]s-privileged-scc
subjects:
  - kind: ServiceAccount
    name: %[1]s
    namespace: %[2]s
`, saName, namespace)
}

// privilegedSCCResource is the resource argument for `kubectl auth can-i use ...`.
const privilegedSCCResource = "securitycontextconstraints.security.openshift.io/privileged"

// createRequiredRightsTenant provisions a tenant that holds every right the base policy requires for the
// scenarios' PowerFlex CR but not `use` on the privileged SCC. The base policy admits it, so on
// OpenShift only the OpenShift policy can deny it, which isolates that policy.
func (step *Step) createRequiredRightsTenant(_ Resource, saName, namespace string) error {
	manifest := minimalRightsTenantManifest(saName, namespace) + requiredRightsRoleManifest(saName, namespace)
	if _, err := kubectl.RunKubectlInput("", manifest, "apply", "-f", "-"); err != nil {
		return fmt.Errorf("failed to create required-rights tenant %s/%s: %v", namespace, saName, err)
	}
	user := fmt.Sprintf("system:serviceaccount:%s:%s", namespace, saName)
	if err := verifyTenantRights(user, append(append([]tenantRight{}, originalThreeRights...), powerflexExtraRights...), nil); err != nil {
		return err
	}
	allowed, out, err := canI(user, "use", privilegedSCCResource, "")
	if err != nil {
		return fmt.Errorf("could not check whether %s may use the privileged SCC: %v", user, err)
	}
	if allowed {
		return fmt.Errorf("required-rights tenant %s unexpectedly may use the privileged SCC, so the OpenShift policy would admit it; kubectl said: %s", user, out)
	}
	return nil
}

// createPartialRightsTenant provisions a tenant that holds only the three original rights.
func (step *Step) createPartialRightsTenant(_ Resource, saName, namespace string) error {
	manifest := minimalRightsTenantManifest(saName, namespace) + partialRightsRoleManifest(saName, namespace)
	if _, err := kubectl.RunKubectlInput("", manifest, "apply", "-f", "-"); err != nil {
		return fmt.Errorf("failed to create partial-rights tenant %s/%s: %v", namespace, saName, err)
	}
	user := fmt.Sprintf("system:serviceaccount:%s:%s", namespace, saName)
	return verifyTenantRights(user, originalThreeRights, powerflexExtraRights)
}

// grantPrivilegedSCCToTenant gives the tenant `use` on the privileged SCC and verifies it took
// effect (positive control: the same principal must then be admitted).
func (step *Step) grantPrivilegedSCCToTenant(_ Resource, saName, namespace string) error {
	if _, err := kubectl.RunKubectlInput("", privilegedSCCRoleManifest(saName, namespace), "apply", "-f", "-"); err != nil {
		return fmt.Errorf("failed to grant the privileged SCC to %s/%s: %v", namespace, saName, err)
	}
	user := fmt.Sprintf("system:serviceaccount:%s:%s", namespace, saName)
	allowed, out, err := canI(user, "use", privilegedSCCResource, "")
	if err != nil {
		return fmt.Errorf("could not check whether %s may use the privileged SCC: %v", user, err)
	}
	if !allowed {
		return fmt.Errorf("tenant %s still may not use the privileged SCC after the grant; kubectl said: %s", user, out)
	}
	return nil
}

// deleteRightsTenant removes everything the required-rights and partial-rights tenants and the SCC grant
// created. Best-effort and idempotent: it must remove the privileged bindings even when the scenario
// failed part-way.
func (step *Step) deleteRightsTenant(res Resource, saName, namespace string) error {
	for _, suffix := range []string{"-privileged-scc", "-required-rights", "-partial-rights"} {
		_, _ = kubectl.RunKubectl("", "delete", "clusterrolebinding", saName+suffix, "--ignore-not-found")
		_, _ = kubectl.RunKubectl("", "delete", "clusterrole", saName+suffix, "--ignore-not-found")
	}
	return step.deleteMinimalRightsTenant(res, saName, namespace)
}

// deleteMinimalRightsTenant removes the tenant RBAC and namespace created above.
func (step *Step) deleteMinimalRightsTenant(_ Resource, saName, namespace string) error {
	_, _ = kubectl.RunKubectl("", "delete", "clusterrolebinding", saName+"-csm-editor", "--ignore-not-found")
	_, _ = kubectl.RunKubectl("", "delete", "clusterrole", saName+"-csm-editor", "--ignore-not-found")
	_, _ = kubectl.RunKubectl("", "delete", "namespace", namespace, "--ignore-not-found")
	return nil
}

// authzBoundaryDenialMarker is present in every denial produced by the authorization-boundary
// policies ("ValidatingAdmissionPolicy 'csm-authorization-boundary…' with binding … denied
// request") and never in an RBAC rejection, whose text can still mention the ContainerStorageModule
// kind. Asserting on it keeps a denial for the wrong reason from passing as a policy result.
const authzBoundaryDenialMarker = "csm-authorization-boundary"

// isAuthzBoundaryDenial reports whether kubectl output is a denial by the authorization-boundary policy.
func isAuthzBoundaryDenial(output string) bool {
	return strings.Contains(output, authzBoundaryDenialMarker)
}

// isDeniedByPolicy reports whether kubectl output is a denial made by the named policy with the
// given message. The policy name is matched in its quoted form, as the API server prints it
// ("ValidatingAdmissionPolicy '<name>' with binding ... denied request: <message>"). Unlike
// isAuthzBoundaryDenial it identifies WHICH policy denied, so it can tell the base policy from the
// OpenShift one. The API server reports only one denial per request, so use it only for a
// principal that exactly one policy denies.
func isDeniedByPolicy(output, policyName, message string) bool {
	return strings.Contains(output, "ValidatingAdmissionPolicy '"+policyName+"'") && strings.Contains(output, message)
}

// crContentForIndex returns the (env-expanded) YAML for CR [crNum] in the scenario,
// preferring the rendered temp copy if one exists (same resolution as applyCustomResource).
func crContentForIndex(res Resource, crNumStr string) (csmv1.ContainerStorageModule, string, error) {
	crNum, err := parseIndex(crNumStr)
	if err != nil {
		return csmv1.ContainerStorageModule{}, "", err
	}
	if crNum < 1 || crNum > len(res.CustomResource) {
		return csmv1.ContainerStorageModule{}, "", fmt.Errorf("CR index %d out of range (total CRs: %d)", crNum, len(res.CustomResource))
	}
	cr := res.CustomResource[crNum-1].(csmv1.ContainerStorageModule)
	crFilePath := res.Scenario.Paths[crNum-1]

	buff, err := os.ReadFile(getRenderedFilePath(crFilePath)) // #nosec G304
	if os.IsNotExist(err) {
		buff, err = os.ReadFile(crFilePath) // #nosec G304
	}
	if err != nil {
		return cr, "", fmt.Errorf("failed to read CR testdata: %v", err)
	}
	return cr, os.ExpandEnv(string(buff)), nil
}

// applyCustomResourceAsUserDenied attempts to create CR [crNum] while impersonating
// the given principal and asserts the request is DENIED by the admission policy.
// The impersonated principal may be a username or, for a ServiceAccount, the form
// system:serviceaccount:<ns>:<name>.
func (step *Step) applyCustomResourceAsUserDenied(res Resource, crNumStr, user string) error {
	cr, crContent, err := crContentForIndex(res, crNumStr)
	if err != nil {
		return err
	}
	stdout, stderr, err := kubectl.NewKubectlCommand("", "apply", "--as", user, "-f", "-").
		WithStdinData(crContent).ExecWithFullOutput()
	if err == nil {
		return fmt.Errorf("expected CR %s/%s create as %q to be DENIED, but it succeeded", cr.Namespace, cr.Name, user)
	}
	combined := stdout + stderr
	// Only the policy's own denial counts: an RBAC rejection also mentions the
	// ContainerStorageModule kind but is not what is under test.
	if !isAuthzBoundaryDenial(combined) {
		return fmt.Errorf("CR %s/%s create as %q failed, but not with an authorization-boundary denial; output: %s",
			cr.Namespace, cr.Name, user, combined)
	}
	return nil
}

// applyCustomResourceAsUserDeniedByOCPPolicy attempts to create CR [crNum] as user and asserts the
// OpenShift policy, and not merely any authorization-boundary policy, denied it for lack of the
// privileged SCC.
func (step *Step) applyCustomResourceAsUserDeniedByOCPPolicy(res Resource, crNumStr, user string) error {
	cr, crContent, err := crContentForIndex(res, crNumStr)
	if err != nil {
		return err
	}
	stdout, stderr, err := kubectl.NewKubectlCommand("", "apply", "--as", user, "-f", "-").
		WithStdinData(crContent).ExecWithFullOutput()
	if err == nil {
		return fmt.Errorf("expected CR %s/%s create as %q to be DENIED by the OpenShift policy, but it succeeded", cr.Namespace, cr.Name, user)
	}
	if combined := stdout + stderr; !isDeniedByPolicy(combined, authzBoundaryOCPPolicyName, authzBoundaryOCPDenialMessage) {
		return fmt.Errorf("CR %s/%s create as %q failed, but not with a denial by %s (%q); output: %s",
			cr.Namespace, cr.Name, user, authzBoundaryOCPPolicyName, authzBoundaryOCPDenialMessage, combined)
	}
	return nil
}

// applyCustomResourceAsUserDeniedWithMessage attempts to create CR [crNum] as user and asserts the BASE
// authorization-boundary policy denied it with a message containing text. Use it for a principal
// that exactly one policy denies: the API server reports a single denial per request.
func (step *Step) applyCustomResourceAsUserDeniedWithMessage(res Resource, crNumStr, user, text string) error {
	cr, crContent, err := crContentForIndex(res, crNumStr)
	if err != nil {
		return err
	}
	stdout, stderr, err := kubectl.NewKubectlCommand("", "apply", "--as", user, "-f", "-").
		WithStdinData(crContent).ExecWithFullOutput()
	if err == nil {
		return fmt.Errorf("expected CR %s/%s create as %q to be DENIED, but it succeeded", cr.Namespace, cr.Name, user)
	}
	if combined := stdout + stderr; !isDeniedByPolicy(combined, authzBoundaryBasePolicyName, text) {
		return fmt.Errorf("CR %s/%s create as %q failed, but not with a denial by %s mentioning %q; output: %s",
			cr.Namespace, cr.Name, user, authzBoundaryBasePolicyName, text, combined)
	}
	return nil
}

// authzBoundarySpecPatch changes spec.driver.common.imagePullPolicy, a spec change the policy must evaluate.
const authzBoundarySpecPatch = `{"spec":{"driver":{"common":{"imagePullPolicy":"Always"}}}}`

// patchCustomResourceSpecAsUserDenied changes spec of the already-created CR [crNum] as user and asserts
// the authorization-boundary policy DENIES it: a tenant must not be able to change spec of an existing
// CR, which would otherwise be a way around the check made at creation.
func (step *Step) patchCustomResourceSpecAsUserDenied(res Resource, crNumStr, user string) error {
	cr, _, err := crContentForIndex(res, crNumStr)
	if err != nil {
		return err
	}
	stdout, stderr, err := kubectl.NewKubectlCommand("", "patch", "--as", user, "-n", cr.Namespace,
		"containerstoragemodules.storage.dell.com/"+cr.Name, "--type=merge", "-p", authzBoundarySpecPatch).ExecWithFullOutput()
	if err == nil {
		return fmt.Errorf("expected changing spec of CR %s/%s as %q to be DENIED, but it succeeded", cr.Namespace, cr.Name, user)
	}
	combined := stdout + stderr
	if !isAuthzBoundaryDenial(combined) {
		return fmt.Errorf("changing spec of CR %s/%s as %q failed, but not with an authorization-boundary denial; output: %s",
			cr.Namespace, cr.Name, user, combined)
	}
	return nil
}

// annotateCustomResourceAsUserDeniedByOCPPolicy is the annotation-path equivalent of
// applyCustomResourceAsUserDeniedByOCPPolicy.
func (step *Step) annotateCustomResourceAsUserDeniedByOCPPolicy(res Resource, crNumStr, annotation, user string) error {
	cr, _, err := crContentForIndex(res, crNumStr)
	if err != nil {
		return err
	}
	stdout, stderr, err := kubectl.NewKubectlCommand("", "annotate", "--as", user, "-n", cr.Namespace,
		"containerstoragemodules.storage.dell.com/"+cr.Name, "--overwrite", annotation).ExecWithFullOutput()
	if err == nil {
		return fmt.Errorf("expected annotating CR %s/%s with %q as %q to be DENIED by the OpenShift policy, but it succeeded", cr.Namespace, cr.Name, annotation, user)
	}
	if combined := stdout + stderr; !isDeniedByPolicy(combined, authzBoundaryOCPPolicyName, authzBoundaryOCPDenialMessage) {
		return fmt.Errorf("annotating CR %s/%s with %q as %q failed, but not with a denial by %s (%q); output: %s",
			cr.Namespace, cr.Name, annotation, user, authzBoundaryOCPPolicyName, authzBoundaryOCPDenialMessage, combined)
	}
	return nil
}

// applyCustomResourceAsUserSucceeds creates CR [crNum] while impersonating the
// given principal and asserts it is ADMITTED (authorized principal path / no
// false-deny regression).
func (step *Step) applyCustomResourceAsUserSucceeds(res Resource, crNumStr, user string) error {
	cr, crContent, err := crContentForIndex(res, crNumStr)
	if err != nil {
		return err
	}
	if _, stderr, err := kubectl.NewKubectlCommand("", "apply", "--as", user, "-f", "-").
		WithStdinData(crContent).ExecWithFullOutput(); err != nil {
		return fmt.Errorf("expected CR %s/%s create as %q to be ADMITTED, but it failed: %s",
			cr.Namespace, cr.Name, user, stderr)
	}
	return nil
}

// annotateCustomResourceAsUserDenied annotates the already-created CR [crNum] while
// impersonating the given principal and asserts the authorization-boundary policy
// DENIES it. A metadata-only change to an operator-managed storage.dell.com/* annotation
// must be treated like a spec change: the operator turns some of them (PreUpgradeSnapshot
// with UpgradeRollbackEligible) into a spec write that its own excluded ServiceAccount makes.
func (step *Step) annotateCustomResourceAsUserDenied(res Resource, crNumStr, annotation, user string) error {
	cr, _, err := crContentForIndex(res, crNumStr)
	if err != nil {
		return err
	}
	stdout, stderr, err := kubectl.NewKubectlCommand("", "annotate", "--as", user, "-n", cr.Namespace,
		"containerstoragemodules.storage.dell.com/"+cr.Name, "--overwrite", annotation).ExecWithFullOutput()
	if err == nil {
		return fmt.Errorf("expected annotating CR %s/%s with %q as %q to be DENIED, but it succeeded", cr.Namespace, cr.Name, annotation, user)
	}
	combined := stdout + stderr
	if !isAuthzBoundaryDenial(combined) {
		return fmt.Errorf("annotating CR %s/%s with %q as %q failed, but not with an authorization-boundary denial; output: %s",
			cr.Namespace, cr.Name, annotation, user, combined)
	}
	return nil
}

// annotateCustomResourceAsUserSucceeds annotates CR [crNum] as the given principal and
// asserts it is ADMITTED: an annotation outside storage.dell.com/ must not be affected.
func (step *Step) annotateCustomResourceAsUserSucceeds(res Resource, crNumStr, annotation, user string) error {
	cr, _, err := crContentForIndex(res, crNumStr)
	if err != nil {
		return err
	}
	if _, stderr, err := kubectl.NewKubectlCommand("", "annotate", "--as", user, "-n", cr.Namespace,
		"containerstoragemodules.storage.dell.com/"+cr.Name, "--overwrite", annotation).ExecWithFullOutput(); err != nil {
		return fmt.Errorf("expected annotating CR %s/%s with %q as %q to be ADMITTED, but it failed: %s",
			cr.Namespace, cr.Name, annotation, user, stderr)
	}
	return nil
}

// validateNoCSMResources asserts no ContainerStorageModule objects exist in the
// namespace — used after a denied create to prove nothing was provisioned (AC3).
func (step *Step) validateNoCSMResources(_ Resource, namespace string) error {
	list := &csmv1.ContainerStorageModuleList{}
	if err := step.ctrlClient.List(context.TODO(), list, client.InNamespace(namespace)); err != nil {
		return fmt.Errorf("failed to list ContainerStorageModules in %s: %v", namespace, err)
	}
	if len(list.Items) != 0 {
		return fmt.Errorf("expected no ContainerStorageModules in %s, found %d", namespace, len(list.Items))
	}
	return nil
}
