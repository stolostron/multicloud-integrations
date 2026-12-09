/*
Licensed under the Apache License, Version 2.0 (the "License");
you may not use this file except in compliance with the License.
You may obtain a copy of the License at

    http://www.apache.org/licenses/LICENSE-2.0

Unless required by applicable law or agreed to in writing, software
distributed under the License is distributed on an "AS IS" BASIS,
WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied.
See the License for the specific language governing permissions and
limitations under the License.
*/

package gitopscluster

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"strings"

	"k8s.io/apimachinery/pkg/api/equality"
	k8errors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/klog"
	"sigs.k8s.io/controller-runtime/pkg/client"

	spokeclusterv1 "open-cluster-management.io/api/cluster/v1"
	workv1 "open-cluster-management.io/api/work/v1"
	gitopsclusterV1beta1 "open-cluster-management.io/multicloud-integrations/pkg/apis/apps/v1beta1"
)

// argoCDPolicyGVR is the GroupVersionResource for the governance-policy-framework Policy CRD.
// Used by argoCDPolicyExists to detect a pre-existing ArgoCD Policy before switching a
// GitOpsCluster over to ManifestWork-based ArgoCD CR delivery.
var argoCDPolicyGVR = schema.GroupVersionResource{
	Group:    "policy.open-cluster-management.io",
	Version:  "v1",
	Resource: "policies",
}

const (
	// argoCDCRManifestWorkPrefix is the prefix for ManifestWorks created to deliver a custom
	// ArgoCD CR (spec.gitopsAddon.argoCDCRManifestWork) to a managed cluster.
	argoCDCRManifestWorkPrefix = "argocd-cr"

	// argoCDCRManifestWorkGitOpsClusterNamespaceLabel and argoCDCRManifestWorkGitOpsClusterNameLabel
	// identify which GitOpsCluster owns a given ArgoCD CR ManifestWork. Used to find every
	// ManifestWork this feature created for a GitOpsCluster across all managed cluster namespaces,
	// independent of the ManifestWork's deterministic name, so stale ones (cluster removed from
	// Placement, or argoCDCRManifestWork unset in favor of Policy-based delivery) can be cleaned up.
	argoCDCRManifestWorkGitOpsClusterNamespaceLabel = "apps.open-cluster-management.io/gitopscluster-namespace"
	argoCDCRManifestWorkGitOpsClusterNameLabel      = "apps.open-cluster-management.io/gitopscluster-name"

	// labelValueMaxLength is the Kubernetes-enforced maximum length of a label value.
	labelValueMaxLength = 63
)

// ownerLabelValue bounds s to the Kubernetes label value length limit (63 characters), hashing and
// truncating it when it doesn't fit - the same technique getArgoCDCRManifestWorkName already uses
// for the ManifestWork name itself. A GitOpsCluster name can be up to 253 characters (the standard
// Kubernetes object name limit), but label values cap out at 63; writing instance.Name into
// argoCDCRManifestWorkGitOpsClusterNameLabel unmodified would make every Create/Update of the
// ManifestWork fail API server validation for any GitOpsCluster name over that limit, so this must
// be applied wherever that label is written AND wherever it's matched on (CleanupArgoCDCRManifestWorks),
// using the identical derivation on both sides so the label lookup still finds what was written.
// instance.Namespace is already capped at 63 characters by Kubernetes' own namespace naming rules,
// so this is a no-op for it today - applied anyway for symmetry and in case that ever changes.
func ownerLabelValue(s string) string {
	if len(s) <= labelValueMaxLength {
		return s
	}

	suffix := fmt.Sprintf("%x", sha256.Sum256([]byte(s)))[:8]

	return s[:labelValueMaxLength-9] + "-" + suffix
}

