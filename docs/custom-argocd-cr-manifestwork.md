# Custom ArgoCD CR Delivery via ManifestWork (`spec.gitopsAddon.argoCDCRManifestWork`)

## 1. Feature Overview

### The default behavior

By default, when `gitopsAddon.enabled: true`, the hub controller delivers the `ArgoCD` CR to every
managed cluster selected by the `GitOpsCluster`'s `Placement` by wrapping an **auto-generated**
default `ArgoCD` CR in a `Policy` (`<gitOpsCluster.Name>-argocd-policy`), enforced via the
governance-policy-framework. This is still the default, and nothing about it changes unless you
opt in to the feature described here.

### What this feature adds

`spec.gitopsAddon.argoCDCRManifestWork` lets you supply your **own** `ArgoCD` CR (and, optionally,
other manifests alongside it) instead of the auto-generated default. When set, the controller skips
the `Policy` path entirely and instead wraps your manifests in a `ManifestWork`, delivered directly
to every managed cluster the `Placement` selects (namespace = managed cluster name, one
`ManifestWork` per cluster). Use this when you need control the default-generated CR doesn't give
you — e.g. a non-default `resourceExclusions`, a custom `AppProject` bundled alongside it, or any
other `ArgoCD` spec field the Policy generator doesn't expose.

Key behaviors to know before you start:

