# Installing ArgoCD and argocd-agent in a Custom Namespace (Hub and Spoke)

This is a demo/runbook for running the hub's ArgoCD instance (principal) and every spoke's ArgoCD
instance (agent) in a namespace **other than** the default `openshift-gitops`.

## What this achieves

- The namespace the `GitOpsCluster` CR itself is created in now controls the ArgoCD/argocd-agent
  namespace **end-to-end** — on the hub (principal, certs, Policy, cluster secrets) and on every
  managed cluster (agent, operator-installed ArgoCD CR, CA delivery) alike. Before an earlier
  version of this change, spokes always installed into the hardcoded `openshift-gitops` regardless
  of what the hub used.
- There is no separate field that picks the namespace. `GitOpsCluster.spec.argoServer.argoNamespace`
  exists on the CRD but is reserved for future use and is never read for this purpose —
  `GetEffectiveArgoNamespace(gitOpsCluster)` always returns `gitOpsCluster.Namespace` directly. To
  put ArgoCD/argocd-agent in a custom namespace, create the `GitOpsCluster` CR itself in that
  namespace; there is nothing else to *decide*. `argoServer.argoNamespace` is an optional field
  (`+optional`/`omitempty`) — you can leave it unset entirely; setting it to the same value as the
  CR's own `metadata.namespace` is purely for a human reader's clarity, since the controller ignores
  whatever you put there either way.

## The one hard constraint

**Within a single `GitOpsCluster` CR, the hub and every spoke it targets MUST use the identical
namespace name.**

This constraint is scoped to one `GitOpsCluster` CR (one hub ArgoCD/principal instance) — it is
**not** a hub-wide "only one ArgoCD namespace ever" rule. Running multiple, independent
`GitOpsCluster` CRs on the same hub, each with its own namespace, is supported — **but only as long
as their managed-cluster sets are completely disjoint; zero overlap is allowed.** `Policy`/
`PlacementBinding` and the dynamic `AddOnTemplate` (named
`gitops-addon-{gitopscluster-ns}-{gitopscluster-name}`) are correctly keyed off each `GitOpsCluster`
CR's own identity, and CA/cert secrets and the principal-image drift-heal watcher are keyed off the
target managed cluster's own namespace — but `ManagedClusterAddOn` (fixed name `gitops-addon`) and
`AddOnDeploymentConfig` (fixed name `gitops-addon-config`) are **not**: they're hardcoded singletons
per managed cluster, shared by whichever `GitOpsCluster` last reconciled it, regardless of how many
`GitOpsCluster`s exist. That's the actual mechanism behind the constraint — see "Demo 2: multiple
independent `GitOpsCluster` CRs, each targeting a different set of managed clusters" below for the
full code-level detail, the visible symptom you'd hit first, and why it's unavoidable rather than a
bug you can configure
around.

**Known issue — create exactly one `GitOpsCluster` CR per namespace.** This is separate from the
disjoint-managed-cluster-sets rule above and applies even when two `GitOpsCluster` CRs target
completely disjoint clusters. The default Policy-based delivery path (`generateArgoCDPolicyYaml`)
hardcodes the `ArgoCD` CR's own `metadata.name` to `acm-openshift-gitops` — only its `namespace` is
templated, from `GetEffectiveArgoNamespace`. Two `GitOpsCluster` CRs that share a namespace therefore
each generate their own Policy (`<name1>-argocd-policy`, `<name2>-argocd-policy`, both
`remediationAction: enforce`), but both Policies target the *exact same* `ArgoCD` CR identity — same
name, same namespace. If the two `GitOpsCluster`s' `gitopsAddon.argoCDAgent` configs differ at all,
the Policies fight over that one object's spec, flapping between `Compliant`/`NonCompliant`
indefinitely. Even with identical configs it's fragile: deleting either `GitOpsCluster` deletes only
its own Policy (`pruneObjectBehavior: None` orphans the `ArgoCD` CR rather than deleting it), silently
leaving the surviving Policy as sole owner of an object it never fully described by itself. Every demo
below creates exactly one `GitOpsCluster` CR per namespace — stick to that pattern; if you need more
than one, give each its own namespace (see "Demo 2" below).

## How the namespace is chosen

There is exactly one way to pick a custom namespace, for every mode (agent and basic pull model
alike): **create the `GitOpsCluster` CR itself in that namespace.**
`GetEffectiveArgoNamespace(gitOpsCluster)` always resolves to `gitOpsCluster.Namespace` — there is
no field to set to override or duplicate it *functionally*. `spec.argoServer.argoNamespace` is
optional and can be left unset; this guide sets it to the same value as the namespace purely for
clarity, since it has no effect either way.