// getArgoCDCRManifestWorkName returns the deterministic ManifestWork name used to deliver the
// custom ArgoCD CR manifests (spec.gitopsAddon.argoCDCRManifestWork) to a managed cluster for a
// given GitOpsCluster. Namespace is the managed cluster name, so including both the
// GitOpsCluster's own namespace and name here keeps it unique when multiple GitOpsCluster CRs
// target the same managed cluster. Truncated (with a content hash suffix) to respect the
// Kubernetes object name limit (253 characters).
func getArgoCDCRManifestWorkName(gitOpsClusterNamespace, gitOpsClusterName string) string {
	name := fmt.Sprintf("%s-%s-%s", argoCDCRManifestWorkPrefix, gitOpsClusterNamespace, gitOpsClusterName)
	const maxNameLength = 253
	if len(name) <= maxNameLength {
		return name
	}
	suffix := fmt.Sprintf("%x", sha256.Sum256([]byte(name)))[:8]
	return name[:maxNameLength-9] + "-" + suffix
}

// ValidateArgoCDCRManifestWork validates that the user-provided manifests are well-formed and
// contain at least one ArgoCD CR (apiVersion: argoproj.io/v1beta1, kind: ArgoCD). A nil spec is
// valid - it simply means the default Policy-based ArgoCD CR delivery stays in effect.
func ValidateArgoCDCRManifestWork(spec *gitopsclusterV1beta1.ArgoCDCRManifestWorkSpec) error {
	if spec == nil {
		return nil
	}

	if len(spec.Manifests) == 0 {
		return fmt.Errorf("argoCDCRManifestWork.manifests must contain at least one manifest")
	}

	foundArgoCDCR := false

	for i, rawExt := range spec.Manifests {
		if rawExt.Raw == nil {
			return fmt.Errorf("manifest at index %d has nil raw data", i)
		}

		var obj unstructured.Unstructured
		if err := json.Unmarshal(rawExt.Raw, &obj); err != nil {
			return fmt.Errorf("failed to unmarshal manifest at index %d: %w", i, err)
		}

		if obj.GetAPIVersion() == "argoproj.io/v1beta1" && obj.GetKind() == "ArgoCD" {
			foundArgoCDCR = true
		}
	}

	if !foundArgoCDCR {
		return fmt.Errorf("argoCDCRManifestWork.manifests must contain at least one ArgoCD CR (apiVersion: argoproj.io/v1beta1, kind: ArgoCD)")
	}

	return nil
}

// argoCDPolicyExists checks whether the ArgoCD Policy that CreateArgoCDPolicy would create/manage
// for this GitOpsCluster (named "<name>-argocd-policy" in the GitOpsCluster's own namespace)
// already exists. Used to block enabling argoCDCRManifestWork while that Policy is still present,
// since the two ArgoCD CR delivery mechanisms must never coexist for the same GitOpsCluster -
// see DeliverArgoCDCRManifestWork. Returns false (not an error) when the dynamic client isn't
// available, matching isPolicyCRDAvailable's test-environment fallback in argocd_policy.go.
func (r *ReconcileGitOpsCluster) argoCDPolicyExists(instance *gitopsclusterV1beta1.GitOpsCluster) (bool, error) {
	policyName := instance.Name + "-argocd-policy"

	var fetchErr error

	panicOccurred := false

	func() {
		defer func() {
			if p := recover(); p != nil {
				klog.V(4).Infof("Dynamic client not available for ArgoCD Policy existence check (test environment): %v", p)
				panicOccurred = true
			}
		}()
		_, fetchErr = r.DynamicClient.Resource(argoCDPolicyGVR).Namespace(instance.Namespace).Get(
			context.TODO(), policyName, metav1.GetOptions{})
	}()

	if panicOccurred {
		return false, nil
	}

	if fetchErr != nil {
		if k8errors.IsNotFound(fetchErr) {
			return false, nil
		}
		return false, fmt.Errorf("failed to check for existing ArgoCD Policy %s/%s: %w", instance.Namespace, policyName, fetchErr)
	}

	return true, nil
}