- **Requires `apps.open-cluster-management.io/skip-argocd-policy: "true"` on the `GitOpsCluster`.**
  The controller refuses to deliver the `ManifestWork` unless this annotation is present and set to
  `"true"` — it's the explicit, visible acknowledgment that Policy-based delivery is intentionally
  turned off for this `GitOpsCluster`, on the object itself rather than buried in which spec field
  happens to be set. Missing or any other value fails with
  `ArgoCDCRManifestWorkFailed` immediately, before the controller even checks for an existing Policy
  — see [Troubleshooting](#4-troubleshooting).
- **Mutually exclusive with the Policy, and enforced — set the annotation and the field before
  deleting the Policy, not after.** The controller refuses to switch to ManifestWork-based delivery
  while a Policy already exists for the same `GitOpsCluster`, surfacing as an expected, transient
  `ArgoCDCRManifestWorkFailed` condition — see [Troubleshooting](#4-troubleshooting) and
  [Prerequisites](#2-prerequisites) for the exact order. Deleting the Policy *before* setting
  `argoCDCRManifestWork` races the controller's own reconcile loop: if a reconcile runs against the
  still-unset field before you set it, `CreateArgoCDPolicy` simply recreates the Policy (and
  `PlacementBinding`) you just deleted, and you're back where you started.
- **At least one manifest must be an `ArgoCD` CR** (`apiVersion: argoproj.io/v1beta1, kind: ArgoCD`).
  Extra manifests (e.g. a `Namespace`) are allowed and delivered unmodified.
- **The `ArgoCD` CR's namespace is always forced to match the `GitOpsCluster`'s effective ArgoCD
  namespace** (`GetEffectiveArgoNamespace`), regardless of what `metadata.namespace` you write in
  the manifest. For a `GitOpsCluster` created on this controller version, that's simply the
  `GitOpsCluster` CR's own namespace. The one exception: a `GitOpsCluster` that already existed
  before this controller version gets stamped `legacy-argo-namespace: "true"` on upgrade
  (`ensureLegacyArgoNamespaceStamp`), and for that CR, a nonempty `spec.argoServer.argoNamespace` is
  honored instead — so an upgrade never silently moves an already-working ArgoCD instance. Hub and
  spoke must use the identical (effective) namespace — it's the same namespace the agent's TLS
  secrets (`argocd-agent-ca`, `argocd-agent-client-tls`) are delivered to by other paths
  (`PropagateHubCA`, `CreateAddOnDeploymentConfig`'s `ARGOCD_NAMESPACE`); an `ArgoCD` CR living
  anywhere else would never find them. This is silent — no error, no status condition — so don't
  rely on a different value surviving; set the manifest's namespace to match the effective namespace
  (or omit it) for clarity.
- **Agent server endpoint and mode are auto-injected, agent image is not.** If your `ArgoCD` CR
  manifest already has a `spec.argoCDAgent.agent` block but leaves `client.principalServerAddress`/
  `principalServerPort`/`mode` empty, the controller fills each of them in independently (any one you
  do set is preserved) from the `GitOpsCluster`'s own agent config — `serverAddress`/`serverPort`
  (auto-discovered) and `mode` (`spec.gitopsAddon.argoCDAgent.mode`, defaulting to `"managed"`) — the
  same values the default Policy-generated CR uses (see `generateArgoCDSpec`). It deliberately does
  **not** inject `spec.argoCDAgent.agent.image`: leave that field unset and the GitOps operator picks
  the correct, already-per-cluster-mirrored image on its own (see AGENT.md → "Agent Version Drift
  Heal"), identically to the default Policy path.
- **No field-level reconciliation.** Unlike the Policy (which gets drift-corrected agent fields on
  every reconcile — see `reconcileArgoCDPolicyAgentSpec`), your manifests are delivered as given.
  If you edit the `GitOpsCluster`'s `argoCDCRManifestWork.manifests`, the `ManifestWork` is updated
  to match; nothing else changes it behind your back.
- **Switching back to the default is a clean transition, provided you also clear the annotation.**
  Removing `argoCDCRManifestWork` causes the controller to delete every `ManifestWork` it created for
  this `GitOpsCluster` and resume Policy-based delivery automatically — but only if
  `skip-argocd-policy` is also removed (or set to something other than `"true"`); otherwise
  `CreateArgoCDPolicy` honors that annotation exactly as it always does and skips recreating the
  Policy, exactly as if you had used `skip-argocd-policy` to intentionally disable the Policy outside
  this feature. See [Use case 3](#use-case-3-switch-back-to-the-default-policy-based-delivery).
- **Deleting the `GitOpsCluster` does NOT delete these `ManifestWork`s.** `GitOpsCluster` deletion
  has no finalizer, so the controller never gets a chance to run `CleanupArgoCDCRManifestWorks`, and
  the `ManifestWork`s carry no owner reference for garbage collection to act on either. Tearing down
  a `GitOpsCluster` that used this feature requires an extra manual step: delete every
  `ManifestWork` it created (one per managed cluster namespace), selecting them by the
  `apps.open-cluster-management.io/gitopscluster-namespace`/`-name` labels
  `DeliverArgoCDCRManifestWork` stamps on each one — see AGENT.md → "Cleanup (Manual Deletion
  Order)", step 4, for the exact `kubectl delete manifestwork -A -l ...` command.

---

## 2. Prerequisites

This feature only changes **how the `ArgoCD` CR is delivered** — everything else about setting up a
`GitOpsCluster` is unchanged. Before following the steps below, make sure you already have:

- A `Placement` (and, if namespaced outside `global`, a `ManagedClusterSetBinding`) selecting the
  managed cluster(s) you want to target.
- If you're using agent mode, the hub's own `ArgoCD` instance already running as the argocd-agent
  principal, with its RBAC grants and `default` `AppProject` patched — see [Use case
  1](#use-case-1-custom-argocd-cr-for-agent-pull-model)'s Step 1. This feature doesn't change that
  requirement.
- **No pre-existing `ArgoCD` Policy by the time `argoCDCRManifestWork` actually switches delivery
  over — but don't delete it before setting the field.** If you're converting an existing
  Policy-based `GitOpsCluster` to use `argoCDCRManifestWork`, the order matters:
  1. Set `argoCDCRManifestWork` **and** the
     `apps.open-cluster-management.io/skip-argocd-policy: "true"` annotation on the `GitOpsCluster`
     together, while its Policy still exists, and let the controller report the expected
     `ArgoCDCRManifestWorkFailed` "already exists" condition — see
     [Troubleshooting](#4-troubleshooting). This is harmless; it's just the controller refusing to
     switch over while the Policy is still there.
  2. Only *then* delete the Policy and its `PlacementBinding`.

  Deleting the Policy first, before the field is set, races the controller's own reconcile loop: a
  reconcile that lands in between, while `argoCDCRManifestWork` is still unset, takes the
  Policy-creation branch (`CreateArgoCDPolicy`) and recreates the Policy you just deleted. Once
  `argoCDCRManifestWork` is set, that branch never runs for this `GitOpsCluster` again, so nothing
  can bring the Policy back — which is why setting the field first makes step 2 safe.

---

## 3. Step-by-Step Walkthrough

### Use case 1: Custom ArgoCD CR for Agent Pull Model

**Step 1 — Hub-side agent principal setup (one-time, before any of this).** The hub's own `ArgoCD`
instance (`openshift-gitops`) must already be running as the argocd-agent **principal** before any
spoke agent can connect to it, and its own `default` `AppProject` must allow the destinations it will
later propagate `Application`s to:

```bash
kubectl patch argocd openshift-gitops -n openshift-gitops --type=merge -p '{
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

kubectl create clusterrolebinding openshift-gitops-argocd-agent-principal-reader \
  --clusterrole=view \
  --serviceaccount=openshift-gitops:openshift-gitops-agent-principal

kubectl create rolebinding openshift-gitops-argocd-agent-principal-writer \
  --clusterrole=edit \
  --serviceaccount=openshift-gitops:openshift-gitops-agent-principal \
  -n openshift-gitops

kubectl patch appproject default -n openshift-gitops --type=merge -p '{
  "spec": {
    "destinations": [{"name":"*","namespace":"*","server":"*"}],
    "clusterResourceWhitelist": [{"group":"*","kind":"*"}],
    "sourceNamespaces": ["*"],
    "sourceRepos": ["*"]
  }
}'
```

Without the `view`/`edit` grants above, the principal pod `FATAL`s on startup trying to read/write its
own `Application`/`Cluster` objects — the same failure mode
[`docs/custom-argocd-namespace-agent-mode.md`](custom-argocd-namespace-agent-mode.md) describes for a
custom namespace, confirmed here to also apply in the default `openshift-gitops` namespace.

**Step 2 — Create the `GitOpsCluster` with the argocd-agent enabled and `argoCDCRManifestWork` set:**

```yaml
apiVersion: apps.open-cluster-management.io/v1beta1
kind: GitOpsCluster
metadata:
  name: custom-cr-agent-demo
  namespace: openshift-gitops
  annotations:
    apps.open-cluster-management.io/skip-argocd-policy: "true"  # required whenever argoCDCRManifestWork is set
spec:
  argoServer:
    cluster: local-cluster
    argoNamespace: openshift-gitops
  placementRef:
    kind: Placement
    apiVersion: cluster.open-cluster-management.io/v1beta1
    name: agent-placement        # must exclude local-cluster
  gitopsAddon:
    enabled: true
    argoCDAgent:
      enabled: true
      mode: managed
      # serverAddress/serverPort intentionally omitted here - the controller discovers them
      # automatically (DiscoverServerAddressAndPort) before this manifest is ever delivered.
    argoCDCRManifestWork:
      manifests:
        - apiVersion: argoproj.io/v1beta1
          kind: ArgoCD
          metadata:
            name: acm-openshift-gitops
            namespace: openshift-gitops
            labels:
              apps.open-cluster-management.io/gitopsaddon: "true"
          spec:
            server:
              enabled: false
            sourceNamespaces:
              - '*'
            argoCDAgent:
              agent:
                enabled: true
                allowedNamespaces:
                  - '*'
                client: {}    # principalServerAddress/principalServerPort/mode auto-injected here
                destinationBasedMapping:
                  enabled: true
                tls:
                  secretName: argocd-agent-client-tls
                  rootCASecretName: argocd-agent-ca
        - apiVersion: rbac.authorization.k8s.io/v1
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
              namespace: openshift-gitops
        - apiVersion: rbac.authorization.k8s.io/v1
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
              namespace: openshift-gitops
```

```bash
kubectl apply -f custom-cr-agent-demo.yaml
```

The two `ClusterRoleBinding`s are not optional extras — without
`acm-openshift-gitops-cluster-admin`, the spoke's application-controller can't sync `Application`s
that create resources outside its own namespace; without
`acm-openshift-gitops-argocd-agent-cluster-reader`, the spoke agent's `destinationBasedMapping`
background informers crash on startup. Neither is specific to agent mode or to this being a
non-default namespace — see [Use case 2](#use-case-2-custom-argocd-cr-for-basic-pull-model) for the
same application-controller grant in the basic pull model, which has no agent and so doesn't need the
second binding.

**Step 3 — Confirm the `ManifestWork` was created, one per selected managed cluster:**

```bash
kubectl get manifestwork -n <managed-cluster-name> | grep argocd-cr
# NAME                                              AGE
# argocd-cr-openshift-gitops-custom-cr-agent-demo    10s
```

**Step 4 — Confirm the auto-injection actually happened:**

```bash
kubectl get manifestwork argocd-cr-openshift-gitops-custom-cr-agent-demo \
  -n <managed-cluster-name> -o jsonpath='{.spec.workload.manifests[0]}' | \
  python3 -c "import json,sys; print(json.dumps(json.load(sys.stdin)['spec']['argoCDAgent']['agent']['client'], indent=2))"
# {
#   "principalServerAddress": "<discovered-address>",
#   "principalServerPort": "<discovered-port>",
#   "mode": "managed"
# }
```

Note what's absent: there is no `image` field here anywhere — the operator resolves it on its own
from `ARGOCD_AGENT_IMAGE` (see Feature Overview above).

**Step 5 — Confirm it landed on the spoke and the GitOpsCluster status:**

```bash
kubectl --kubeconfig <spoke-kubeconfig> get argocd -n openshift-gitops

kubectl get gitopscluster custom-cr-agent-demo -n openshift-gitops \
  -o jsonpath='{range .status.conditions[*]}{.type}{"="}{.status}{" ("}{.reason}{")"}{"\n"}{end}'
# ...
# ArgoCDCRManifestWorkReady=True (Success)
# ArgoCDPolicyReady=True (NotRequired)
# ...
```

**Step 6 — Verify the agent pull model actually works end-to-end, with an `ApplicationSet`:**

```yaml
apiVersion: argoproj.io/v1alpha1
kind: ApplicationSet
metadata:
  name: helloworld
  namespace: openshift-gitops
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
      name: '{{name}}-helloworld'
    spec:
      project: default
      source:
        repoURL: https://github.com/open-cluster-management/application-samples.git
        targetRevision: HEAD
        path: helloworld
      destination:
        name: '{{name}}'
        namespace: helloworld
      syncPolicy:
        automated:
          prune: true
          selfHeal: true
        syncOptions:
          - CreateNamespace=true
```

```bash
kubectl apply -f helloworld-appset.yaml

kubectl --kubeconfig <spoke-kubeconfig> get application -n openshift-gitops
# <cluster-name>-helloworld   ...   Synced   Healthy

kubectl --kubeconfig <spoke-kubeconfig> get deployment -n helloworld
```

This `ApplicationSet` uses the standard `clusterDecisionResource` generator against the same
`agent-placement` `Placement` already selecting this demo's managed clusters — the principal
dispatches each generated `Application` to the matching cluster's agent, which reconciles it locally
using the RBAC granted in Step 2.

### Use case 2: Custom ArgoCD CR for Basic Pull Model

`argoCDCRManifestWork` isn't agent-specific — it works the same way for the basic pull model's
plain `ArgoCD` instance. Because there's no `Policy` here to fall back on for anything, this example
also shows bundling two extra manifests alongside the `ArgoCD` CR: the **default `AppProject`**, and
a **`ClusterRoleBinding`** granting the ArgoCD application-controller ServiceAccount `cluster-admin`.

The default `AppProject` is worth calling out specifically: in non-agent mode (and in agent
`autonomous` mode), the default Policy path always bundles one automatically (see
`generateArgoCDPolicyYaml`'s `AppProject` object-template) — `argoCDCRManifestWork` does not, so
you must include it yourself if your `Application`s rely on the `default` `AppProject` existing.

The `ClusterRoleBinding` is a different kind of gap. The ArgoCD operator's
default `ClusterRole` for `<name>-argocd-application-controller` only grants full access inside its
own namespace (`openshift-gitops` here); everywhere else it's read-only. Any `Application` whose
destination is a different namespace, hits `forbidden` errors on sync
and exhausts ArgoCD's retry budget without this grant. With Policy-based delivery you'd add it by
hand-editing the generated Policy after the fact (same pattern as the agent-mode RBAC patch in
[`docs/custom-argocd-namespace-agent-mode.md`](custom-argocd-namespace-agent-mode.md)); with
`argoCDCRManifestWork` there's no Policy to hand-edit, so bundle the `ClusterRoleBinding` directly in
`manifests` instead — this isn't optional just because you're using ManifestWork, it's a requirement
either path has, made explicit here because there's no Policy to quietly absorb it. The manifests
below are the exact equivalent of what the Policy path would have generated, plus this RBAC grant:

**Step 1 — Create the `GitOpsCluster` with the gitops addon enabled (no argocd-agent) and
`argoCDCRManifestWork` set:**

```yaml
apiVersion: apps.open-cluster-management.io/v1beta1
kind: GitOpsCluster
metadata:
  name: custom-cr-basic-demo
  namespace: openshift-gitops
  annotations:
    apps.open-cluster-management.io/skip-argocd-policy: "true"  # required whenever argoCDCRManifestWork is set
spec:
  argoServer:
    cluster: local-cluster
    argoNamespace: openshift-gitops
  placementRef:
    kind: Placement
    apiVersion: cluster.open-cluster-management.io/v1beta1
    name: pull-model-placement
  gitopsAddon:
    enabled: true
    # argoCDAgent omitted entirely - plain, non-agent ArgoCD instance.
    argoCDCRManifestWork:
      manifests:
        - apiVersion: argoproj.io/v1beta1
          kind: ArgoCD
          metadata:
            name: acm-openshift-gitops
            namespace: openshift-gitops
            labels:
              apps.open-cluster-management.io/gitopsaddon: "true"
          spec:
            server:
              enabled: false
            sourceNamespaces:
              - '*'
        - apiVersion: argoproj.io/v1alpha1
          kind: AppProject
          metadata:
            name: default
            namespace: openshift-gitops
          spec:
            clusterResourceWhitelist:
              - group: '*'
                kind: '*'
            destinations:
              - namespace: '*'
                server: '*'
            sourceRepos:
              - '*'
        - apiVersion: rbac.authorization.k8s.io/v1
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
              namespace: openshift-gitops
```

```bash
kubectl apply -f custom-cr-basic-demo.yaml
kubectl get manifestwork -n <managed-cluster-name> | grep argocd-cr
```

Because there's no `spec.argoCDAgent.agent` block in the `ArgoCD` CR manifest, server-endpoint
injection is skipped entirely. The `ArgoCD` CR's namespace is still forced to match the
`GitOpsCluster`'s effective ArgoCD namespace, as always (see "Key behaviors" above for the legacy
`spec.argoServer.argoNamespace` exception); the `AppProject` and `ClusterRoleBinding` manifests are
delivered byte-for-byte as written (namespace enforcement only ever applies to the `ArgoCD` CR
itself — a cluster-scoped `ClusterRoleBinding` has no namespace to enforce in the first place).

**Verify the basic pull model actually works end-to-end, with an `ApplicationSet`:**

```yaml
apiVersion: argoproj.io/v1alpha1
kind: ApplicationSet
metadata:
  name: helloworld
  namespace: openshift-gitops
spec:
  generators:
    - clusterDecisionResource:
        configMapRef: acm-placement
        labelSelector:
          matchLabels:
            cluster.open-cluster-management.io/placement: pull-model-placement
        requeueAfterSeconds: 30
  template:
    metadata:
      name: '{{name}}-helloworld'
      labels:
        apps.open-cluster-management.io/pull-to-ocm-managed-cluster: "true"
      annotations:
        argocd.argoproj.io/skip-reconcile: "true"
        apps.open-cluster-management.io/ocm-managed-cluster: '{{name}}'
        apps.open-cluster-management.io/ocm-managed-cluster-app-namespace: openshift-gitops
    spec:
      project: default
      source:
        repoURL: https://github.com/open-cluster-management/application-samples.git
        targetRevision: HEAD
        path: helloworld
      destination:
        server: https://kubernetes.default.svc
        namespace: helloworld
      syncPolicy:
        automated:
          prune: true
          selfHeal: true
        syncOptions:
          - CreateNamespace=true
```

```bash
kubectl apply -f helloworld-appset.yaml

kubectl --kubeconfig <spoke-kubeconfig> get application -n openshift-gitops
# <cluster-name>-helloworld   ...   Synced   Healthy

kubectl --kubeconfig <spoke-kubeconfig> get deployment -n helloworld
```

Unlike [Use case 1](#use-case-1-custom-argocd-cr-for-agent-pull-model)'s `ApplicationSet`, this
template's `destination.server` stays the hub's own `https://kubernetes.default.svc` — the
`apps.open-cluster-management.io/pull-to-ocm-managed-cluster` label and
`apps.open-cluster-management.io/ocm-managed-cluster`/`-app-namespace` annotations are what tell the
basic pull model's `propagation-controller/application` to wrap the generated `Application` in a
`ManifestWork` and deliver it to the target spoke instead, where the `ArgoCD` CR created by
[Step 1](#use-case-2-custom-argocd-cr-for-basic-pull-model) reconciles it locally. `argocd.argoproj.io/skip-reconcile: "true"`
keeps the hub's own `ArgoCD` instance from also trying to reconcile the same `Application` object it
just created.

### Use case 3: Switch back to the default Policy-based delivery

**Step 1 — Remove `argoCDCRManifestWork` and the `skip-argocd-policy` annotation:**

```bash
kubectl patch gitopscluster custom-cr-agent-demo -n openshift-gitops --type=json \
  -p='[{"op":"remove","path":"/spec/gitopsAddon/argoCDCRManifestWork"},
       {"op":"remove","path":"/metadata/annotations/apps.open-cluster-management.io~1skip-argocd-policy"}]'
```

Removing only the spec field and leaving the annotation set to `"true"` does **not** fall back to
Policy-based delivery — `CreateArgoCDPolicy` honors `skip-argocd-policy` exactly as it always does,
regardless of why it was set, and skips creating the Policy (`ErrArgoCDPolicySkipped`). Both must be
removed together.

On the next reconcile:

- Every `ManifestWork` this `GitOpsCluster` created (`CleanupArgoCDCRManifestWorks`) is deleted.
- `CreateArgoCDPolicy` creates the default Policy, exactly as if `argoCDCRManifestWork` had never
  been set.

```bash
# the custom ManifestWork(s) are gone
kubectl get manifestwork -n <managed-cluster-name> | grep argocd-cr
# (no output)

# the default Policy now exists
kubectl get policy custom-cr-agent-demo-argocd-policy -n openshift-gitops
```

**Step 2 — Re-add the RBAC the `ManifestWork` used to carry.** Deleting the `ManifestWork` in Step 1
deletes everything it owned on each spoke, including the two `ClusterRoleBinding`s from [Use case
1](#use-case-1-custom-argocd-cr-for-agent-pull-model)'s manifest list
(`acm-openshift-gitops-cluster-admin`, `acm-openshift-gitops-argocd-agent-cluster-reader`). The
default Policy that replaces it doesn't bring them back — `generateArgoCDPolicyYaml` never emits a
`ClusterRoleBinding`, under any mode (see [Use case
2](#use-case-2-custom-argocd-cr-for-basic-pull-model)). Without them the application-controller can't
sync `Application`s outside its own namespace, and the agent's `destinationBasedMapping` informers
crash on startup — hand-edit the newly created Policy to append the same two grants back, same
pattern as `docs/custom-argocd-namespace-agent-mode.md`'s agent-mode RBAC patch:

```bash
kubectl edit policy custom-cr-agent-demo-argocd-policy -n openshift-gitops
```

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
                  namespace: openshift-gitops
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
                  namespace: openshift-gitops
```

Append this `objectDefinition` to the Policy's existing `spec.policy-templates` list, alongside the
`ConfigurationPolicy` that already deploys the `ArgoCD` CR itself — don't replace it.

**This is not a free round trip — switching back to ManifestWork-based delivery now requires a
manual step.** Once the default Policy exists (as above), re-adding `argoCDCRManifestWork` to the
same `GitOpsCluster` fails with the same `argoCDPolicyExists` check described in
[Troubleshooting](#4-troubleshooting):

```yaml
apiVersion: apps.open-cluster-management.io/v1beta1
kind: GitOpsCluster
metadata:
  name: custom-cr-agent-demo
  namespace: openshift-gitops
  annotations:
    apps.open-cluster-management.io/skip-argocd-policy: "true"
spec:
  argoServer:
    cluster: local-cluster
    argoNamespace: openshift-gitops
  placementRef:
    kind: Placement
    apiVersion: cluster.open-cluster-management.io/v1beta1
    name: agent-placement
  gitopsAddon:
    enabled: true
    argoCDAgent:
      enabled: true
      mode: managed
    argoCDCRManifestWork:
      manifests:
        - apiVersion: argoproj.io/v1beta1
          kind: ArgoCD
          metadata:
            name: acm-openshift-gitops
            namespace: openshift-gitops
            labels:
              apps.open-cluster-management.io/gitopsaddon: "true"
          spec:
            server:
              enabled: false
            sourceNamespaces:
              - '*'
            argoCDAgent:
              agent:
                enabled: true
                allowedNamespaces:
                  - '*'
                client: {}
                destinationBasedMapping:
                  enabled: true
                tls:
                  secretName: argocd-agent-client-tls
                  rootCASecretName: argocd-agent-ca
```

```bash
kubectl apply -f custom-cr-agent-demo.yaml

kubectl get gitopscluster custom-cr-agent-demo -n openshift-gitops \
  -o jsonpath='{.status.conditions[?(@.type=="ArgoCDCRManifestWorkReady")]}'
# {"reason":"ArgoCDCRManifestWorkFailed", ... ,"message":"Failed to deliver the custom ArgoCD CR
# ManifestWork to one or more managed clusters: ArgoCD Policy
# openshift-gitops/custom-cr-agent-demo-argocd-policy already exists for this GitOpsCluster;
# delete it manually before enabling argoCDCRManifestWork so the two ArgoCD CR delivery
# mechanisms never coexist ..." ,"status":"False"}
```

You must delete the Policy and its `PlacementBinding` manually (same commands as
[Troubleshooting](#4-troubleshooting)) before the controller will deliver the `ManifestWork` again:

```bash
kubectl delete policy custom-cr-agent-demo-argocd-policy -n openshift-gitops
kubectl delete placementbinding custom-cr-agent-demo-argocd-policy-binding -n openshift-gitops
```

### Use case 4: Deliver the ArgoCD CR to a custom namespace (not `openshift-gitops`)

This feature does not add a namespace field of its own — it follows the same rule as the default
Policy path: **the ArgoCD/argocd-agent namespace is always the `GitOpsCluster`'s effective ArgoCD
namespace** (`GetEffectiveArgoNamespace`), end-to-end, on both hub and spoke. For a newly created
`GitOpsCluster` (what this use case walks through), that effective namespace is simply the
`GitOpsCluster` CR's own namespace — there's nothing to configure beyond creating the `GitOpsCluster`
CR itself (and the `Placement`/`ManagedClusterSetBinding` it references) in the namespace you want.
(A `GitOpsCluster` stamped `legacy-argo-namespace: "true"` on upgrade is the one exception — see "Key
behaviors" above — but that doesn't apply here since this use case starts from a new CR.)
`argoCDCRManifestWork`'s `ArgoCD` CR manifest is delivered into that exact effective namespace
regardless of what you write in its own `metadata.namespace` (see "Key behaviors" above —
`enforceArgoCDCRNamespace` silently overrides it). This example uses `my-gitops` as the custom
namespace everywhere, substituting for `openshift-gitops` in [Use case 1](#use-case-1-custom-argocd-cr-for-agent-pull-model).

**Prerequisites — do this first.** This use case only covers the `argoCDCRManifestWork`-specific
pieces; the hub-side custom-namespace setup (installing the hub's `ArgoCD` CR as principal in
`my-gitops`, its RBAC grants, and the `my-gitops` `AppProject` patch) is identical to
[`docs/custom-argocd-namespace-agent-mode.md`](custom-argocd-namespace-agent-mode.md) → "Demo 1:
agent mode in a custom namespace," steps 0–2. Complete those first, substituting `my-gitops`
throughout, before continuing below.

That doc's Demo 1 also has a **step 4**, covering RBAC the spoke's agent and application-controller
need in a custom namespace — but it does it by hand-editing the *Policy* the default delivery path
generates. There's no Policy here to hand-edit, so Step 1 below bundles the same two
`ClusterRoleBinding`s directly as `argoCDCRManifestWork.manifests` instead:

- **`acm-openshift-gitops-cluster-admin`** — grants `acm-openshift-gitops-argocd-application-controller`
  `cluster-admin`. Needed once `Application`s on this managed cluster target `local-cluster`/in-cluster
  or otherwise create resources outside their own namespace (same gap as
  [Use case 2](#use-case-2-custom-argocd-cr-for-basic-pull-model)).
- **`acm-openshift-gitops-argocd-agent-cluster-reader`** — grants `acm-openshift-gitops-agent-agent`
  (the spoke agent's own ServiceAccount) the `view` ClusterRole. Without it, the agent's
  `destinationBasedMapping` background informers crash on startup with a cluster-scoped `forbidden`
  error.

Neither grant is actually specific to using a custom namespace — [Use case 1](#use-case-1-custom-argocd-cr-for-agent-pull-model)
bundles the identical two `ClusterRoleBinding`s for the default `openshift-gitops` namespace. They're
repeated here only because this use case's manifests also need the namespace substituted throughout.

Both subjects live in `my-gitops`, not `openshift-gitops` — substitute your own namespace and
instance name if either differs from this example.

**Step 1 — Create the `Placement` + `GitOpsCluster` with `argoCDCRManifestWork`, all in `my-gitops`:**

```yaml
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
                - <cluster1>   # must exclude local-cluster, see AGENT.md
---
apiVersion: apps.open-cluster-management.io/v1beta1
kind: GitOpsCluster
metadata:
  name: custom-cr-my-gitops-demo
  namespace: my-gitops          # <-- this is what drives the ArgoCD CR's namespace end-to-end
  annotations:
    apps.open-cluster-management.io/skip-argocd-policy: "true"  # required whenever argoCDCRManifestWork is set
spec:
  argoServer:
    cluster: local-cluster
    argoNamespace: my-gitops    # optional field, ignored by the controller - see custom-argocd-namespace-agent-mode.md
  placementRef:
    kind: Placement
    apiVersion: cluster.open-cluster-management.io/v1beta1
    name: agent-placement
  gitopsAddon:
    enabled: true
    argoCDAgent:
      enabled: true
      mode: managed
    argoCDCRManifestWork:
      manifests:
        - apiVersion: argoproj.io/v1beta1
          kind: ArgoCD
          metadata:
            name: acm-openshift-gitops
            namespace: my-gitops   # <-- for clarity only; enforced to match regardless of this value
            labels:
              apps.open-cluster-management.io/gitopsaddon: "true"
          spec:
            server:
              enabled: false
            sourceNamespaces:
              - '*'
            argoCDAgent:
              agent:
                enabled: true
                allowedNamespaces:
                  - '*'
                client: {}
                destinationBasedMapping:
                  enabled: true
                tls:
                  secretName: argocd-agent-client-tls
                  rootCASecretName: argocd-agent-ca
        - apiVersion: rbac.authorization.k8s.io/v1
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
              namespace: my-gitops
        - apiVersion: rbac.authorization.k8s.io/v1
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
              namespace: my-gitops
```

```bash
kubectl apply -f custom-cr-my-gitops-demo.yaml
```

**Step 2 — Confirm the `ArgoCD` CR landed in `my-gitops` on the spoke, not `openshift-gitops`:**

```bash
KUBECONFIG=<spoke-kubeconfig> kubectl get argocd -n my-gitops
# acm-openshift-gitops   ...

KUBECONFIG=<spoke-kubeconfig> kubectl get argocd -n openshift-gitops
# No resources found in openshift-gitops namespace. - nothing was ever delivered there
```

**Step 3 — Confirm the agent's TLS secrets were delivered to that same namespace.** This only works
because the namespace is forced to match — these secrets are always written to
`GetEffectiveArgoNamespace(gitOpsCluster)` by `PropagateHubCA`/the `gitops-addon`'s
`ARGOCD_NAMESPACE`, independent of anything in `argoCDCRManifestWork.manifests`:

```bash
KUBECONFIG=<spoke-kubeconfig> kubectl get secret argocd-agent-ca argocd-agent-client-tls -n my-gitops
```

**Step 4 — Confirm the two `ClusterRoleBinding`s landed, and the agent pod is actually `Running`:**

```bash
KUBECONFIG=<spoke-kubeconfig> kubectl get clusterrolebinding \
  acm-openshift-gitops-cluster-admin acm-openshift-gitops-argocd-agent-cluster-reader

KUBECONFIG=<spoke-kubeconfig> kubectl get pods -n my-gitops -l app.kubernetes.io/name=acm-openshift-gitops-agent-agent
# without acm-openshift-gitops-argocd-agent-cluster-reader, this pod CrashLoopBackOffs on the
# destinationBasedMapping startup check described above
```

**What if the manifest's own namespace doesn't match?** Try setting
`argoCDCRManifestWork.manifests[].metadata.namespace` to something other than `my-gitops` (e.g.
`wrong-ns`) and re-apply — the delivered `ManifestWork` payload still shows `my-gitops`:

```bash
kubectl get manifestwork -n <managed-cluster-name> -l \
  apps.open-cluster-management.io/gitopscluster-name=custom-cr-my-gitops-demo \
  -o jsonpath='{.items[0].spec.workload.manifests[0]}' | \
  python3 -c "import json,sys; print(json.load(sys.stdin)['metadata']['namespace'])"
# my-gitops  <-- forced; "wrong-ns" from the manifest was silently discarded
```

---

## 4. Troubleshooting

### Error: "skip-argocd-policy annotation must be set to \"true\""

```
Failed to deliver ArgoCD CR ManifestWork: apps.open-cluster-management.io/skip-argocd-policy annotation
must be set to "true" before enabling argoCDCRManifestWork, so the two ArgoCD CR delivery mechanisms
never coexist
```

`argoCDCRManifestWork` is set but the `GitOpsCluster` doesn't carry
`apps.open-cluster-management.io/skip-argocd-policy: "true"`. Add the annotation:

```bash
kubectl annotate gitopscluster custom-cr-agent-demo -n openshift-gitops \
  apps.open-cluster-management.io/skip-argocd-policy=true --overwrite
```

### Error: "ArgoCD Policy ... already exists for this GitOpsCluster"

```
Failed to deliver ArgoCD CR ManifestWork: ArgoCD Policy openshift-gitops/custom-cr-agent-demo-argocd-policy
already exists for this GitOpsCluster; delete it manually before enabling argoCDCRManifestWork so the two
ArgoCD CR delivery mechanisms never coexist
```

This fires when you add `argoCDCRManifestWork` to a `GitOpsCluster` that was previously using (or
still is using) Policy-based delivery, and its Policy hasn't been deleted yet. Seeing this is
expected and harmless **if you set `argoCDCRManifestWork` before deleting the Policy**, as
[Prerequisites](#2-prerequisites) recommends — it just means the switch hasn't happened yet. Fix: now
that the field is set, delete the Policy and its `PlacementBinding`, then let the controller
reconcile again — no restart needed. With `argoCDCRManifestWork` already set, the controller's
Policy-creation branch (`CreateArgoCDPolicy`) never runs for this `GitOpsCluster`, so nothing
recreates what you're about to delete. (If instead you deleted the Policy *before* setting the
field, a reconcile may have already recreated it — re-check with `kubectl get policy` and delete
again; then keep the field set going forward so it stays gone.)

```bash
kubectl delete policy custom-cr-agent-demo-argocd-policy -n openshift-gitops
kubectl delete placementbinding custom-cr-agent-demo-argocd-policy-binding -n openshift-gitops
```

Check status afterward:

```bash
kubectl get gitopscluster custom-cr-agent-demo -n openshift-gitops \
  -o jsonpath='{.status.conditions[?(@.type=="ArgoCDCRManifestWorkReady")]}'
```

### Error: "argoCDCRManifestWork.manifests must contain at least one ArgoCD CR"

```
GitOpsAddon spec validation failed: ArgoCDCRManifestWork validation failed: argoCDCRManifestWork.manifests
must contain at least one ArgoCD CR (apiVersion: argoproj.io/v1beta1, kind: ArgoCD)
```

Every manifest in the list must parse as valid JSON/YAML, and at least one of them must have
`apiVersion: argoproj.io/v1beta1` and `kind: ArgoCD`. Check for typos in `apiVersion`/`kind`, or a
manifest that's missing entirely.

### `ManifestWork` exists but the `ArgoCD` CR never appears on the spoke

This is a standard `ManifestWork` delivery issue, not specific to this feature — check:

```bash
kubectl get manifestwork argocd-cr-<ns>-<name> -n <managed-cluster-name> -o yaml
# look at status.conditions: Applied=True / Available=True
```

If `Applied=False`, the managed cluster's klusterlet work-agent couldn't apply the manifest (e.g.
missing RBAC, malformed manifest) — the condition's message has the underlying error. `klusterlet-work-sa`
needing `argoproj.io` permissions (`argocds`/`appprojects`/`applications`) is not something you need
to grant yourself: on non-OCP spokes, `gitopsaddon`'s embedded chart installs aggregation
`ClusterRole`s (`rbac.authorization.k8s.io/aggregate-to-admin`/`-edit`/`-view`) that give
`klusterlet-work-sa` (bound cluster-wide to `admin` by the klusterlet operator) this access
automatically — the same way
OCP spokes already get it for free from the OLM-installed operator's own CSV.

### A cluster-scoped extra manifest (e.g. a `ClusterRoleBinding`) keeps flapping between two values

Symptom: a non-`ArgoCD` manifest bundled in `argoCDCRManifestWork.manifests` - most often a
`ClusterRoleBinding` like `acm-openshift-gitops-cluster-admin` - periodically changes on the managed
cluster (e.g. its `subjects[].namespace` keeps alternating between two values), even though nothing
is editing it directly. `kubectl get <kind> <name> -o yaml` shows **more than one**
`ownerReferences` entry of `kind: AppliedManifestWork`:

```yaml
ownerReferences:
- apiVersion: work.open-cluster-management.io/v1
  kind: AppliedManifestWork
  name: <hash>-argocd-cr-openshift-gitops-custom-argocd-1
- apiVersion: work.open-cluster-management.io/v1
  kind: AppliedManifestWork
  name: <hash>-argocd-cr-my-gitops-custom-argocd-1
```

This means **two different `ManifestWork`s - from two different `GitOpsCluster`s - are both
delivering a manifest for the exact same object** (same `kind`+`name`; cluster-scoped objects have
no namespace to tell them apart). OCM's work-agent allows more than one `ManifestWork` to "own" the
same applied object, so each one's independent resync loop keeps overwriting the other's version -
there is no error anywhere, which is what makes this easy to miss.

In practice this almost always means a stale `ManifestWork` from a `GitOpsCluster` you thought was
gone: deleting (or renaming/moving to a new namespace, which is a delete+recreate) a `GitOpsCluster`
that used `argoCDCRManifestWork` does **not** clean up the `ManifestWork`s it created (see "Key
behaviors" above and AGENT.md → "Cleanup (Manual Deletion Order)", step 4) - the old `ManifestWork`
keeps re-dispatching its copy of the manifest indefinitely. This is especially likely to bite you
because every example in this doc reuses the exact same hardcoded names
(`acm-openshift-gitops-cluster-admin`, `acm-openshift-gitops-argocd-agent-cluster-reader`) for these
`ClusterRoleBinding`s regardless of namespace - copy-pasting them into a second `GitOpsCluster`
targeting any of the same managed clusters creates precisely this collision, old-`GitOpsCluster`
leftovers or not.

Find and delete the stale `ManifestWork`(s) by the owning `GitOpsCluster`'s namespace/name (visible
in the `AppliedManifestWork` owner name above, or list every `argocd-cr-*` `ManifestWork` across all
managed-cluster namespaces to find the one that shouldn't still exist):

```bash
kubectl get manifestwork -A -l \
  apps.open-cluster-management.io/gitopscluster-namespace=openshift-gitops,apps.open-cluster-management.io/gitopscluster-name=custom-argocd-1

kubectl delete manifestwork -A -l \
  apps.open-cluster-management.io/gitopscluster-namespace=openshift-gitops,apps.open-cluster-management.io/gitopscluster-name=custom-argocd-1
```

Once only one `ManifestWork` owns the object, the flapping stops. Going forward, if you need two
`GitOpsCluster`s whose `Placement`s can select the same managed cluster, give any cluster-scoped
extra manifest they both bundle a name unique to each `GitOpsCluster` (e.g. suffix it with the
namespace) so they never collide even if a stale `ManifestWork` does linger.
