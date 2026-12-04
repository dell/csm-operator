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
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"testing"

	csmv1 "github.com/dell/csm-operator/api/v1"
	"github.com/stretchr/testify/assert"
	admissionv1 "k8s.io/api/admissionregistration/v1"
	rbacv1 "k8s.io/api/rbac/v1"
	"sigs.k8s.io/yaml"
)

// The policy must require the requester to hold what a ContainerStorageModule confers. What it
// confers is defined by the driver ClusterRoles the operator creates, and by the ClusterRoles of the
// modules a CR enables (authorization proxy server, the shared cert-manager, replication, ...). These
// tests fail when such a ClusterRole gains a right the policy neither checks nor has been explicitly
// reviewed and excluded.

type groupResource struct{ group, resource string }

func (g groupResource) String() string {
	if g.group == "" {
		return "core/" + g.resource
	}
	return g.group + "/" + g.resource
}

// reviewedWithoutCheck lists the write rights the driver ClusterRoles grant that the policy
// deliberately does not check, each with the reason. Adding to this list is a security decision:
// the reason must say why the right is covered by one the policy does check, or why it is low risk.
var reviewedWithoutCheck = map[groupResource]string{
	{"", "events"}:                                                  "informational objects; no authority over workloads or data",
	{"coordination.k8s.io", "leases"}:                               "leader election bookkeeping only",
	{"", "persistentvolumeclaims"}:                                  "storage-plane object; persistentvolumes create (checked) is the representative storage right",
	{"snapshot.storage.k8s.io", "volumesnapshotcontents"}:           "storage-plane object; persistentvolumes create (checked) is the representative storage right",
	{"snapshot.storage.k8s.io", "volumesnapshots"}:                  "storage-plane object; persistentvolumes create (checked) is the representative storage right",
	{"groupsnapshot.storage.k8s.io", "volumegroupsnapshotcontents"}: "storage-plane object; persistentvolumes create (checked) is the representative storage right",
	{"storage.k8s.io", "csinodes"}:                                  "CSI bookkeeping object, written together with nodes patch (checked)",
	{"storage.k8s.io", "csistoragecapacities"}:                      "CSI capacity bookkeeping",
	{"storage.k8s.io", "volumeattachments"}:                         "storage-plane object; persistentvolumes create (checked) is the representative storage right",
	{"dr.storage.dell.com", "volumejournals"}:                       "Dell DR bookkeeping object for the driver itself",
	{"objectstorage.k8s.io", "bucketaccessclasses"}:                 "COSI object-storage objects; secrets create/delete/update (checked for cosi) is the representative right",
	{"objectstorage.k8s.io", "bucketaccesses"}:                      "COSI object-storage objects; secrets create/delete/update (checked for cosi) is the representative right",
	{"objectstorage.k8s.io", "bucketclaims"}:                        "COSI object-storage objects; secrets create/delete/update (checked for cosi) is the representative right",
	{"objectstorage.k8s.io", "buckets"}:                             "COSI object-storage objects; secrets create/delete/update (checked for cosi) is the representative right",
}

// approve and sign are the CSR signing verbs; like the others they let a ServiceAccount act with authority.
var writeVerbs = map[string]bool{"create": true, "update": true, "patch": true, "delete": true, "deletecollection": true, "bind": true, "escalate": true, "impersonate": true, "approve": true, "sign": true, "*": true}