// enforceArgoCDCRNamespace sets metadata.namespace on an ArgoCD CR manifest to namespace,
// overriding whatever the user wrote there (or filling it in if absent). This mirrors the
// hub/spoke namespace-parity contract GetEffectiveArgoNamespace establishes for every other
// delivery path (see propagate_hub_ca.go, addon_management.go's ARGOCD_NAMESPACE, and
// argocd_policy.go's generateArgoCDPolicyYaml) - the ArgoCD agent's TLS secrets
// (argocd-agent-ca, argocd-agent-client-tls) are always delivered to the spoke's
// GetEffectiveArgoNamespace(instance), so an ArgoCD CR living anywhere else would never find
// them. Non-ArgoCD manifests (e.g. a bundled Namespace or AppProject) pass through unmodified -
// only the ArgoCD CR's own namespace is a correctness requirement here.
func enforceArgoCDCRNamespace(raw []byte, namespace string) ([]byte, error) {
	if raw == nil {
		return nil, fmt.Errorf("nil raw data")
	}

	var obj unstructured.Unstructured
	if err := json.Unmarshal(raw, &obj); err != nil {
		return raw, err
	}

	if obj.GetAPIVersion() != "argoproj.io/v1beta1" || obj.GetKind() != "ArgoCD" {
		return raw, nil
	}

	if obj.GetNamespace() == namespace {
		return raw, nil
	}

	obj.SetNamespace(namespace)

	return json.Marshal(obj.Object)
}

// injectAgentServerEndpoint sets spec.argoCDAgent.agent.client.principalServerAddress/
// principalServerPort/mode on an ArgoCD CR manifest, but only when a field is absent or empty -
// any user-provided value is always preserved. Only manifests with an existing
// spec.argoCDAgent.agent map are touched (i.e. manifests the user already configured for agent
// mode); a manifest with no such path is left completely unmodified, since the custom-manifest
// path also accepts plain, non-agent ArgoCD CRs. Non-ArgoCD manifests pass through unmodified.
// mode is skipped entirely (never set, even if empty) when the caller passes "" - callers should
// always pass the GitOpsCluster's effective agent mode (defaulting to "managed", exactly like
// generateArgoCDSpec does for the Policy path) rather than an empty string, so this only matters
// for direct unit tests of this function.
//
// Unlike upstream's equivalent (which also auto-injects spec.argoCDAgent.agent.image), this
// deliberately does NOT inject an image: the operator already resolves the agent image on its
// own, per-cluster-mirrored ARGOCD_AGENT_IMAGE env var (set via AddOnDeploymentConfig/
// AddOnTemplate, healed by HealAgentVersionDrift) whenever spec.argoCDAgent.agent.image is left
// unset in the ArgoCD CR - a mechanism that runs identically regardless of which mechanism
// created the CR (Policy or ManifestWork). Baking a single discovered image into this shared
// template instead would reintroduce the exact per-cluster-mirroring problem the Policy path
// deliberately moved away from (see "Agent Version Drift Heal" in AGENT.md).
func injectAgentServerEndpoint(raw []byte, serverAddress, serverPort, mode string) ([]byte, error) {
	if raw == nil {
		return nil, fmt.Errorf("nil raw data")
	}

	var obj unstructured.Unstructured
	if err := json.Unmarshal(raw, &obj); err != nil {
		return raw, err
	}

	if obj.GetAPIVersion() != "argoproj.io/v1beta1" || obj.GetKind() != "ArgoCD" {
		return raw, nil
	}

	agent, found, err := unstructured.NestedMap(obj.Object, "spec", "argoCDAgent", "agent")
	if err != nil || !found {
		return raw, err
	}

	agentClient, _ := agent["client"].(map[string]interface{})
	if agentClient == nil {
		agentClient = map[string]interface{}{}
	}

	changed := false

	if existing, ok := agentClient["principalServerAddress"].(string); !ok || existing == "" {
		agentClient["principalServerAddress"] = serverAddress
		changed = true
	}

	if existing, ok := agentClient["principalServerPort"].(string); !ok || existing == "" {
		agentClient["principalServerPort"] = serverPort
		changed = true
	}

	if mode != "" {
		if existing, ok := agentClient["mode"].(string); !ok || existing == "" {
			agentClient["mode"] = mode
			changed = true
		}
	}

	if !changed {
		return raw, nil
	}

	agent["client"] = agentClient
	if err := unstructured.SetNestedMap(obj.Object, agent, "spec", "argoCDAgent", "agent"); err != nil {
		return raw, err
	}

	return json.Marshal(obj.Object)
}

