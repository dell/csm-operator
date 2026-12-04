<!--
Copyright © 2026 Dell Inc. or its subsidiaries. All Rights Reserved.
-->

# Authorization-boundary policy

`ValidatingAdmissionPolicy` manifests that deny creating or changing the spec of a
`ContainerStorageModule` unless the requester already holds the cluster-level rights the
operator would provision on its behalf (create `ClusterRoleBindings`, patch `nodes`, create
`PersistentVolumes`, the further rights listed below for the driver being installed, and on OpenShift use the
`privileged` SCC).

The policy is a **cluster-admin prerequisite**. The operator does not install it. It
logs a warning at startup and raises a Warning Event on each `ContainerStorageModule`
when the policy is missing, or is installed but not enforced (no `ValidatingAdmissionPolicyBinding` references it
with `Deny` in `validationActions`). The operator needs `get` on `validatingadmissionpolicies` and `list` on
`validatingadmissionpolicybindings` for this.

Requires Kubernetes 1.30+ (`ValidatingAdmissionPolicy` GA).

| File | Contents |
|------|----------|
| `deploy/authorization-boundary-policy.yaml` | Policy and binding for Kubernetes |
| `deploy/authorization-boundary-policy-ocp.yaml` | OpenShift: the same policy and binding, plus the privileged-SCC policy and binding. Apply **instead of** the file above. |

## What the policy evaluates

| Request | Evaluated by the policy? |
|---|---|
| CREATE | Yes |
| UPDATE that changes `spec` | Yes |
| UPDATE that adds, changes or removes any `storage.dell.com/*` annotation | **Yes** (see below) |
| UPDATE to status (`containerstoragemodules/status`) | No |
| UPDATE to labels or to annotations outside `storage.dell.com/` | No |
| DELETE | No (RBAC governs it) |
| Any request made by the operator ServiceAccount | No (excluded, see below) |

An evaluated request is allowed only if the requester holds the cluster-level rights the
operator provisions on a `ContainerStorageModule`'s behalf: create `ClusterRoleBindings`, patch
`nodes`, create `PersistentVolumes` (required for every driver), plus what the driver's ClusterRole grants beyond
those, and on OpenShift use the `privileged` SCC:

| Right | Required for |
|---|---|
| create and delete `customresourcedefinitions` | PowerFlex, PowerMax, PowerScale (`isilon`), PowerStore, Unity |
| create `namespaces` | PowerFlex, PowerMax, PowerScale (`isilon`), PowerStore |
| create, delete and patch `configmaps` | PowerFlex |
| create, delete and update `secrets` | COSI |

The per-driver checks are in addition to the three that apply to every driver, never instead of them. A test fails
when a driver ClusterRole gains a write right that the policy neither checks nor lists as reviewed.

### Module checks

A `ContainerStorageModule` that enables certain modules makes the operator provision further cluster-scoped RBAC,
whether or not it has a `spec.driver`. The authorization proxy server CR has no `spec.driver`, so none of the
driver checks above apply to it. These checks are keyed on the modules in `spec.modules`, again in addition to the
three that apply to every CR:

| Applies when | Rights required | Why |
|---|---|---|
| the `authorization-proxy-server` module is enabled, **or** any CR (with or without a driver) enables the `observability` module's `cert-manager` component | `get`, `list`, `create`, `update` `secrets`; `create` `pods`; `update` `customresourcedefinitions`, `validatingwebhookconfigurations`, `mutatingwebhookconfigurations`, `apiservices`, `certificatesigningrequests` | the shared cert-manager ClusterRoles (`operatorconfig/moduleconfig/common/cert-manager`) |
| the `authorization-proxy-server` module is enabled | `create`, `update` `configmaps`; `create` `deployments` | the authorization module ClusterRoles (`operatorconfig/moduleconfig/authorization/*`) |

An absent `enabled` counts as enabled, so a malformed CR is checked rather than skipped. A disabled module, or an
observability module without the `cert-manager` component, adds no requirement.

These are representative verbs per resource, not every verb the ClusterRoles grant: the API server charges 350000 per
authorizer check against a 10000000 per-policy budget, so the policy holds at most 28 checks
(`TestPolicyExpressionsStayWithinTheCELCostBudget`). The module ClusterRoles' other write rights are listed, each with
a reason, in `reviewedWithoutCheck` in `pkg/operatorutils/authzboundary_drift_test.go`, which fails when a module
ClusterRole gains a write right that is neither checked nor listed.

### Why `storage.dell.com/*` annotations are treated like `spec`

The operator reads some annotations as input and turns them into a `spec` write that it makes
itself, with its own ServiceAccount, which the policy excludes. When a CR is `Failed` and carries
`storage.dell.com/UpgradeRollbackEligible: "true"` and `storage.dell.com/PreUpgradeSnapshot`, the
operator restores the CR's `spec` from the snapshot annotation. If a requester without the cluster
rights could set those annotations, they could change `spec` without ever being evaluated. This was
reproduced on a cluster: such a tenant was denied CREATE and any `spec` change, set the two
annotations, and after the CR failed the operator rewrote `spec` to the tenant-supplied snapshot.

So the policy protects the whole `storage.dell.com/` prefix (the operator itself writes
`CSMOperatorConfigVersion`, `CSMVersion` and `PreviouslyAppliedConfiguration` as well). Re-applying
an annotation with its current value, and any annotation outside the prefix (for example GitOps
tracking annotations), is not affected.

## The operator identity in the policy