This demo uses `my-gitops` as the example namespace everywhere below — substitute your own name,
but use the **same** value every place `my-gitops` appears in this guide (including the
`GitOpsCluster` CR's own `metadata.namespace`).


## Demo 1: agent mode in a custom namespace

This follows the same overall sequence as "Agent Mode Setup Order" in AGENT.md — the only
difference is every `openshift-gitops` reference becomes `my-gitops`, including the namespace the
hub's own ArgoCD instance, the `GitOpsCluster` CR, the `Placement`/`ManagedClusterSetBinding`, and
the `AppProject` all live in.

### 0. Prerequisites

- Install the OpenShift GitOps operator on the hub, but target the custom namespace instead of
  `openshift-gitops`:

```bash
kubectl create namespace my-gitops
# Install the operator/CSV as usual, then create the ArgoCD CR in my-gitops (not openshift-gitops)
```

#### If the hub already has an ArgoCD instance running in `openshift-gitops`

This is the common case — the OpenShift GitOps operator auto-creates a default `ArgoCD` CR named
`openshift-gitops` in the `openshift-gitops` namespace as soon as it's installed
(`DISABLE_DEFAULT_ARGOCD_INSTANCE=false` is the product default), so most hubs already have one
running before you ever start this demo.

**Do not delete, patch, or "reinstall" that existing instance, and do not reinstall the operator
either.** The safe path is to leave it running untouched and add a second, fully independent
`ArgoCD` CR in `my-gitops` alongside it:

- The operator only needs to be installed **once** per hub. Its `OperatorGroup` must already be in
  `AllNamespaces` mode which means it is already reconciling `ArgoCD` CRs in *any* namespace, not
  just `openshift-gitops`. So "installing the operator" for `my-gitops` is a no-op if it's already on
  the hub — skip straight to creating the namespace and the `ArgoCD` CR.
- Verify this before proceeding:

  ```bash
  # Confirm there's exactly one GitOps operator subscription/CSV on the hub — you don't need a second
  kubectl get subscription.operator -n openshift-gitops-operator

  # Confirm OperatorGroup is AllNamespaces: spec.targetNamespaces is absent (it's only set for
  # namespace-scoped groups) AND status.namespaces is [""] (empty string = "all namespaces")
  kubectl get operatorgroup -n openshift-gitops-operator -o yaml | grep -E "targetNamespaces|namespaces:" -A2

  # See what's already there, so you know what NOT to touch
  kubectl get argocd -A
  kubectl get gitopscluster -A
  ```

- Creating a new `ArgoCD` CR in `my-gitops` is non-destructive: the operator's reconcile loop is
  per-CR, so it stands up a brand-new, independent set of components (its own
  `application-controller`, `applicationset-controller`, `repo-server`, `redis`, `server`, and
  `argocd-cm`/`argocd-rbac-cm`/`argocd-secret`) scoped to `my-gitops`. It does not restart, resync, or
  otherwise affect the `openshift-gitops` instance or anything already managed by it. See "Demo 2:
  multiple independent `GitOpsCluster` CRs, each targeting a different set of managed clusters" below
  for the full mechanics, the `ARGOCD_CLUSTER_CONFIG_NAMESPACES`/`DISABLE_DEFAULT_ARGOCD_INSTANCE`
  operator settings that affect RBAC auto-grants for the new instance, and the hard rule about
  disjoint managed-cluster sets.
- Don't reuse any existing `GitOpsCluster`/`Placement`/`ManagedClusterSetBinding` names from the
  `openshift-gitops` setup, and don't point this demo's `Placement` at managed clusters already
  targeted by an existing `GitOpsCluster` — see "The one hard constraint" above. Picking a disjoint
  set of test clusters keeps this demo fully isolated from
  whatever is already running in `openshift-gitops`.
- If, after testing, you decide you actually want to retire the `openshift-gitops` instance and
  consolidate everything into `my-gitops`, that's a separate, deliberate migration — see "Demo 4:
  migrating an existing ArgoCD instance to a new namespace on the same managed cluster" below for the
  relocation steps and the caveats around orphaned `Policy`/`PlacementBinding` objects.

### 1. Create the hub ArgoCD CR as principal, in the custom namespace

**First, create the `ArgoCD` CR itself in `my-gitops` — the `patch` below only works once it
exists.** The safest way to do this is to clone the existing default instance's spec rather than
write one from scratch, so the new instance starts with the same operator defaults
(`Prerequisites` above already told you not to touch the original):

```bash
kubectl get argocd openshift-gitops -n openshift-gitops -o json \
  | jq 'del(.metadata.resourceVersion, .metadata.uid, .metadata.creationTimestamp, .metadata.generation, .metadata.selfLink, .metadata.managedFields, .metadata.ownerReferences, .status) | .metadata.namespace = "my-gitops"' \
  | kubectl apply -f -
```

Now patch it to enable the controller and turn it into the argocd-agent principal:

```bash
kubectl patch argocd openshift-gitops -n my-gitops --type=merge -p '{
  "spec": {
    "controller": {"enabled": true},
    "argoCDAgent": {
      "principal": {
        "enabled": true,
        "auth": "mtls:CN=system:open-cluster-management:cluster:([^:]+):addon:gitops-addon:agent:gitops-addon-agent",
        "destinationBasedMapping": true,
        "namespace": {"allowedNamespaces": ["*"]}
      }
    },
    "sourceNamespaces": ["*"]
  }
}'
```

(Note: the ArgoCD CR's own `metadata.name` does not need to match the namespace — only the
namespace itself needs to be consistent hub/spoke.)

**Grant the principal's own ServiceAccount RBAC before waiting on it.** Like the spoke agent (see
step 4 below), the principal component's ServiceAccount (`openshift-gitops-agent-principal`) gets no
RBAC from the operator by default in a custom namespace — neither this repo's controller nor the
ArgoCD operator creates it. The likely reason you won't hit this when installing the default ArgoCD
instance in the default NS `openshift-gitops` is :  `my-gitops` isn't in the hub operator's
`ARGOCD_CLUSTER_CONFIG_NAMESPACES` list (which defaults to `openshift-gitops` only). Without the
`ClusterRoleBinding` below, the principal pod `FATAL`s on startup — first on a namespaced
`applications.argoproj.io ... in the namespace "my-gitops"` error while populating its initial source
cache, and then, immediately after, on a **cluster-scoped** `namespaces ... at the cluster scope` and
`applications.argoproj.io ... at the cluster scope` error once its background informers start:

```bash
kubectl create clusterrolebinding my-gitops-argocd-agent-principal-reader \
  --clusterrole=view \
  --serviceaccount=my-gitops:openshift-gitops-agent-principal
```

A dead principal pod means its Route has no healthy backend, so every spoke agent that tries to
connect sees a bare TLS `authentication handshake failed: EOF` (no cert error — nothing was listening
to hand one back). Confirm the principal pod comes up `Running`/`Ready` before moving on — everything
downstream (Policy generation, spoke agent connectivity) depends on it:

```bash
kubectl get pods -n my-gitops -l app.kubernetes.io/component=principal
```

**`view` is read-only — the principal also needs to write back to `Application`s it owns.** Once an
agent starts sending `status-update` events (an `Application` actually synced on a spoke), the
principal fails to relay the status back with `applications.argoproj.io "..." is forbidden: ...
cannot patch resource "applications" ... in the namespace "my-gitops"`. Unlike the read requirement,
this write only ever targets `Application` objects in the principal's own namespace (they always live
in `my-gitops`, regardless of which spoke they're destined for), so a namespace-scoped `RoleBinding`
is correct here — no `ClusterRoleBinding` needed for this one:

```bash
kubectl create rolebinding my-gitops-argocd-agent-principal-writer \
  --clusterrole=edit \
  --serviceaccount=my-gitops:openshift-gitops-agent-principal \
  -n my-gitops
```

No pod restart needed — RBAC takes effect immediately, and the event processor already retries the
queued status-update on its own.

### 2. Patch default AppProject in `my-gitops`