// DeliverArgoCDCRManifestWork wraps the user-provided ArgoCD CR manifests
// (spec.gitopsAddon.argoCDCRManifestWork) in a ManifestWork and delivers them to every managed
// cluster selected by the Placement. This is an alternative to the default Policy-based ArgoCD CR
// delivery (see CreateArgoCDPolicy) - exactly one of the two is ever active for a given
// GitOpsCluster. Callers must only invoke this when instance.Spec.GitOpsAddon.ArgoCDCRManifestWork
// is non-nil, and must call CleanupArgoCDCRManifestWorks otherwise, so that toggling back to
// Policy-based delivery removes the stale ManifestWork instead of leaving two conflicting ArgoCD
// CR sources. local-cluster is always skipped: it already has its own ArgoCD instance and is never
// an addon-install target (see IsLocalCluster).
//
// The ArgoCD CR manifest's metadata.namespace is always forced to GetEffectiveArgoNamespace(instance)
// (see enforceArgoCDCRNamespace), regardless of what the user wrote there - hub and spoke must use
// the identical namespace for the agent's TLS secrets to be found, same as every other delivery path.
//
// Returns an error without delivering anything if skipArgoCDPolicyAnnotation isn't set to "true" on
// the GitOpsCluster, or if an ArgoCD Policy already exists for this GitOpsCluster (see
// argoCDPolicyExists) - the user must set the annotation and delete the Policy manually first, so
// the two delivery mechanisms are never simultaneously active for the same GitOpsCluster.
func (r *ReconcileGitOpsCluster) DeliverArgoCDCRManifestWork(
	instance *gitopsclusterV1beta1.GitOpsCluster, managedClusters []*spokeclusterv1.ManagedCluster) error {
	if instance.GetAnnotations()[skipArgoCDPolicyAnnotation] != "true" {
		return fmt.Errorf("%s annotation must be set to \"true\" before enabling argoCDCRManifestWork, "+
			"so the two ArgoCD CR delivery mechanisms never coexist", skipArgoCDPolicyAnnotation)
	}

	policyExists, err := r.argoCDPolicyExists(instance)
	if err != nil {
		return fmt.Errorf("failed to check for an existing ArgoCD Policy before switching to ManifestWork-based delivery: %w", err)
	}

	if policyExists {
		return fmt.Errorf("ArgoCD Policy %s/%s already exists for this GitOpsCluster; delete it manually before enabling "+
			"argoCDCRManifestWork so the two ArgoCD CR delivery mechanisms never coexist",
			instance.Namespace, instance.Name+"-argocd-policy")
	}

	spec := instance.Spec.GitOpsAddon.ArgoCDCRManifestWork
	argoNamespace := GetEffectiveArgoNamespace(instance)

	var serverAddress, serverPort, agentMode string
	if agent := instance.Spec.GitOpsAddon.ArgoCDAgent; agent != nil && agent.Enabled != nil && *agent.Enabled {
		serverAddress = agent.ServerAddress
		serverPort = agent.ServerPort
		agentMode = agent.Mode
		if agentMode == "" {
			agentMode = "managed"
		}
	}

	manifests := make([]workv1.Manifest, 0, len(spec.Manifests))

	for _, rawExt := range spec.Manifests {
		raw := rawExt.Raw

		if nsEnforced, nsErr := enforceArgoCDCRNamespace(raw, argoNamespace); nsErr != nil {
			klog.V(2).Infof("could not enforce ArgoCD CR namespace, using as-is: %v", nsErr)
		} else {
			raw = nsEnforced
		}

		if serverAddress != "" || serverPort != "" || agentMode != "" {
			injected, injectErr := injectAgentServerEndpoint(raw, serverAddress, serverPort, agentMode)
			if injectErr != nil {
				klog.V(2).Infof("could not inject agent server endpoint into manifest, using as-is: %v", injectErr)
			} else {
				raw = injected
			}
		}

		manifests = append(manifests, workv1.Manifest{
			RawExtension: runtime.RawExtension{Raw: raw},
		})
	}

	manifestWorkName := getArgoCDCRManifestWorkName(instance.Namespace, instance.Name)

	var failedClusters []string

	keepClusterNames := map[string]bool{}

	for _, managedCluster := range managedClusters {
		if IsLocalCluster(managedCluster) {
			continue
		}

		keepClusterNames[managedCluster.Name] = true

		manifestWork := &workv1.ManifestWork{
			TypeMeta: metav1.TypeMeta{
				APIVersion: "work.open-cluster-management.io/v1",
				Kind:       "ManifestWork",
			},
			ObjectMeta: metav1.ObjectMeta{
				Name:      manifestWorkName,
				Namespace: managedCluster.Name,
				Labels: map[string]string{
					argoCDCRManifestWorkGitOpsClusterNamespaceLabel: ownerLabelValue(instance.Namespace),
					argoCDCRManifestWorkGitOpsClusterNameLabel:      ownerLabelValue(instance.Name),
				},
			},
			Spec: workv1.ManifestWorkSpec{
				Workload: workv1.ManifestsTemplate{
					Manifests: manifests,
				},
			},
		}

		existing := &workv1.ManifestWork{}
		err := r.Get(context.TODO(), types.NamespacedName{Name: manifestWorkName, Namespace: managedCluster.Name}, existing)

		if err != nil {
			if k8errors.IsNotFound(err) {
				if createErr := r.Create(context.TODO(), manifestWork); createErr != nil {
					klog.Errorf("failed to create ArgoCD CR ManifestWork for cluster %s: %v", managedCluster.Name, createErr)
					failedClusters = append(failedClusters, managedCluster.Name)
					continue
				}
				klog.Infof("created ArgoCD CR ManifestWork %s/%s", managedCluster.Name, manifestWorkName)
				continue
			}
			klog.Errorf("failed to get ArgoCD CR ManifestWork for cluster %s: %v", managedCluster.Name, err)
			failedClusters = append(failedClusters, managedCluster.Name)
			continue
		}

		if equality.Semantic.DeepEqual(existing.Spec, manifestWork.Spec) {
			klog.V(4).Infof("ArgoCD CR ManifestWork %s/%s already up to date", managedCluster.Name, manifestWorkName)
			continue
		}

		existing.Spec = manifestWork.Spec
		if existing.Labels == nil {
			existing.Labels = map[string]string{}
		}

		for k, v := range manifestWork.Labels {
			existing.Labels[k] = v
		}

		if updateErr := r.Update(context.TODO(), existing); updateErr != nil {
			klog.Errorf("failed to update ArgoCD CR ManifestWork for cluster %s: %v", managedCluster.Name, updateErr)
			failedClusters = append(failedClusters, managedCluster.Name)
			continue
		}

		klog.Infof("updated ArgoCD CR ManifestWork %s/%s", managedCluster.Name, manifestWorkName)
	}

	// Remove the ManifestWork from any cluster this GitOpsCluster previously delivered the custom
	// ArgoCD CR to but no longer selects (cluster dropped from the Placement). Best-effort here:
	// both the old and new state are ManifestWork-based delivery, so a straggler left behind for
	// one more reconcile isn't the Policy/ManifestWork mutual-exclusion hazard that calling this
	// before CreateArgoCDPolicy guards against - it'll be retried next pass.
	if cleanupErr := r.CleanupArgoCDCRManifestWorks(instance, keepClusterNames); cleanupErr != nil {
		klog.Warningf("failed to clean up stale ArgoCD CR ManifestWorks for GitOpsCluster %s/%s: %v", instance.Namespace, instance.Name, cleanupErr)
	}

	if len(failedClusters) > 0 {
		return fmt.Errorf("failed to deliver ArgoCD CR ManifestWork to clusters: %s", strings.Join(failedClusters, ", "))
	}

	return nil
}

