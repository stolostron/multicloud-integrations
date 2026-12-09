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

package v1beta1

import (
	"crypto/tls"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	runtime "k8s.io/apimachinery/pkg/runtime"
)

const (
	// TLS minimum version as an integer
	TLSMinVersionInt = tls.VersionTLS12
)

// GitOpsCluster condition types
const (
	// GitOpsClusterReady indicates whether the GitOpsCluster is ready and functioning correctly.
	GitOpsClusterReady = "Ready"

	// GitOpsClusterPlacementResolved indicates whether the placement reference was resolved
	// and managed clusters were successfully retrieved.
	GitOpsClusterPlacementResolved = "PlacementResolved"

	// GitOpsClusterArgoServerVerified indicates whether the ArgoCD server pod was found
	// in the specified namespace.
	GitOpsClusterArgoServerVerified = "ArgoServerVerified"

	// GitOpsClusterApplicationSetResourcesReady indicates whether ApplicationSet ConfigMaps
	// and RBAC resources were created successfully.
	GitOpsClusterApplicationSetResourcesReady = "ApplicationSetResourcesReady"

	// GitOpsClusterPolicyTemplateReady indicates whether the policy template was created successfully.
	GitOpsClusterPolicyTemplateReady = "PolicyTemplateReady"

	// GitOpsClusterClustersRegistered indicates whether managed clusters were successfully
	// registered with the ArgoCD server.
	GitOpsClusterClustersRegistered = "ClustersRegistered"

	// GitOpsClusterAddOnTemplateReady indicates whether the AddOnTemplate was created successfully
	// for ArgoCD agent mode (only applies when ArgoCD agent is enabled).
	GitOpsClusterAddOnTemplateReady = "AddOnTemplateReady"

	// GitOpsClusterAddOnDeploymentConfigsReady indicates whether AddOnDeploymentConfigs were
	// created successfully for all managed clusters (only applies when GitOps addon is enabled).
	GitOpsClusterAddOnDeploymentConfigsReady = "AddOnDeploymentConfigsReady"

	// GitOpsClusterManagedClusterAddOnsReady indicates whether ManagedClusterAddons were
	// created/updated successfully for all managed clusters (only applies when GitOps addon is enabled).
	GitOpsClusterManagedClusterAddOnsReady = "ManagedClusterAddOnsReady"

	// GitOpsClusterArgoCDAgentPrereqsReady indicates whether the ArgoCD agent prerequisites
	// (like JWT secrets and configuration) are properly set up.
	GitOpsClusterArgoCDAgentPrereqsReady = "ArgoCDAgentPrereqsReady"

	// GitOpsClusterGitOpsAddonPrereqsReady indicates whether the GitOps addon prerequisites
	// (like RBAC resources and CA secrets) are properly set up.
	GitOpsClusterGitOpsAddonPrereqsReady = "GitOpsAddonPrereqsReady"

	// GitOpsClusterCertificatesReady indicates whether ArgoCD agent certificates are properly
	// signed and ready for use.
	GitOpsClusterCertificatesReady = "CertificatesReady"

	// GitOpsClusterManifestWorksApplied indicates whether CA propagation ManifestWorks were
	// successfully applied to managed clusters.
	GitOpsClusterManifestWorksApplied = "ManifestWorksApplied"

	// GitOpsClusterOLMSubscriptionReady indicates whether the OLM Subscription AddOnTemplate
	// was created successfully (only applies when OLM subscription mode is enabled).
	GitOpsClusterOLMSubscriptionReady = "OLMSubscriptionReady"

	// GitOpsClusterArgoCDPolicyReady indicates whether the ArgoCD Policy was created successfully
	// for managing the ArgoCD CR on managed clusters via the Policy framework.
	GitOpsClusterArgoCDPolicyReady = "ArgoCDPolicyReady"

	// GitOpsClusterArgoCDCRManifestWorkReady indicates whether the custom ArgoCD CR manifests
	// (spec.gitopsAddon.argoCDCRManifestWork) were successfully delivered to managed clusters via
	// ManifestWork. Only applies when argoCDCRManifestWork is set; otherwise the default
	// Policy-based delivery (GitOpsClusterArgoCDPolicyReady) is used instead.
	GitOpsClusterArgoCDCRManifestWorkReady = "ArgoCDCRManifestWorkReady"
)