func init() {
	reviewAll := func(reason string, rs ...groupResource) {
		for _, r := range rs {
			reviewedWithoutCheck[r] = reason
		}
	}
	reviewAll("cert-manager's own API objects; issuing certificates confers no Kubernetes API authority (the secrets and CSR rights that matter are checked)",
		groupResource{"cert-manager.io", "certificates"}, groupResource{"cert-manager.io", "certificaterequests"},
		groupResource{"cert-manager.io", "issuers"}, groupResource{"cert-manager.io", "clusterissuers"},
		groupResource{"acme.cert-manager.io", "orders"}, groupResource{"acme.cert-manager.io", "challenges"})
	reviewAll("scoped by resourceNames to issuers.cert-manager.io/* and clusterissuers.cert-manager.io/*, so it cannot sign or approve for any other signer; certificatesigningrequests update (checked) is the representative CSR right",
		groupResource{"cert-manager.io", "signers"}, groupResource{"certificates.k8s.io", "signers"})
	reviewAll("create-only review API: it changes no state and exposes no data",
		groupResource{"authentication.k8s.io", "tokenreviews"}, groupResource{"authorization.k8s.io", "subjectaccessreviews"})
	reviewAll("the authorization module's own API objects; no authority over cluster resources",
		groupResource{"csm-authorization.storage.dell.com", "csmroles"}, groupResource{"csm-authorization.storage.dell.com", "csmtenants"},
		groupResource{"csm-authorization.storage.dell.com", "storages"})
	reviewAll("traffic-routing object for the module's own gateway or ingress; grants no API or data access (secrets get/list/create/update, checked, is the representative right for the TLS material)",
		groupResource{"gateway.networking.k8s.io", "backendtlspolicies"}, groupResource{"gateway.networking.k8s.io", "gatewayclasses"},
		groupResource{"gateway.networking.k8s.io", "gateways"}, groupResource{"gateway.networking.k8s.io", "grpcroutes"},
		groupResource{"gateway.networking.k8s.io", "httproutes"}, groupResource{"gateway.networking.k8s.io", "listenersets"},
		groupResource{"gateway.nginx.org", "authenticationfilters"}, groupResource{"gateway.nginx.org", "clientsettingspolicies"},
		groupResource{"gateway.nginx.org", "nginxgateways"}, groupResource{"gateway.nginx.org", "observabilitypolicies"},
		groupResource{"gateway.nginx.org", "proxysettingspolicies"}, groupResource{"gateway.nginx.org", "ratelimitpolicies"},
		groupResource{"gateway.nginx.org", "upstreamsettingspolicies"}, groupResource{"networking.k8s.io", "ingresses"},
		groupResource{"route.openshift.io", "routes"})
	reviewAll("namespaced workload plumbing for the module's gateway; deployments create and pods create (both checked) are the representative workload rights",
		groupResource{"", "services"}, groupResource{"", "serviceaccounts"}, groupResource{"apps", "daemonsets"},
		groupResource{"autoscaling", "horizontalpodautoscalers"})
	reviewAll("replication module storage-plane object; persistentvolumes create (checked) is the representative storage right",
		groupResource{"cdi.kubevirt.io", "datavolumes"}, groupResource{"replication.storage.dell.com", "dellcsireplicationgroups"})
}

// driverDirToCRType maps a driverconfig directory to the csiDriverType a CR uses for it.
var driverDirToCRType = map[string]string{
	"powerflex": "powerflex", "powermax": "powermax", "powerscale": "isilon",
	"powerstore": "powerstore", "unity": "unity", "cosi": "cosi",
}

func latestVersionDir(t *testing.T, dir string) string {
	t.Helper()
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	type ver struct {
		parts []int
		name  string
	}
	var vs []ver
	for _, e := range entries {
		if !e.IsDir() || !strings.HasPrefix(e.Name(), "v") {
			continue
		}
		var parts []int
		for _, p := range strings.Split(strings.TrimPrefix(e.Name(), "v"), ".") {
			n, err := strconv.Atoi(p)
			if err != nil {
				parts = nil
				break
			}
			parts = append(parts, n)
		}
		if parts != nil {
			vs = append(vs, ver{parts, e.Name()})
		}
	}
	if len(vs) == 0 {
		t.Fatalf("no versioned directory under %s", dir)
	}
	sort.Slice(vs, func(i, j int) bool {
		for k := 0; k < len(vs[i].parts) && k < len(vs[j].parts); k++ {
			if vs[i].parts[k] != vs[j].parts[k] {
				return vs[i].parts[k] < vs[j].parts[k]
			}
		}
		return len(vs[i].parts) < len(vs[j].parts)
	})
	return filepath.Join(dir, vs[len(vs)-1].name)
}