```bash
kubectl patch appproject default -n my-gitops --type=merge -p '{
  "spec": {
    "destinations": [{"name":"*","namespace":"*","server":"*"}],
    "clusterResourceWhitelist": [{"group":"*","kind":"*"}],
    "sourceNamespaces": ["*"],
    "sourceRepos": ["*"]
  }
}'
```

Both `destinations` and `sourceNamespaces` wildcards here are required, not cosmetic: the
argocd-agent principal only propagates an `AppProject` down to an agent if the `AppProject`'s
`destinations`/`sourceNamespaces` actually match what that agent is configured for. Leave either one
narrower than `"*"` (e.g. the stock `AppProject` default of `sourceNamespaces: []`/no wildcard) and
the principal silently skips propagating it — the agent then has no local `AppProject` to validate
its `Application`s against, and anything referencing `project: default` fails to sync with no
obvious error pointing back to this cause.

### 3. Create the Placement + GitOpsCluster in the custom namespace

```bash
kubectl apply -f - <<'EOF'
apiVersion: cluster.open-cluster-management.io/v1beta2
kind: ManagedClusterSetBinding
metadata:
  name: global
  namespace: my-gitops
spec:
  clusterSet: global
---
apiVersion: cluster.open-cluster-management.io/v1beta1
kind: Placement
metadata:
  name: agent-placement
  namespace: my-gitops
spec:
  clusterSets:
  - global
  tolerations:
  - key: cluster.open-cluster-management.io/unreachable
    operator: Exists
  - key: cluster.open-cluster-management.io/unavailable
    operator: Exists
  predicates:
  - requiredClusterSelector:
      labelSelector:
        matchExpressions:
        - key: name
          operator: In
          values:
          - <cluster1>
---
apiVersion: apps.open-cluster-management.io/v1beta1
kind: GitOpsCluster
metadata:
  name: mc-gitops-agent
  namespace: my-gitops        # <-- this is what drives hub AND spoke; nothing else to set
spec:
  argoServer:
    cluster: local-cluster
    argoNamespace: my-gitops  # optional field, ignored by the controller
  placementRef:
    kind: Placement
    apiVersion: cluster.open-cluster-management.io/v1beta1
    name: agent-placement
  gitopsAddon:
    enabled: true
    argoCDAgent:
      enabled: true
      mode: managed
EOF
```

`argoServer.argoNamespace` above is optional and set here only for a human reader's clarity —
`CreateArgoCDAgentClusters` (agent mode's cluster-secret creation), like every other call site,
resolves the effective namespace via `GetEffectiveArgoNamespace()`, which is always the
`GitOpsCluster` CR's own `metadata.namespace` (`my-gitops` above), regardless of what you put in
`argoServer.argoNamespace`.

### 4. Wait for the generated Policy, then append the required RBAC to the Policy

`CreateArgoCDPolicy` (`argocd_policy.go`) deliberately never auto-generates RBAC — per its own doc
comment, the Policy is "created once and never updated automatically," specifically so you can
hand-edit it to add `ClusterRole`/`ClusterRoleBinding` object-templates. Do this **now, before**
verifying anything landed on the spoke: without it, the agent's `destinationBasedMapping: true`
startup path needs a cluster-scoped read grant the default install never provides, so the agent pod
will crash-loop fatally the moment it's created — doing the RBAC patch first means step 5's
verification actually finds a healthy pod instead of a crash loop to debug.

Wait for the controller to generate the Policy:

```bash
kubectl get policy <gitopscluster CR name>-argocd-policy -n my-gitops -w
```

Then hand-edit it (`kubectl edit policy <gitopscluster CR name>-argocd-policy -n my-gitops`) to append a
`ConfigurationPolicy` object-template granting **both** RBAC bindings the agent setup needs — the
app-controller's cluster-admin grant (AGENT.md "Agent Mode Setup Order" step 11, needed once ApplicationSets start targeting
`local-cluster`) and the agent's cluster-reader grant (needed to avoid the `destinationBasedMapping`
startup crash above) — with every ServiceAccount's namespace set to `my-gitops`, not
`openshift-gitops`:

```yaml
  - objectDefinition:
      apiVersion: policy.open-cluster-management.io/v1
      kind: ConfigurationPolicy
      metadata:
        name: agent-gitops-argocd-rbac-policy
      spec:
        pruneObjectBehavior: None
        remediationAction: enforce
        severity: medium
        object-templates:
          - complianceType: musthave
            objectDefinition:
              apiVersion: rbac.authorization.k8s.io/v1
              kind: ClusterRoleBinding
              metadata:
                name: acm-openshift-gitops-cluster-admin
              roleRef:
                apiGroup: rbac.authorization.k8s.io
                kind: ClusterRole
                name: cluster-admin
              subjects:
                - kind: ServiceAccount
                  name: acm-openshift-gitops-argocd-application-controller
                  namespace: my-gitops   # <-- not openshift-gitops
          - complianceType: musthave
            objectDefinition:
              apiVersion: rbac.authorization.k8s.io/v1
              kind: ClusterRoleBinding
              metadata:
                name: acm-openshift-gitops-argocd-agent-cluster-reader
              roleRef:
                apiGroup: rbac.authorization.k8s.io
                kind: ClusterRole
                name: view
              subjects:
                - kind: ServiceAccount
                  name: acm-openshift-gitops-agent-agent
                  namespace: my-gitops   # <-- not openshift-gitops
```

Appending it to the existing `mc-gitops-agent-argocd-policy` (rather than creating a separate
`Policy`) means it rides the same `PlacementBinding` and gets distributed to every managed cluster
the `Placement` already targets — one edit, every spoke, instead of a manual
`kubectl create clusterrolebinding` per cluster. If your ArgoCD instance name differs from
`acm-openshift-gitops`, the two `ClusterRoleBinding` subjects' ServiceAccount names change with it
(`<argocd-instance-name>-argocd-application-controller` / `<argocd-instance-name>-agent-agent`), but
the namespace is always the same `GetEffectiveArgoNamespace()` value (`my-gitops` here) for both.

### 5. Wait, then verify the namespace landed correctly on BOTH sides

On the hub, confirm the `ARGOCD_NAMESPACE` variable was written into the AddOnDeploymentConfig:

```bash
kubectl get addondeploymentconfig -n <cluster-name> -o yaml | grep -A1 ARGOCD_NAMESPACE
# expect: value: my-gitops
```