// GitOpsCluster condition reasons
const (
	// Success reasons
	ReasonSuccess     = "Success"
	ReasonDisabled    = "Disabled"
	ReasonNotRequired = "NotRequired"
	ReasonSkipped     = "Skipped"

	// Progress reasons
	ReasonReconciling = "Reconciling"

	// Error reasons
	ReasonInvalidConfiguration         = "InvalidConfiguration"
	ReasonPlacementNotFound            = "PlacementNotFound"
	ReasonManagedClustersNotFound      = "ManagedClustersNotFound"
	ReasonArgoServerNotFound           = "ArgoServerNotFound"
	ReasonClusterRegistrationFailed    = "ClusterRegistrationFailed"
	ReasonCertificateSigningFailed     = "CertificateSigningFailed"
	ReasonManifestWorkFailed           = "ManifestWorkFailed"
	ReasonArgoCDAgentFailed            = "ArgoCDAgentFailed"
	ReasonRBACSetupFailed              = "RBACSetupFailed"
	ReasonCASecretSetupFailed          = "CASecretSetupFailed"
	ReasonConfigMapCreationFailed      = "ConfigMapCreationFailed"
	ReasonApplicationSetRBACFailed     = "ApplicationSetRBACFailed"
	ReasonConfigCreationFailed         = "ConfigCreationFailed"
	ReasonAddonCreationFailed          = "AddonCreationFailed"
	ReasonPolicyTemplateCreationFailed = "PolicyTemplateCreationFailed"
	ReasonArgoCDPolicyCreationFailed   = "ArgoCDPolicyCreationFailed"
	ReasonArgoCDCRManifestWorkFailed   = "ArgoCDCRManifestWorkFailed"
)

// +kubebuilder:object:root=true
// +kubebuilder:subresource:status
// +kubebuilder:resource:scope="Namespaced"

// The GitOpsCluster uses placement to import selected managed clusters into the Argo CD.
type GitOpsCluster struct {
	metav1.TypeMeta   `json:",inline"`
	metav1.ObjectMeta `json:"metadata"`

	Spec   GitOpsClusterSpec   `json:"spec"`
	Status GitOpsClusterStatus `json:"status,omitempty"`
}

// GitOpsClusterSpec defines the desired state of GitOpsCluster.
type GitOpsClusterSpec struct {
	ArgoServer ArgoServerSpec `json:"argoServer"`

	PlacementRef *corev1.ObjectReference `json:"placementRef"`

	// ManagedServiceAccountRef defines managed service account in the managed cluster namespace used to create the ArgoCD cluster secret.
	ManagedServiceAccountRef string `json:"managedServiceAccountRef,omitempty"`

	// GitOpsAddon defines the configuration for the GitOps addon.
	GitOpsAddon *GitOpsAddonSpec `json:"gitopsAddon,omitempty"`

	// Internally used.
	CreateBlankClusterSecrets *bool `json:"createBlankClusterSecrets,omitempty"`

	// Create default policy template if it is true.
	CreatePolicyTemplate *bool `json:"createPolicyTemplate,omitempty"`
}

// ArgoServerSpec specifies the location of the Argo CD server.
type ArgoServerSpec struct {
	// Not used and reserved for defining a managed cluster name.
	Cluster string `json:"cluster,omitempty"`

	// ArgoNamespace is reserved for future use and is not consulted by the controller: the
	// effective Argo CD namespace is always the GitOpsCluster CR's own namespace. Only
	// honored for GitOpsCluster CRs that were already reconciled before this behavior
	// existed, to avoid silently relocating an already-working ArgoCD instance.
	// +optional
	ArgoNamespace string `json:"argoNamespace,omitempty"`
}