// clusterRoleWriteRights returns the group/resources the ClusterRoles in the given templates write.
func clusterRoleWriteRights(t *testing.T, files []string) map[groupResource]bool {
	t.Helper()
	out := map[groupResource]bool{}
	for _, f := range files {
		raw, err := os.ReadFile(f) // #nosec G304 -- fixed in-repo artifact
		if err != nil {
			t.Fatal(err)
		}
		for _, doc := range strings.Split(string(raw), "\n---") {
			var cr rbacv1.ClusterRole
			if yaml.Unmarshal([]byte(doc), &cr) != nil || cr.Kind != "ClusterRole" {
				continue
			}
			for _, rule := range cr.Rules {
				writes := false
				for _, v := range rule.Verbs {
					writes = writes || writeVerbs[v]
				}
				if !writes {
					continue
				}
				for _, g := range rule.APIGroups {
					for _, r := range rule.Resources {
						out[groupResource{g, strings.SplitN(r, "/", 2)[0]}] = true
					}
				}
			}
		}
	}
	return out
}

func templatesIn(t *testing.T, dir string) []string {
	t.Helper()
	files, err := filepath.Glob(filepath.Join(dir, "*.yaml"))
	if err != nil || len(files) == 0 {
		t.Fatalf("no templates in %s", dir)
	}
	return files
}

// driverWriteRights returns, per csiDriverType, the group/resources the driver ClusterRoles write.
func driverWriteRights(t *testing.T) map[string]map[groupResource]bool {
	t.Helper()
	out := map[string]map[groupResource]bool{}
	for dirName, crType := range driverDirToCRType {
		dir := latestVersionDir(t, filepath.Join("..", "..", "operatorconfig", "driverconfig", dirName))
		out[crType] = clusterRoleWriteRights(t, templatesIn(t, dir))
	}
	return out
}

// Module sources the operator provisions RBAC from, keyed by the policy variable that guards them.
const (
	srcAuthServer = "authSrv" // the authorization proxy server module (module name csmv1.AuthorizationServer)
	srcCertMgr    = "certMgr" // the shared cert-manager, from the proxy server module or observability's cert-manager component
)

// moduleWriteRights returns, per module source, the group/resources its ClusterRoles write. The
// authorization sources are the ones the policy conditions on; the others are scanned so that a new
// right in them cannot go unreviewed.
func moduleWriteRights(t *testing.T) map[string]map[groupResource]bool {
	t.Helper()
	mc := filepath.Join("..", "..", "operatorconfig", "moduleconfig")
	out := map[string]map[groupResource]bool{
		srcAuthServer: clusterRoleWriteRights(t, templatesIn(t, latestVersionDir(t, filepath.Join(mc, "authorization")))),
		srcCertMgr:    clusterRoleWriteRights(t, []string{filepath.Join(mc, "common", "cert-manager", "cert-manager.yaml")}),
	}
	for _, m := range []string{"observability", "replication", "resiliency", "csireverseproxy", "csi-addons-replication"} {
		out[m] = clusterRoleWriteRights(t, templatesIn(t, latestVersionDir(t, filepath.Join(mc, m))))
	}
	return out
}

var (
	authzCallRe  = regexp.MustCompile(`authorizer\.group\('([^']*)'\)\.resource\('([^']*)'\)`)
	drvInListRe  = regexp.MustCompile(`!\(variables\.drv in \[([^\]]*)\]\)`)
	drvNotEqRe   = regexp.MustCompile(`variables\.drv != '([a-z]+)'`)
	quotedNameRe = regexp.MustCompile(`'([a-z]+)'`)
	modVarRe     = regexp.MustCompile(`^!variables\.(authSrv|certMgr) \|\|`)
)

// policyChecks returns, for each validation of the shipped base policy, the group/resources it
// checks and the drivers it applies to (nil means every driver).
type policyCheck struct {
	resources map[groupResource]bool
	drivers   map[string]bool // nil = all drivers
	modules   map[string]bool // set when the check applies only while a module source is provisioned (srcAuthServer, srcCertMgr)
}

// unconditional reports whether the check applies to every ContainerStorageModule.
func (c policyCheck) unconditional() bool { return c.drivers == nil && c.modules == nil }