On each managed cluster, confirm the namespace was actually created, the ArgoCD CR landed there (not
in `openshift-gitops`), and every pod — including the agent — is `Running`:

```bash
KUBECONFIG=<spoke-kubeconfig> kubectl get ns my-gitops
KUBECONFIG=<spoke-kubeconfig> kubectl get argocd -n my-gitops
KUBECONFIG=<spoke-kubeconfig> kubectl get pods -n my-gitops
```

Confirm the hub's CA secret was propagated into the matching namespace on the spoke, not
`openshift-gitops`:

```bash
KUBECONFIG=<spoke-kubeconfig> kubectl get secret argocd-agent-ca -n my-gitops
```

**If the spoke's agent pod is still crash-looping here**, check its logs before assuming the problem
is namespace-related (e.g. a missing default `AppProject`, which is a hub-side object and has no
bearing on the agent pod starting):

```bash
KUBECONFIG=<spoke-kubeconfig> kubectl logs -n my-gitops deploy/acm-openshift-gitops-agent-agent
```

A `FATAL` on startup like:

```
level=error msg="failed to populate the source cache" error="applications.argoproj.io is forbidden:
User \"system:serviceaccount:my-gitops:acm-openshift-gitops-agent-agent\" cannot list resource
\"applications\" in API group \"argoproj.io\" at the cluster scope" module=Agent
```

means step 4's RBAC patch either wasn't applied, hasn't propagated to this cluster yet, or doesn't
match this ArgoCD instance's actual ServiceAccount name — check
`kubectl get policy mc-gitops-agent-argocd-policy -n my-gitops -o yaml` on the hub to confirm the
`agent-gitops-argocd-rbac-policy` object-template is really there with the right namespace, and
`kubectl get policy mc-gitops-agent-argocd-policy -n my-gitops -o jsonpath='{.status}'` to confirm
compliance.

### 6. Create ApplicationSet to verify if the agent pull model works

```yaml
apiVersion: argoproj.io/v1alpha1
kind: ApplicationSet
metadata:
  name: guestbook-appset
  namespace: my-gitops       # <-- not openshift-gitops
spec:
  generators:
  - clusterDecisionResource:
      configMapRef: acm-placement
      labelSelector:
        matchLabels:
          cluster.open-cluster-management.io/placement: agent-placement
      requeueAfterSeconds: 30
  template:
    metadata:
      name: '{{name}}-guestbook'
    spec:
      project: default
      source:
        repoURL: https://github.com/argoproj/argocd-example-apps
        targetRevision: HEAD
        path: guestbook
      destination:
        name: '{{name}}'
        namespace: guestbook
      syncPolicy:
        automated:
          prune: true
          selfHeal: true
        syncOptions:
        - CreateNamespace=true
```

**If the `guestbook-ui` pod crash-loops with `(13)Permission denied: ... could not bind to address
[::]:80`**, this is unrelated to everything above — it's a well-known OpenShift incompatibility with
this specific upstream demo image, not a GitOps/argocd-agent/RBAC problem. `gcr.io/google-samples/
gb-frontend:v5` runs Apache on port 80 assuming it can run as root; OpenShift's default
`restricted-v2` SCC forces pods to run as an arbitrary non-root UID with no extra capabilities, so
binding to any port below 1024 fails. The `Application` itself syncing successfully (namespace,
`Service`, and `Deployment` all created) confirms the pipeline is working correctly end-to-end — this
is purely a demo-image/OpenShift-security-context mismatch. Workaround, if you want this exact demo
app to actually come up (grants its `default` ServiceAccount the `anyuid` SCC, then forces the
already-admitted pod to be recreated so it picks up the new SCC — granting it alone doesn't affect a
pod that was already admitted under `restricted-v2`):

```bash
oc adm policy add-scc-to-user anyuid -z default -n guestbook
oc delete pod -n guestbook -l app=guestbook-ui
```

## Demo 2: multiple independent `GitOpsCluster` CRs, each targeting a different set of managed clusters

you can run any number of fully independent, isolated agent-mode stacks on one hub, each with
its own namespace, principal, and CA. **The steps are exactly Demo 1, repeated in a new namespace.**
There is exactly one hard rule that cannot be bent, and one documented gap worth knowing before you
start.

### The hard rule: every `GitOpsCluster`'s Placement must target a completely disjoint set of managed clusters

**No two `GitOpsCluster` CRs may ever target the same managed cluster — not even from two different
namespaces.** This isn't a soft recommendation; it's a hard architectural limit:

- `ManagedClusterAddOn` (name `gitops-addon`) and `AddOnDeploymentConfig` (name
  `gitops-addon-config`) are both hardcoded **singletons per managed cluster**
  (`addon_management.go:274-356`) — there is only ever one `gitops-addon` pod per spoke, period, no
  matter how many `GitOpsCluster` CRs exist on the hub.
- Each `GitOpsCluster`'s reconcile independently computes its own expected config references and
  **removes any config reference it doesn't recognize as its own** (`addon_management.go:393-421`).
  Point two `GitOpsCluster`s at the same managed cluster and their reconciles fight over this one
  `ManagedClusterAddOn` object — whichever reconciled most recently "wins," silently stripping the
  other's `AddOnTemplate`/namespace wiring, in a flapping loop.
- You'll usually hit a shallower symptom first: `generateArgoCDPolicyYaml`
  (`argocd_policy.go:253-254`) names the inner `ConfigurationPolicy` template from the
  `GitOpsCluster`'s own `.Name` only — never its namespace. If two `GitOpsCluster`s share a name
  *and* happen to target an overlapping cluster, the second one's generated `Policy` goes
  `NonCompliant` with:
  ```
  NonCompliant; template-error; Template name must be unique. Policy template with kind:
  ConfigurationPolicy name: <name>-argocd-config-policy already exists in policy
  <other-namespace>.<name>-argocd-policy
  ```
  This is a real, separately-fixable naming bug — but fixing it alone would **not** make overlapping
  targets work. The `ManagedClusterAddOn` singleton above is the actual, deeper blocker, and using
  different `GitOpsCluster` names doesn't route around it.

Before creating any new `GitOpsCluster`/`Placement` pair, audit every existing Placement's cluster
selection on the hub and confirm zero overlap with the new one.

### What's different from Demo 1

Everything in Demo 1 applies verbatim — repeat it in the new namespace, pointed at a disjoint
cluster list. Every one of the following needs its **own, separate copy** in the new namespace; none
of it is shared or inherited from an existing instance:

- The `ArgoCD` CR itself, patched as principal (Demo 1 step 1).
- Both `argocd-agent-principal` RBAC grants: the cluster-scoped read `ClusterRoleBinding` and the
  namespace-scoped write `RoleBinding` (Demo 1 step 1).
- The default `AppProject` patch (Demo 1 step 2).
- `ManagedClusterSetBinding`, `Placement` (pointed at a cluster list with **zero overlap** with any
  other `GitOpsCluster`'s Placement), and `GitOpsCluster` (Demo 1 step 3).
- The RBAC `ConfigurationPolicy` hand-appended to the generated `Policy` (Demo 1 step 4) — the
  `ClusterRoleBinding`s' `ServiceAccount` subjects must point at the **new** namespace, not the first
  instance's.
- The `ApplicationSet` (Demo 1 step 6).

Only one GitOps operator install is needed for all of this — see Demo 1's "If the hub already has an
ArgoCD instance running in `openshift-gitops`" (step 0) for the `OperatorGroup`/
`ARGOCD_CLUSTER_CONFIG_NAMESPACES`/`DISABLE_DEFAULT_ARGOCD_INSTANCE` details, which apply identically
here: the same operator reconciles `ArgoCD` CRs in any namespace, so a second `ArgoCD` CR in a second
namespace just gets you a second, fully independent set of components.

A few things that are genuinely independent between instances, worth knowing:

- **Each instance gets a cryptographically independent CA.** `EnsureArgoCDAgentCASecret` scopes the
  signing CA to `GetEffectiveArgoNamespace(gitOpsCluster)`, so an agent trusting one instance's CA
  cannot validate the other's principal, and vice versa.
- **Each instance is a fully separate ArgoCD UI/API server** — there is no unified view across both
  unless you build one yourself.
- **An `ApplicationSet` stays scoped to its own instance's clusters — but not via RBAC.** Nothing
  blocks a misconfigured `ApplicationSet` in one namespace from pointing at a `Placement` that
  resolves a cluster belonging to a *different* instance; it just has nothing to connect to on the
  other side (that instance's `CreateArgoCDAgentClusters` never created a cluster secret for it, and
  the target cluster's agent is gRPC-connected to its own instance's principal, not this one's). The
  isolation is enforced by topology and data, not access control — always point each namespace's
  `ApplicationSet`(s) at that same namespace's own `GitOpsCluster`/`Placement` pairing.

### Gap: narrowing a Placement leaves an orphaned instance behind — no automated cleanup

If you later edit a `GitOpsCluster`'s `Placement` to drop a managed cluster it previously selected
(rather than deleting the whole `GitOpsCluster`), **nothing tears down what was already installed on
that cluster.** This is a direct consequence of the generated `ConfigurationPolicy`'s
`pruneObjectBehavior: None` — by this repo's deliberate design (the Policy is "created once and never
updated automatically"), the policy-propagator simply stops replicating the Policy to a cluster that
drops out of the decision set; it never deletes what that Policy had already created there. There is
currently no automated mechanism for "cluster removed from a Placement decision, but the
`GitOpsCluster` itself still exists" — a narrower, separate gap from the already-documented
"`GitOpsCluster` deletion is a no-op" limitation (see AGENT.md → "Known Limitations").

**Do not clean this up by deleting the `ManagedClusterAddOn`.** Even if the orphaned instance's
namespace is the only thing you want gone, `ManagedClusterAddOn` is the same per-cluster singleton
described above, and its pre-delete cleanup hook (`gitopsaddon_cleanup.go`) does a **full uninstall**:
it deletes every `ArgoCD` CR carrying the gitopsaddon label in *all* namespaces on that cluster, then
removes the shared OLM operator Subscription entirely — taking down any other, still-active instance
that happens to share that same managed cluster along with it.

Safe manual recovery — run directly on the managed cluster that dropped out of the Placement, never
through the hub's `ManagedClusterAddOn`/Subscription:

```bash
# Substitute the orphaned namespace below (the one the removed cluster used to run):
oc delete argocd -n <orphaned-namespace> -l apps.open-cluster-management.io/gitopsaddon=true
# Wait for the ArgoCD CR's finalizer to fully clear — the operator garbage-collects its own
# workloads (redis/repo-server/app-controller/agent/server). Never force-strip the finalizer.
oc get argocd -n <orphaned-namespace> -w

oc delete namespace <orphaned-namespace>

```

### Worked example: adding a second instance (`my-gitops-1`)

Repeating Demo 1 end-to-end for a second instance in `my-gitops-1`, targeting `cluster2` — a cluster
completely disjoint from `my-gitops`'s `yupchang-mc-1130` in Demo 1 above:

```bash
### Demo 1 step 0 — namespace + operator (skip the operator install if it's already on this hub)
kubectl create namespace my-gitops-1
kubectl apply -n my-gitops-1 -f <argocd.yaml>   # install the operator/CSV as usual, in my-gitops-1

### Demo 1 step 1 — patch the ArgoCD CR as principal, then grant the principal its own RBAC
kubectl patch argocd openshift-gitops -n my-gitops-1 --type=merge -p '{
  "spec": {
    "controller": {"enabled": true},
    "argoCDAgent": {
      "principal": {
        "enabled": true,
        "auth": "mtls:CN=system:open-cluster-management:cluster:([^:]+):addon:gitops-addon:agent:gitops-addon-agent",
        "destinationBasedMapping": true,
        "namespace": {"allowedNamespaces": ["*"]}
      }
    },
    "sourceNamespaces": ["*"]
  }
}'

kubectl create clusterrolebinding my-gitops-1-argocd-agent-principal-reader \
  --clusterrole=view \
  --serviceaccount=my-gitops-1:openshift-gitops-agent-principal

kubectl create rolebinding my-gitops-1-argocd-agent-principal-writer \
  --clusterrole=edit \
  --serviceaccount=my-gitops-1:openshift-gitops-agent-principal \
  -n my-gitops-1

### Demo 1 step 2 — default AppProject
kubectl patch appproject default -n my-gitops-1 --type=merge -p '{
  "spec": {
    "destinations": [{"name":"*","namespace":"*","server":"*"}],
    "clusterResourceWhitelist": [{"group":"*","kind":"*"}],
    "sourceNamespaces": ["*"],
    "sourceRepos": ["*"]
  }
}'

### Demo 1 step 3 — ManagedClusterSetBinding + Placement (disjoint cluster list!) + GitOpsCluster
kubectl apply -f - <<'EOF'
apiVersion: cluster.open-cluster-management.io/v1beta2
kind: ManagedClusterSetBinding
metadata:
  name: global
  namespace: my-gitops-1
spec:
  clusterSet: global
---
apiVersion: cluster.open-cluster-management.io/v1beta1
kind: Placement
metadata:
  name: agent-placement
  namespace: my-gitops-1
spec:
  clusterSets:
  - global
  tolerations:
  - key: cluster.open-cluster-management.io/unreachable
    operator: Exists
  - key: cluster.open-cluster-management.io/unavailable
    operator: Exists
  predicates:
  - requiredClusterSelector:
      labelSelector:
        matchExpressions:
        - key: name
          operator: In
          values:
          - <cluster2>  # <-- disjoint from my-gitops's cluster1; zero overlap
---
apiVersion: apps.open-cluster-management.io/v1beta1
kind: GitOpsCluster
metadata:
  name: mc-gitops-agent
  namespace: my-gitops-1
spec:
  argoServer:
    cluster: local-cluster
    argoNamespace: my-gitops-1  # optional field, ignored by the controller
  placementRef:
    kind: Placement
    apiVersion: cluster.open-cluster-management.io/v1beta1
    name: agent-placement
  gitopsAddon:
    enabled: true
    argoCDAgent:
      enabled: true
      mode: managed
EOF

### Demo 1 step 4 — wait for the generated Policy, then hand-append the RBAC ConfigurationPolicy

kubectl edit policy mc-gitops-agent-argocd-policy -n my-gitops-1
  ...
  - objectDefinition:
      apiVersion: policy.open-cluster-management.io/v1
      kind: ConfigurationPolicy
      metadata:
        name: agent-gitops-argocd-rbac-policy
      spec:
        pruneObjectBehavior: None
        remediationAction: enforce
        severity: medium
        object-templates:
          - complianceType: musthave
            objectDefinition:
              apiVersion: rbac.authorization.k8s.io/v1
              kind: ClusterRoleBinding
              metadata:
                name: acm-openshift-gitops-cluster-admin
              roleRef:
                apiGroup: rbac.authorization.k8s.io
                kind: ClusterRole
                name: cluster-admin
              subjects:
                - kind: ServiceAccount
                  name: acm-openshift-gitops-argocd-application-controller
                  namespace: my-gitops-1   # <-- this instance's own namespace
          - complianceType: musthave
            objectDefinition:
              apiVersion: rbac.authorization.k8s.io/v1
              kind: ClusterRoleBinding
              metadata:
                name: acm-openshift-gitops-argocd-agent-cluster-reader
              roleRef:
                apiGroup: rbac.authorization.k8s.io
                kind: ClusterRole
                name: view
              subjects:
                - kind: ServiceAccount
                  name: acm-openshift-gitops-agent-agent
                  namespace: my-gitops-1   # <-- this instance's own namespace

### Demo 1 step 6 — ApplicationSet
kubectl apply -f - <<'EOF'
apiVersion: argoproj.io/v1alpha1
kind: ApplicationSet
metadata:
  name: guestbook-appset
  namespace: my-gitops-1
spec:
  generators:
  - clusterDecisionResource:
      configMapRef: acm-placement
      labelSelector:
        matchLabels:
          cluster.open-cluster-management.io/placement: agent-placement
      requeueAfterSeconds: 30
  template:
    metadata:
      name: '{{name}}-guestbook'
    spec:
      project: default
      source:
        repoURL: https://github.com/argoproj/argocd-example-apps
        targetRevision: HEAD
        path: guestbook
      destination:
        name: '{{name}}'
        namespace: guestbook
      syncPolicy:
        automated:
          prune: true
          selfHeal: true
        syncOptions:
        - CreateNamespace=true
EOF
```

## Demo 3: upgrading a pre-existing cross-namespace `GitOpsCluster`

A previous version of the controller DID honor `spec.argoServer.argoNamespace` as a real namespace
override on the hub. If you already have a `GitOpsCluster` like this:

```yaml
apiVersion: apps.open-cluster-management.io/v1beta1
kind: GitOpsCluster
metadata:
  name: tenant-a-gitops
  namespace: tenant-a          # the tenant's own namespace
spec:
  argoServer:
    cluster: local-cluster
    argoNamespace: openshift-gitops   # the shared, admin-owned ArgoCD namespace
  placementRef: {...}
  gitopsAddon: {enabled: true, argoCDAgent: {enabled: true, mode: managed}}
```

**upgrading the controller to this version requires no action from you.** On its first reconcile
under the new controller, the `GitOpsCluster` gets stamped with the annotation
`apps.open-cluster-management.io/legacy-argo-namespace: "true"` (detected automatically, because it
already had `status.conditions` from being reconciled before) — see AGENT.md → "Custom ArgoCD
Namespace" for the mechanism. `GetEffectiveArgoNamespace` keeps resolving to `openshift-gitops` for
this CR, forever, exactly as before the upgrade. The hub's ArgoCD instance, certs, and cluster
secrets all keep living in `openshift-gitops`; nothing moves, nothing restarts, nothing gets
re-dispatched.

Verify the stamp landed after the first post-upgrade reconcile:

```bash
kubectl get gitopscluster tenant-a-gitops -n tenant-a \
  -o jsonpath='{.metadata.annotations.apps\.open-cluster-management\.io/legacy-argo-namespace}'
# expect: true
```

Meanwhile, any `GitOpsCluster` created *after* the upgrade — even one that, by habit or copy-paste,
also sets `spec.argoServer.argoNamespace` to something other than its own namespace — gets stamped
`"false"` on its very first reconcile (no prior `status.conditions` to detect) and always uses its
own namespace; the field is simply ignored for it, with no error and no special handling needed.

**The stamp is permanent and is not meant to be reset by hand.** If you manually delete the
`legacy-argo-namespace` annotation from `tenant-a-gitops` hoping to make it re-evaluate as "new," it
won't work the way you might expect: by now this CR already has `status.conditions` (it's been
reconciling for a while), so the very next reconcile just detects that and immediately re-stamps
`"true"` again. There is no supported way to flip an already-legacy CR over to the new,
CR's-own-namespace behavior in place — it keeps honoring `argoServer.argoNamespace` for its entire
lifetime. If you actually want to retire the cross-namespace pattern for `tenant-a-gitops` and
consolidate everything into `openshift-gitops` (or any other single namespace), that's a bigger,
deliberate migration — see "Demo 4: migrating an existing ArgoCD instance to a new namespace on the
same managed cluster" below for the full step-by-step. **Do the old `GitOpsCluster`/`Placement`
first, new one second** — never the other way around: `openshift-gitops`'s `ManagedClusterAddOn` is
still actively owned by `tenant-a-gitops` while it exists, and creating a second `GitOpsCluster`
targeting the same managed clusters before the first one stops reconciling them collides with the
per-managed-cluster `ManagedClusterAddOn` singleton described in Demo 2's hard rule — the same
mechanism, regardless of which namespace you're consolidating into.

## Demo 4: migrating an existing ArgoCD instance to a new namespace on the same managed cluster

Scenario: you have a working agent-mode instance in `my-gitops` managing `cluster3`, and you
want everything — the hub's ArgoCD instance, the spoke's ArgoCD instance, the agent connection — to
live in `my-gitops-2` instead, with the exact same managed cluster(s) still targeted. This is **not**
the same as Demo 2 (independent instances for disjoint clusters) or Demo 3 (a legacy
`argoServer.argoNamespace` CR that's always resolved to a fixed namespace) — this is relocating a
*live* instance's namespace while keeping its managed-cluster set unchanged.

**The ordering is not optional**: `my-gitops`'s `GitOpsCluster` must stop targeting
`cluster3` *before* `my-gitops-2`'s `GitOpsCluster` starts targeting it. Overlap — even
briefly — collides with the per-managed-cluster `ManagedClusterAddOn`/`AddOnDeploymentConfig`
singleton from Demo 2's hard rule: two live `GitOpsCluster`s fighting over the same
`ManagedClusterAddOn` strip each other's config in a flapping loop.

### Step 1: stop `my-gitops` from targeting `cluster3` — and confirm it actually did

**Deleting the `GitOpsCluster` CR by itself does NOT stop enforcement — this is a common mistake.**
`GitOpsCluster` has no finalizer, and the generated `Policy`/`PlacementBinding` are deliberately
created with no `ownerReferences` back to it (`argocd_policy.go`'s own comments: *"No ownerReferences
- Policy resources are intentionally NOT cleaned up when GitOpsCluster is deleted. They must be
manually deleted by the user."*). So deleting the CR alone is a pure bookkeeping no-op: the `Policy`
survives with `remediationAction: enforce` still active, and keeps actively re-asserting the old
`ArgoCD` CR and RBAC on `cluster3` regardless of whether the `GitOpsCluster` CR that originally
generated it still exists.

Two options, depending on whether `my-gitops`'s `GitOpsCluster` manages *other* clusters you want to
keep running:

- **Retiring `my-gitops` entirely** (it only ever managed `cluster3`): delete the `Policy` and
  `PlacementBinding` **first** — that's what actually stops enforcement — then the CR itself for
  cleanliness:
  ```bash
  kubectl get policy,placementbinding -n my-gitops   # confirm exact names first
  kubectl delete policy mc-gitops-agent-argocd-policy -n my-gitops
  kubectl delete placementbinding mc-gitops-agent-argocd-policy-binding -n my-gitops
  kubectl delete gitopscluster mc-gitops-agent -n my-gitops
  ```
  **Note**: deleting the `Policy` stops enforcement, but it will **not** delete the `ArgoCD` CR
  already deployed on `cluster3` — the `ConfigurationPolicy`'s `pruneObjectBehavior: None` deliberately
  orphans it instead of pruning it. See step 4 below for cleaning up that orphaned `ArgoCD` CR.
- **`my-gitops` also manages other clusters you want to keep**: narrow its `Placement` to drop
  `cluster3` instead. Unlike deleting the CR, this genuinely works on its own — the `Policy`/
  `PlacementBinding` stay bound to the same `Placement`, so the policy-propagator recomputes its
  decision and simply stops replicating the (otherwise-unchanged) `Policy` to `cluster3`'s namespace,
  while it keeps being enforced for every other cluster the `Placement` still selects:
  ```bash
  kubectl patch placement agent-placement -n my-gitops --type=json -p '[
    {"op": "replace", "path": "/spec/predicates/0/requiredClusterSelector/labelSelector/matchExpressions/0/values",
     "value": []}
  ]'
  # or edit the matchExpressions values list by hand to remove cluster3 specifically
  ```

Confirm it actually stopped before moving on — reconciles are watch-driven with a periodic safety net
up to ~5 minutes, so don't assume it's instant:

```bash
# Option A: Policy/PlacementBinding should both be gone
kubectl get policy,placementbinding -n my-gitops

# Option B: the replicated copy of the Policy in cluster3's own namespace on the hub should
# disappear once the policy-propagator recomputes the (now-narrower) Placement decision
kubectl get policy -n cluster3 -l policy.open-cluster-management.io/root-policy=my-gitops.mc-gitops-agent-argocd-policy
```

### Step 2: create the new instance in `my-gitops-2` — this is just Demo 1

Run Demo 1 end-to-end in `my-gitops-2`, with the `Placement` pointed at the **same**
`cluster3` that `my-gitops` used to manage (now vacated). There is nothing special about
"previously managed by another namespace" from the controller's point of view — `my-gitops-2`'s
`EnsureManagedClusterAddon` reconcile runs its normal add-missing/remove-unexpected logic against
`cluster3`'s `ManagedClusterAddOn` regardless of what was there before, and correctly
overwrites the stale `AddOnTemplate` reference with its own, **as long as `my-gitops` has genuinely
stopped touching it first** (step 1). No extra manual step is needed to "hand off" the
`ManagedClusterAddOn` — `my-gitops-2`'s own reconcile does it.

### Step 3: verify the switch completed

Same checks as Demo 1 step 5, with the one migration-specific thing to confirm — the
`AddOnDeploymentConfig` and the spoke's `gitops-addon` pod both now say `my-gitops-2`, not
`my-gitops`:

```bash
kubectl get addondeploymentconfig -n cluster3 gitops-addon-config -o yaml | grep -A1 ARGOCD_NAMESPACE
# expect: value: my-gitops-2

KUBECONFIG=<spoke-kubeconfig> oc get pod -n open-cluster-management-agent-addon -l app=gitops-addon \
  -o jsonpath='{.items[0].spec.containers[0].env[?(@.name=="ARGOCD_NAMESPACE")].value}'
# expect: my-gitops-2
```

If the addon pod is still showing `my-gitops`, it just hasn't picked up the `AddOnDeploymentConfig`
change yet — delete it to force an immediate restart rather than waiting out the reconcile:

```bash
KUBECONFIG=<spoke-kubeconfig> oc delete pod -n open-cluster-management-agent-addon -l app=gitops-addon
```

**If the agent pod now fails to connect to the principal with `tls: certificate required`**, this is
a CA mismatch, not a connectivity problem: the agent's client cert is signed by `my-gitops`'s old CA,
but the principal now trusts `my-gitops-2`'s independently-generated one (`EnsureArgoCDAgentCASecret`
scopes the CA per namespace — see "How the namespace is chosen" above). The underlying CSR signer
only rotates this cert near its natural expiry (~80% of its lifetime, often hours after the
migration), so it doesn't notice the CA changed on its own. `gitopsaddon/secret_controller.go`
self-heals this automatically — it compares the client cert's issuer against the current
`argocd-agent-ca` in the target namespace, and deletes the stale cert to force immediate reissuance
if they don't match — so this should resolve itself within the controller's normal resync (a few
minutes). If you're not running a build with that fix yet, force it manually:

```bash
KUBECONFIG=<spoke-kubeconfig> oc delete secret -n open-cluster-management-agent-addon gitops-addon-open-cluster-management.io-argocd-agent-addon-client-cert
```

### Step 4: clean up the now-orphaned `my-gitops`

Step 1 already removed the `Policy`/`PlacementBinding` (Option A) or stopped them from being
replicated to `cluster3` (Option B) — but **nothing in either path ever tears down what was already
installed on the spoke itself.** That's the identical gap documented in Demo 2's "Gap: narrowing a
Placement leaves an orphaned instance behind," just reached via a full migration instead of a partial
narrowing. Clean up the remaining hub-side bookkeeping and the spoke's leftover install; **never
delete the `ManagedClusterAddOn`** to do this — it's now serving `my-gitops-2`, and its pre-delete
hook would wipe out `my-gitops-2` and the shared operator along with it.

On the **hub**, in the old `GitOpsCluster`'s own namespace (if you followed Option A, `Policy`/
`PlacementBinding`/`GitOpsCluster` are already gone from step 1 — the commands below are then just
for `Placement`/`ManagedClusterSetBinding`; list first either way to confirm what's actually left):

```bash
kubectl get policy,placementbinding,placement,managedclustersetbinding,gitopscluster -n my-gitops
kubectl delete placement agent-placement -n my-gitops
kubectl delete managedclustersetbinding global -n my-gitops
kubectl delete gitopscluster mc-gitops-agent -n my-gitops   # no-op if already deleted in step 1
kubectl delete argocd -n my-gitops -l apps.open-cluster-management.io/gitopsaddon=true   # optional: retires the hub's own ArgoCD instance, not required for the migration
# only if nothing else uses this namespace on the hub:
kubectl delete namespace my-gitops
```

On the **spoke** (`cluster3`), the same recipe as Demo 2's "Gap" section:

```bash
KUBECONFIG=<spoke-kubeconfig> oc delete argocd -n my-gitops -l apps.open-cluster-management.io/gitopsaddon=true
KUBECONFIG=<spoke-kubeconfig> oc get argocd -n my-gitops -w   # wait for the finalizer to clear
KUBECONFIG=<spoke-kubeconfig> oc delete namespace my-gitops

# Confirm subjects[].namespace really says my-gitops (not my-gitops-2) before deleting —
# both instances likely reuse the same ArgoCD CR name:
KUBECONFIG=<spoke-kubeconfig> oc get clusterrolebinding acm-openshift-gitops-cluster-admin acm-openshift-gitops-argocd-agent-cluster-reader -o yaml
KUBECONFIG=<spoke-kubeconfig> oc delete clusterrolebinding acm-openshift-gitops-cluster-admin acm-openshift-gitops-argocd-agent-cluster-reader
```

## Common mistakes

- **Using a different namespace name on hub vs. spoke.** Unsupported — nothing detects or reconciles
  this; symptoms look like a stuck/partial install (operator up, but Policy never finds the ArgoCD CR
  it expects, or the agent never finds the CA secret) rather than a clear error.
- **Setting `spec.argoServer.argoNamespace` on a new `GitOpsCluster` expecting it to pick a custom
  namespace.** For any CR created with this (or a later) controller version, the field is reserved
  for future use and has no effect — the only thing that matters is the namespace the `GitOpsCluster`
  CR itself is created in. This does NOT apply to a `GitOpsCluster` that was already reconciled by a
  pre-upgrade controller version: those are permanently grandfathered to keep honoring this field —
  see "Demo 3: upgrading a pre-existing cross-namespace `GitOpsCluster`" above for the
  `legacy-argo-namespace` annotation that controls which behavior applies to a given CR.
- **Setting `spec.argoServer.argoNamespace` to something other than the `GitOpsCluster` CR's own
  `metadata.namespace`, expecting it to matter.** It won't fail — the field is optional and purely
  informational for a non-legacy CR — but a stale/mismatched value sitting there can mislead whoever
  reads the CR later. Omit it, or set it to the same value as `metadata.namespace`, for clarity.
- **Creating the hub ArgoCD CR in a namespace different from where the `GitOpsCluster` CR lives.**
  The hub-side Policy/cert/cluster-secret machinery targets `GetEffectiveArgoNamespace`, i.e. the
  `GitOpsCluster` CR's own namespace — if that doesn't match where you actually installed ArgoCD on
  the hub, the hub side breaks the same way a mismatched spoke namespace does.
- **Forgetting the OLM/operator-only namespace is separate and still fixed.** On OCP spokes, the
  *operator* namespace (`openshift-gitops-operator`, where the Subscription/CSV/operator Deployment
  live) is unaffected by this — only the namespace the **ArgoCD CR itself** lives in changes. Don't
  expect `my-gitops` to show the operator pod; look in `openshift-gitops-operator` for that, and
  `my-gitops` for the ArgoCD CR, application-controller, redis, repo-server, and (once created) the
  agent pod.