// GitOpsAddonSpec defines the configuration for the GitOps addon.
type GitOpsAddonSpec struct {
	// Enabled indicates whether the GitOps addon is enabled. Default is false.
	// When enabled, creates AddonDeploymentConfigs/ManagedClusterAddon resources.
	// +kubebuilder:default=false
	Enabled *bool `json:"enabled,omitempty"`

	// GitOpsOperatorImage specifies the GitOps operator container image. Default is empty.
	// This is the only image that needs to be specified - the operator uses environment
	// variables to determine all other component images (ArgoCD, Redis, etc.).
	GitOpsOperatorImage string `json:"gitOpsOperatorImage,omitempty"`

	// ArgoCDAgent defines the configuration for the ArgoCD agent.
	ArgoCDAgent *ArgoCDAgentSpec `json:"argoCDAgent,omitempty"`

	// OverrideExistingConfigs indicates whether to override existing configuration values in AddOnDeploymentConfig.
	// When false (default), existing config values are preserved and only new ones are added.
	// When true, config values from GitOpsCluster spec will override existing values.
	// +kubebuilder:default=false
	OverrideExistingConfigs *bool `json:"overrideExistingConfigs,omitempty"`

	// OLMSubscription defines OLM Subscription configuration for managed clusters.
	// When olmSubscription.enabled is true, the addon agent is forced to use OLM subscription
	// mode for operator installation regardless of OCP auto-detection. This acts as an override:
	// even if OCP detection fails or the cluster is non-OCP, the agent will attempt OLM installation.
	// The specified fields (channel, source, etc.) override the default subscription values.
	// Note: local-cluster (the hub) is never an addon-install target at all, so olmSubscription
	// (and this whole addon-install path) never applies to it.
	// Requires gitopsAddon.enabled to be true.
	// +optional
	OLMSubscription *OLMSubscriptionSpec `json:"olmSubscription,omitempty"`

	// ArgoCDCRManifestWork allows providing a custom ArgoCD CR to deploy to managed clusters via ManifestWork.
	// When set, the controller wraps these manifests in a ManifestWork and delivers them to each managed cluster
	// selected by the placement. The manifests must contain at least one ArgoCD CR (apiVersion: argoproj.io/v1beta1, kind: ArgoCD).
	// When nil, the controller switches to auto-generates the default policy containing a default argocd CR as the object template
	// +optional
	ArgoCDCRManifestWork *ArgoCDCRManifestWorkSpec `json:"argoCDCRManifestWork,omitempty"`
}

// ArgoCDCRManifestWorkSpec defines the ArgoCD CR manifests to deliver to managed clusters
type ArgoCDCRManifestWorkSpec struct {
	// Manifests is the list of raw Kubernetes manifests to deploy via ManifestWork.
	// Must contain at least one ArgoCD CR (apiVersion: argoproj.io/v1beta1, kind: ArgoCD).
	// +kubebuilder:validation:MinItems=1
	Manifests []runtime.RawExtension `json:"manifests"`
}

// OLMSubscriptionSpec defines OLM Subscription configuration for managed clusters.
// When enabled, the addon agent is forced to use OLM subscription mode for operator
// installation, bypassing OCP auto-detection. This allows OLM mode to be used even
// when cluster detection fails. The subscription parameters control the OLM channel,
// source, approval strategy, etc.
type OLMSubscriptionSpec struct {
	// Enabled forces the addon agent to use OLM subscription mode for operator installation.
	// When true, the agent bypasses OCP auto-detection and always attempts OLM installation,
	// and the specified fields override the default subscription values.
	// When false, nil, or absent, the agent falls back to OCP auto-detection.
	// +kubebuilder:default=false
	Enabled *bool `json:"enabled,omitempty"`

	// Name is the name of the Subscription. Default is "openshift-gitops-operator".
	// +optional
	Name string `json:"name,omitempty"`

	// Namespace is the namespace for the Subscription. Default is "openshift-operators".
	// +optional
	Namespace string `json:"namespace,omitempty"`

	// Channel is the OLM channel. Default is "latest".
	// +optional
	Channel string `json:"channel,omitempty"`

	// Source is the CatalogSource name. Default is "redhat-operators".
	// +optional
	Source string `json:"source,omitempty"`

	// SourceNamespace is the CatalogSource namespace. Default is "openshift-marketplace".
	// +optional
	SourceNamespace string `json:"sourceNamespace,omitempty"`

	// InstallPlanApproval determines if InstallPlans should be automatically approved.
	// Default is "Automatic".
	// +optional
	// +kubebuilder:validation:Enum=Automatic;Manual
	InstallPlanApproval string `json:"installPlanApproval,omitempty"`
}