func shippedPolicyChecks(t *testing.T) []policyCheck {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join("..", "..", "config", "authorization-boundary-policy", "base", "policy-k8s.yaml"))
	if err != nil {
		t.Fatal(err)
	}
	var out []policyCheck
	for _, doc := range strings.Split(string(raw), "\n---") {
		var p admissionv1.ValidatingAdmissionPolicy
		if yaml.Unmarshal([]byte(doc), &p) != nil || p.Kind != "ValidatingAdmissionPolicy" {
			continue
		}
		for _, v := range p.Spec.Validations {
			c := policyCheck{resources: map[groupResource]bool{}}
			for _, m := range authzCallRe.FindAllStringSubmatch(v.Expression, -1) {
				c.resources[groupResource{m[1], m[2]}] = true
			}
			if m := drvInListRe.FindStringSubmatch(v.Expression); m != nil {
				c.drivers = map[string]bool{}
				for _, n := range quotedNameRe.FindAllStringSubmatch(m[1], -1) {
					c.drivers[n[1]] = true
				}
			} else if m := drvNotEqRe.FindStringSubmatch(v.Expression); m != nil {
				c.drivers = map[string]bool{m[1]: true}
			} else if m := modVarRe.FindStringSubmatch(v.Expression); m != nil {
				c.modules = map[string]bool{m[1]: true}
			}
			out = append(out, c)
		}
	}
	if len(out) == 0 {
		t.Fatal("no validations found in the shipped base policy")
	}
	return out
}

func allCheckedResources(checks []policyCheck) map[groupResource]bool {
	all := map[groupResource]bool{}
	for _, c := range checks {
		for r := range c.resources {
			all[r] = true
		}
	}
	return all
}

// Every write right a driver ClusterRole grants is either checked by the policy or has been reviewed.
func TestPolicyCoversEveryDriverClusterRoleRight(t *testing.T) {
	checked := allCheckedResources(shippedPolicyChecks(t))
	granted := map[groupResource]bool{}
	for _, rights := range driverWriteRights(t) {
		for r := range rights {
			granted[r] = true
		}
	}
	for _, rights := range moduleWriteRights(t) {
		for r := range rights {
			granted[r] = true
		}
	}
	for r := range granted {
		if !checked[r] {
			_, reviewed := reviewedWithoutCheck[r]
			assert.True(t, reviewed, "a driver or module ClusterRole grants write access to %s, which the authorization-boundary policy neither checks "+
				"nor lists in reviewedWithoutCheck. A requester could confer it without holding it. Add a check to "+
				"config/authorization-boundary-policy/base/policy-k8s.yaml (and the deploy/ files), or record why not.", r)
		}
	}
	// the exclusion list must stay honest: no entry for a right nothing grants any more, or that is now checked
	for r, why := range reviewedWithoutCheck {
		assert.True(t, granted[r], "reviewedWithoutCheck lists %s but no driver or module ClusterRole grants it any more; remove it (%s)", r, why)
		assert.False(t, checked[r], "reviewedWithoutCheck lists %s but the policy now checks it; remove the exclusion", r)
	}
}

// For each driver, every right it grants on a resource the policy checks is checked for THAT driver.
func TestPolicyChecksApplyToTheDriversThatNeedThem(t *testing.T) {
	checks := shippedPolicyChecks(t)
	checkedAnywhere := allCheckedResources(checks)
	for crType, rights := range driverWriteRights(t) {
		for r := range rights {
			if !checkedAnywhere[r] {
				continue
			}
			covered := false
			for _, c := range checks {
				if c.resources[r] && c.modules == nil && (c.drivers == nil || c.drivers[crType]) {
					covered = true
				}
			}
			assert.True(t, covered, "driver %q grants write access to %s, but no check in the policy applies to a %q CR", crType, r, crType)
		}
	}
}