// CleanupArgoCDCRManifestWorks deletes every ArgoCD CR ManifestWork previously created by
// DeliverArgoCDCRManifestWork for the given GitOpsCluster whose managed cluster name is not in
// keepClusterNames. Pass an empty/nil map to delete all of them - the correct call when
// spec.gitopsAddon.argoCDCRManifestWork has been unset, so a transition back to Policy-based
// delivery doesn't leave a stale, conflicting ArgoCD CR dispatched via the old ManifestWork.
// Idempotent: a cluster with no such ManifestWork is a no-op.
//
// Returns an error if listing fails, if any deletion fails (other than NotFound), or if a
// ManifestWork whose deletion was requested still exists. That last check matters because deleting
// a ManifestWork does not remove it immediately: the OCM work-agent must first undo the applied
// manifests on the managed cluster and clear its own finalizer, which can take longer than this
// single reconcile. A caller about to enable a second, conflicting delivery mechanism (the Policy)
// must treat "still terminating" the same as "failed to delete" and hold off until this returns nil
// - letting it proceed in the meantime would mean both mechanisms are briefly (or not so briefly)
// active for the same managed cluster.
func (r *ReconcileGitOpsCluster) CleanupArgoCDCRManifestWorks(
	instance *gitopsclusterV1beta1.GitOpsCluster, keepClusterNames map[string]bool) error {
	manifestWorkList := &workv1.ManifestWorkList{}

	err := r.List(context.TODO(), manifestWorkList,
		client.MatchingLabels{
			argoCDCRManifestWorkGitOpsClusterNamespaceLabel: ownerLabelValue(instance.Namespace),
			argoCDCRManifestWorkGitOpsClusterNameLabel:      ownerLabelValue(instance.Name),
		},
	)
	if err != nil {
		return fmt.Errorf("failed to list ArgoCD CR ManifestWorks for GitOpsCluster %s/%s: %w", instance.Namespace, instance.Name, err)
	}

	var errs []error

	var pending []types.NamespacedName

	for i := range manifestWorkList.Items {
		manifestWork := &manifestWorkList.Items[i]

		if keepClusterNames[manifestWork.Namespace] {
			continue
		}

		key := types.NamespacedName{Namespace: manifestWork.Namespace, Name: manifestWork.Name}

		if err := r.Delete(context.TODO(), manifestWork); err != nil && !k8errors.IsNotFound(err) {
			errs = append(errs, fmt.Errorf("failed to delete stale ArgoCD CR ManifestWork %s: %w", key, err))
			continue
		}

		klog.Infof("requested deletion of stale ArgoCD CR ManifestWork %s", key)
		pending = append(pending, key)
	}

	for _, key := range pending {
		existing := &workv1.ManifestWork{}

		getErr := r.Get(context.TODO(), key, existing)
		switch {
		case getErr == nil:
			errs = append(errs, fmt.Errorf("ArgoCD CR ManifestWork %s still exists (deletion pending, likely waiting on the managed cluster's work-agent)", key))
		case !k8errors.IsNotFound(getErr):
			errs = append(errs, fmt.Errorf("failed to confirm deletion of ArgoCD CR ManifestWork %s: %w", key, getErr))
		default:
			klog.Infof("confirmed deletion of stale ArgoCD CR ManifestWork %s", key)
		}
	}

	return errors.Join(errs...)
}