// ArgoCDAgentSpec defines the configuration for the ArgoCD agent.
type ArgoCDAgentSpec struct {
	// Enabled indicates whether the ArgoCD agent is enabled. Default is false.
	// +kubebuilder:default=false
	Enabled *bool `json:"enabled,omitempty"`

	// PropagateHubCA indicates whether to propagate the hub CA certificate to managed clusters via ManifestWork. Default is true.
	// +kubebuilder:default=true
	PropagateHubCA *bool `json:"propagateHubCA,omitempty"`

	// ServerAddress specifies the ArgoCD server address for the agent. Default is empty.
	ServerAddress string `json:"serverAddress,omitempty"`

	// ServerPort specifies the ArgoCD server port for the agent. Default is empty.
	ServerPort string `json:"serverPort,omitempty"`

	// Mode specifies the ArgoCD agent mode. Default is empty.
	Mode string `json:"mode,omitempty"`
}

// GitOpsClusterStatus defines the observed state of GitOpsCluster.
type GitOpsClusterStatus struct {
	// LastUpdateTime provides the last updated timestamp of the gitOpsCluster status
	LastUpdateTime metav1.Time `json:"lastUpdateTime,omitempty"`

	// Message provides the detailed message of the GitOpsCluster status.
	Message string `json:"message,omitempty"`

	// Phase provides the overall phase of the GitOpsCluster status. Valid values include failed or successful.
	// This field is kept for backward compatibility. For detailed status information, use the Conditions field.
	Phase string `json:"phase,omitempty"`

	// Conditions represent the latest available observations of the GitOpsCluster's current state.
	// +patchMergeKey=type
	// +patchStrategy=merge
	// +listType=map
	// +listMapKey=type
	Conditions []metav1.Condition `json:"conditions,omitempty" patchStrategy:"merge" patchMergeKey:"type"`
}

// +kubebuilder:object:root=true

// GitOpsClusterList providess a list of GitOpsClusters.
type GitOpsClusterList struct {
	metav1.TypeMeta `json:",inline"`
	metav1.ListMeta `json:"metadata,omitempty"`
	Items           []GitOpsCluster `json:"items"`
}

func init() {
	SchemeBuilder.Register(&GitOpsCluster{}, &GitOpsClusterList{})
}

// SetCondition adds or updates a condition in the GitOpsCluster status.
// If a condition of the same type already exists, it will be updated.
func (g *GitOpsCluster) SetCondition(conditionType string, status metav1.ConditionStatus, reason, message string) {
	condition := metav1.Condition{
		Type:               conditionType,
		Status:             status,
		Reason:             reason,
		Message:            message,
		LastTransitionTime: metav1.Now(),
	}

	// Find existing condition of the same type
	for i, existingCondition := range g.Status.Conditions {
		if existingCondition.Type == conditionType {
			// Only update LastTransitionTime if status changed
			if existingCondition.Status != status {
				g.Status.Conditions[i] = condition
			} else {
				// Status didn't change, keep the original LastTransitionTime but update reason/message
				g.Status.Conditions[i].Reason = reason
				g.Status.Conditions[i].Message = message
			}
			return
		}
	}

	// Condition not found, add new one
	g.Status.Conditions = append(g.Status.Conditions, condition)
}

// GetCondition returns the condition of the specified type.
func (g *GitOpsCluster) GetCondition(conditionType string) *metav1.Condition {
	for _, condition := range g.Status.Conditions {
		if condition.Type == conditionType {
			return &condition
		}
	}
	return nil
}

// IsConditionTrue returns true if the condition is set to True.
func (g *GitOpsCluster) IsConditionTrue(conditionType string) bool {
	condition := g.GetCondition(conditionType)
	return condition != nil && condition.Status == metav1.ConditionTrue
}

// IsConditionFalse returns true if the condition is set to False.
func (g *GitOpsCluster) IsConditionFalse(conditionType string) bool {
	condition := g.GetCondition(conditionType)
	return condition != nil && condition.Status == metav1.ConditionFalse
}