// The three original checks must stay unconditional: the per-driver checks are additions, never
// replacements, so a CR of any driver still needs them.
func TestOriginalPolicyChecksStayUnconditional(t *testing.T) {
	for _, want := range []groupResource{
		{"rbac.authorization.k8s.io", "clusterrolebindings"}, {"", "nodes"}, {"", "persistentvolumes"},
	} {
		found := false
		for _, c := range shippedPolicyChecks(t) {
			if c.resources[want] && c.unconditional() {
				found = true
			}
		}
		assert.True(t, found, "the %s check must apply to every ContainerStorageModule", want)
	}
}

// Every right the authorization proxy server and cert-manager ClusterRoles grant on a resource the policy
// checks must be checked for a CR that provisions them. A CR with no spec.driver has no driver check
// applied, so these checks are the only thing standing between the requester and those rights. The
// cert-manager ClusterRoles are also provisioned by an observability cert-manager component on a CR that
// has a driver, so for those only a check guarded by certMgr (or an unconditional one) counts.
func TestPolicyChecksApplyToTheModulesThatNeedThem(t *testing.T) {
	checks := shippedPolicyChecks(t)
	checkedAnywhere := allCheckedResources(checks)
	rights := moduleWriteRights(t)
	// certMgr is true whenever authSrv is, so a certMgr check also covers the proxy server module.
	covers := map[string][]string{srcAuthServer: {srcAuthServer, srcCertMgr}, srcCertMgr: {srcCertMgr}}
	for src, accepted := range covers {
		for r := range rights[src] {
			if !checkedAnywhere[r] {
				continue
			}
			covered := false
			for _, c := range checks {
				if !c.resources[r] {
					continue
				}
				if c.unconditional() {
					covered = true
				}
				for _, a := range accepted {
					covered = covered || c.modules[a]
				}
			}
			assert.True(t, covered, "the %s ClusterRoles grant write access to %s, but no check in the policy applies to a CR that provisions them", src, r)
		}
	}
}

// The module checks key on module names and the cert-manager component name. A rename would make every
// module check dead code (the guard is false for every CR), silently reopening the gap, so tie the policy
// to the names the operator actually uses.
func TestPolicyModuleGuardsUseTheOperatorsModuleNames(t *testing.T) {
	raw, err := os.ReadFile(filepath.Join("..", "..", "config", "authorization-boundary-policy", "base", "policy-k8s.yaml"))
	if err != nil {
		t.Fatal(err)
	}
	exprs := map[string]string{}
	for _, doc := range strings.Split(string(raw), "\n---") {
		var p admissionv1.ValidatingAdmissionPolicy
		if yaml.Unmarshal([]byte(doc), &p) != nil || p.Kind != "ValidatingAdmissionPolicy" {
			continue
		}
		for _, v := range p.Spec.Variables {
			exprs[v.Name] = v.Expression
		}
	}
	assert.Contains(t, exprs[srcAuthServer], "'"+string(csmv1.AuthorizationServer)+"'")
	assert.Contains(t, exprs[srcCertMgr], "variables."+srcAuthServer, "certMgr must include every CR that authSrv matches")
	assert.Contains(t, exprs[srcCertMgr], "'"+string(csmv1.Observability)+"'")
	assert.Contains(t, exprs[srcCertMgr], "'cert-manager'", "the cert-manager component name the operator uses (modules.AuthCertManagerComponent / ObservabilityCertManagerComponent)")
	// fail closed: an absent enabled counts as enabled
	assert.Contains(t, exprs[srcAuthServer], "!has(m.enabled) || m.enabled")
	assert.Contains(t, exprs[srcCertMgr], "!has(c.enabled) || c.enabled")
}