Each policy has an `exclude-operator-sa` match condition so the operator's own writes to a
`ContainerStorageModule` spec (for example setting `spec.version` during an upgrade) are not
evaluated as a tenant request. It is an **exact match** on:

```
system:serviceaccount:<operator namespace>:<operator ServiceAccount name>
```

The shipped `deploy/` files use the standard install identity:

```
system:serviceaccount:dell-csm-operator:dell-csm-operator-manager-service-account
```

They are correct as-is **only** when the operator runs in namespace `dell-csm-operator` with that
ServiceAccount. For any other namespace or ServiceAccount name, render the policy for your
identity first (below). A wrong identity does not make the policy weaker for tenants. It
makes the operator's own spec writes subject to the policy. `config/rbac/role.yaml` currently grants the operator
the verbs the policy checks, but do not rely on that: keep the exclusion correct.

Do not widen the match (for example to any namespace). The exclusion is only safe while it
names exactly one ServiceAccount.

### Find your operator identity

```sh
kubectl get deployment dell-csm-operator-controller-manager -n <operator-namespace> \
  -o jsonpath='{.spec.template.spec.serviceAccountName}'
```

- **Standard install** (`deploy/operator.yaml`): namespace `dell-csm-operator`, ServiceAccount
  `dell-csm-operator-manager-service-account`.
- **OLM**: the namespace is the one the operator was installed into (for example
  `openshift-operators`, or a namespace you chose). The ServiceAccount name comes from the
  ClusterServiceVersion (`serviceAccountName: dell-csm-operator-manager-service-account`), so
  the identity is
  `system:serviceaccount:<install namespace>:dell-csm-operator-manager-service-account`.
  Confirm it with the command above.
- **Custom kustomize install**: `config/default/kustomization.yaml` sets
  `namePrefix: dell-csm-operator-`, and the ServiceAccount is `<namePrefix>manager-service-account`.
  If you change `namePrefix` or the namespace, the identity changes too.

No Helm chart for the operator exists in this repository, so no Helm instructions are provided.

## Install

### Standard install (`dell-csm-operator`)

```sh
kubectl apply -f deploy/authorization-boundary-policy.yaml        # Kubernetes
kubectl apply -f deploy/authorization-boundary-policy-ocp.yaml    # OpenShift (instead)
```

### OLM or custom namespace, standard ServiceAccount name

From a checkout of this repository:

```sh
make static-policy OPERATOR_NAMESPACE=openshift-operators POLICY_OUT_DIR=/tmp/csm-policy
kubectl apply -f /tmp/csm-policy/authorization-boundary-policy.yaml       # Kubernetes
kubectl apply -f /tmp/csm-policy/authorization-boundary-policy-ocp.yaml   # OpenShift (instead)
```

Without the build tooling, substitute the namespace in the shipped file:

```sh
sed 's|system:serviceaccount:dell-csm-operator:|system:serviceaccount:openshift-operators:|' \
  deploy/authorization-boundary-policy.yaml | kubectl apply -f -
```

### Custom ServiceAccount name

```sh
make static-policy OPERATOR_NAMESPACE=<namespace> OPERATOR_SA_NAME=<serviceaccount> \
  POLICY_OUT_DIR=/tmp/csm-policy
```

or

```sh
sed 's|system:serviceaccount:dell-csm-operator:dell-csm-operator-manager-service-account|system:serviceaccount:<namespace>:<serviceaccount>|' \
  deploy/authorization-boundary-policy.yaml | kubectl apply -f -
```

`OPERATOR_NAMESPACE` and `OPERATOR_SA_NAME` default to `dell-csm-operator` and
`dell-csm-operator-manager-service-account`. Without `POLICY_OUT_DIR`, `make static-policy`
rewrites the files in `deploy/`.

### Do not rename the policy

The operator looks the policy up by its exact name, `csm-authorization-boundary.storage.dell.com`.
The policy is deliberately not part of `config/install`, so `namePrefix` does not rename it. Keep that name.

## Verify

```sh
kubectl get validatingadmissionpolicy csm-authorization-boundary.storage.dell.com -o yaml \
  | grep -B1 'name: exclude-operator-sa'
```

On OpenShift, also confirm the overlay policy (the privileged-SCC check) is installed. The base
policy alone does not check it:

```sh
kubectl get validatingadmissionpolicy csm-authorization-boundary-ocp.storage.dell.com
```

The `expression` line above it must name your operator namespace and ServiceAccount. At startup the
operator logs a Warn if the policy is missing, if it is installed but no binding with `Deny` references it, or if the exclusion does not name the operator's
own namespace. On OpenShift it also logs a Warn, and raises a Warning Event on each
`ContainerStorageModule`, if the OpenShift policy is missing. On Kubernetes the OpenShift policy is
not required and must not be installed. It checks the namespace only, not the ServiceAccount name, so verify the name yourself.

## If the operator moves

The policy is not updated by operator upgrades or reinstalls. If the operator is reinstalled into
a different namespace, or its ServiceAccount name changes, **re-render and re-apply the policy**
for the new identity. Until you do, the exclusion names the old identity.

## Sources

`base/policy-k8s.yaml` and `ocp/policy-ocp.yaml` hold the source policies, with the identity written as
the placeholders `<OPERATOR_NAMESPACE>` and `<OPERATOR_SA_NAME>`. `make static-policy` builds them with
kustomize, substitutes the placeholders in every policy, and fails if any `<OPERATOR_` token remains in the
rendered files.