// The rendered deploy/ files are what customers apply. They must carry exactly the policies the
// sources define (with the default operator identity), or a source change never ships.
func TestDeployPolicyFilesMatchTheSources(t *testing.T) {
	render := func(rel string) []map[string]interface{} {
		raw, err := os.ReadFile(filepath.Join("..", "..", rel)) // #nosec G304 -- fixed in-repo artifact
		if err != nil {
			t.Fatal(err)
		}
		text := resolveDefaultIdentity(string(raw))
		var docs []map[string]interface{}
		for _, doc := range strings.Split(text, "\n---") {
			var m map[string]interface{}
			if yaml.Unmarshal([]byte(doc), &m) == nil && m["kind"] != nil {
				docs = append(docs, m)
			}
		}
		return docs
	}
	key := func(m map[string]interface{}) string {
		return m["kind"].(string) + "/" + m["metadata"].(map[string]interface{})["name"].(string)
	}
	index := func(docs []map[string]interface{}) map[string]map[string]interface{} {
		out := map[string]map[string]interface{}{}
		for _, d := range docs {
			out[key(d)] = d
		}
		return out
	}
	base := render("config/authorization-boundary-policy/base/policy-k8s.yaml")
	ocp := render("config/authorization-boundary-policy/ocp/policy-ocp.yaml")

	assert.Equal(t, index(base), index(render("deploy/authorization-boundary-policy.yaml")),
		"deploy/authorization-boundary-policy.yaml is out of date; run 'make static-policy'")
	assert.Equal(t, index(append(append([]map[string]interface{}{}, base...), ocp...)), index(render("deploy/authorization-boundary-policy-ocp.yaml")),
		"deploy/authorization-boundary-policy-ocp.yaml is out of date; run 'make static-policy'")
}

func resolveDefaultIdentity(s string) string {
	s = strings.ReplaceAll(s, "<OPERATOR_NAMESPACE>", "dell-csm-operator")
	return strings.ReplaceAll(s, "<OPERATOR_SA_NAME>", "dell-csm-operator-manager-service-account")
}

// The API server charges a fixed 350000 per authorizer check() and allows 1000000 per CEL expression
// (and 10000000 across one policy binding). An expression that exceeds its limit does not fail
// validation: it errors at request time, and the policy then denies EVERY requester, including ones
// that hold every right. Clusters differ in how strictly they account for this, so a policy can pass
// on one Kubernetes version and lock out all CR creation on another (seen on 1.34 with three checks in
// one expression). This test holds the shipped policies to the limits, independent of the server
// version a developer happens to test on.
func TestPolicyExpressionsStayWithinTheCELCostBudget(t *testing.T) {
	const (
		costPerCheck       = 350000
		perExpressionLimit = 1000000
		perPolicyBudget    = 10000000
	)
	files := []string{
		"config/authorization-boundary-policy/base/policy-k8s.yaml",
		"config/authorization-boundary-policy/ocp/policy-ocp.yaml",
		"deploy/authorization-boundary-policy.yaml",
		"deploy/authorization-boundary-policy-ocp.yaml",
	}
	for _, rel := range files {
		raw, err := os.ReadFile(filepath.Join("..", "..", rel)) // #nosec G304 -- fixed in-repo artifacts
		if err != nil {
			t.Fatal(err)
		}
		policies := 0
		for _, doc := range strings.Split(string(raw), "\n---") {
			var p admissionv1.ValidatingAdmissionPolicy
			if yaml.Unmarshal([]byte(doc), &p) != nil || p.Kind != "ValidatingAdmissionPolicy" {
				continue
			}
			policies++
			total := 0
			expressions := []string{}
			for _, v := range p.Spec.Variables {
				expressions = append(expressions, v.Expression)
			}
			for _, v := range p.Spec.Validations {
				expressions = append(expressions, v.Expression)
			}
			for _, e := range expressions {
				checks := strings.Count(e, ".check(")
				total += checks * costPerCheck
				assert.LessOrEqual(t, checks*costPerCheck, perExpressionLimit,
					"%s: %d authorizer checks in one expression exceed the per-expression cost limit "+
						"(max %d); split it into one validation per check: %s",
					rel, checks, perExpressionLimit/costPerCheck, e)
			}
			// matchConditions are evaluated against a separate, smaller budget and must not call the authorizer.
			for _, m := range p.Spec.MatchConditions {
				assert.NotContains(t, m.Expression, ".check(", "%s: matchCondition %s calls the authorizer", rel, m.Name)
			}
			assert.Less(t, total, perPolicyBudget, "%s: worst-case authorizer cost of %s exceeds the per-policy budget", rel, p.Name)
		}
		assert.NotZero(t, policies, "%s: no policy found", rel)
	}
}
