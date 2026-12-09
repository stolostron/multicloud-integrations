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
	"encoding/json"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/apimachinery/pkg/util/validation"
	spokeclusterv1 "open-cluster-management.io/api/cluster/v1"
	workv1 "open-cluster-management.io/api/work/v1"
	gitopsclusterV1beta1 "open-cluster-management.io/multicloud-integrations/pkg/apis/apps/v1beta1"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"
)

func rawExtensionFromObject(t *testing.T, obj map[string]interface{}) runtime.RawExtension {
	t.Helper()
	raw, err := json.Marshal(obj)
	require.NoError(t, err)
	return runtime.RawExtension{Raw: raw}
}

func testArgoCDCRObject(namespace string) map[string]interface{} {
	return map[string]interface{}{
		"apiVersion": "argoproj.io/v1beta1",
		"kind":       "ArgoCD",
		"metadata": map[string]interface{}{
			"name":      "acm-openshift-gitops",
			"namespace": namespace,
		},
		"spec": map[string]interface{}{
			"server": map[string]interface{}{
				"enabled": false,
			},
		},
	}
}

func TestGetArgoCDCRManifestWorkName(t *testing.T) {
	tests := []struct {
		name            string
		gitOpsClusterNs string
		gitOpsCluster   string
	}{
		{name: "short names", gitOpsClusterNs: "openshift-gitops", gitOpsCluster: "mc-gitops"},
		{name: "long names require truncation", gitOpsClusterNs: strings.Repeat("a", 120), gitOpsCluster: strings.Repeat("b", 120)},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := getArgoCDCRManifestWorkName(tt.gitOpsClusterNs, tt.gitOpsCluster)
			assert.LessOrEqual(t, len(got), 253)
			assert.True(t, strings.HasPrefix(got, argoCDCRManifestWorkPrefix))

			// Deterministic: calling again with the same inputs produces the same name.
			got2 := getArgoCDCRManifestWorkName(tt.gitOpsClusterNs, tt.gitOpsCluster)
			assert.Equal(t, got, got2)
		})
	}
}

func TestOwnerLabelValue(t *testing.T) {
	tests := []struct {
		name string
		in   string
	}{
		{name: "short value passes through unmodified", in: "mc-gitops"},
		{name: "253-char GitOpsCluster name (the Kubernetes object name limit)", in: strings.Repeat("a", 253)},
		{name: "exactly 63 chars (the label value limit) passes through unmodified", in: strings.Repeat("b", 63)},
		{name: "64 chars (one over the label value limit) must be hashed", in: strings.Repeat("c", 64)},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := ownerLabelValue(tt.in)
			assert.Empty(t, validation.IsValidLabelValue(got), "must be a valid Kubernetes label value: %q", got)

			if len(tt.in) <= labelValueMaxLength {
				assert.Equal(t, tt.in, got)
			}

			// Deterministic: calling again with the same input produces the same value, which is
			// what lets CleanupArgoCDCRManifestWorks's label-based List find what DeliverArgoCDCRManifestWork wrote.
			got2 := ownerLabelValue(tt.in)
			assert.Equal(t, got, got2)
		})
	}
}

func TestValidateArgoCDCRManifestWork(t *testing.T) {
	tests := []struct {
		name        string
		spec        *gitopsclusterV1beta1.ArgoCDCRManifestWorkSpec
		expectError bool
	}{
		{
			name:        "nil spec is valid",
			spec:        nil,
			expectError: false,
		},
		{
			name: "valid spec with ArgoCD CR",
			spec: &gitopsclusterV1beta1.ArgoCDCRManifestWorkSpec{
				Manifests: []runtime.RawExtension{rawExtensionFromObject(t, testArgoCDCRObject("openshift-gitops"))},
			},
			expectError: false,
		},
		{
			name: "valid spec with ArgoCD CR plus an extra manifest",
			spec: &gitopsclusterV1beta1.ArgoCDCRManifestWorkSpec{
				Manifests: []runtime.RawExtension{
					rawExtensionFromObject(t, map[string]interface{}{
						"apiVersion": "v1",
						"kind":       "Namespace",
						"metadata":   map[string]interface{}{"name": "openshift-gitops"},
					}),
					rawExtensionFromObject(t, testArgoCDCRObject("openshift-gitops")),
				},
			},
			expectError: false,
		},
		{
			name:        "empty manifests is invalid",
			spec:        &gitopsclusterV1beta1.ArgoCDCRManifestWorkSpec{Manifests: []runtime.RawExtension{}},
			expectError: true,
		},
		{
			name: "no ArgoCD CR among manifests is invalid",
			spec: &gitopsclusterV1beta1.ArgoCDCRManifestWorkSpec{
				Manifests: []runtime.RawExtension{
					rawExtensionFromObject(t, map[string]interface{}{
						"apiVersion": "v1",
						"kind":       "Namespace",
						"metadata":   map[string]interface{}{"name": "openshift-gitops"},
					}),
				},
			},
			expectError: true,
		},
		{
			name: "nil raw data is invalid",
			spec: &gitopsclusterV1beta1.ArgoCDCRManifestWorkSpec{
				Manifests: []runtime.RawExtension{{Raw: nil}},
			},
			expectError: true,
		},
		{
			name: "malformed JSON is invalid",
			spec: &gitopsclusterV1beta1.ArgoCDCRManifestWorkSpec{
				Manifests: []runtime.RawExtension{{Raw: []byte("not json")}},
			},
			expectError: true,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			err := ValidateArgoCDCRManifestWork(tt.spec)
			if tt.expectError {
				assert.Error(t, err)
			} else {
				assert.NoError(t, err)
			}
		})
	}
}

func testArgoCDAgentCRObject(namespace string, client map[string]interface{}) map[string]interface{} {
	obj := testArgoCDCRObject(namespace)
	spec := obj["spec"].(map[string]interface{})
	spec["argoCDAgent"] = map[string]interface{}{
		"agent": map[string]interface{}{
			"enabled": true,
			"client":  client,
		},
	}
	return obj
}

func TestEnforceArgoCDCRNamespace(t *testing.T) {
	t.Run("nil raw data is an error", func(t *testing.T) {
		_, err := enforceArgoCDCRNamespace(nil, "openshift-gitops")
		assert.Error(t, err)
	})

	t.Run("non-ArgoCD manifest passes through unmodified", func(t *testing.T) {
		raw, err := json.Marshal(map[string]interface{}{"apiVersion": "v1", "kind": "Namespace", "metadata": map[string]interface{}{"name": "custom-ns"}})
		require.NoError(t, err)
		out, err := enforceArgoCDCRNamespace(raw, "openshift-gitops")
		require.NoError(t, err)
		assert.Equal(t, raw, out)
	})

	t.Run("already matching namespace passes through unmodified", func(t *testing.T) {
		raw, err := json.Marshal(testArgoCDCRObject("openshift-gitops"))
		require.NoError(t, err)
		out, err := enforceArgoCDCRNamespace(raw, "openshift-gitops")
		require.NoError(t, err)
		assert.Equal(t, raw, out)
	})

	t.Run("overrides a user-provided mismatched namespace", func(t *testing.T) {
		raw, err := json.Marshal(testArgoCDCRObject("user-chosen-ns"))
		require.NoError(t, err)
		out, err := enforceArgoCDCRNamespace(raw, "openshift-gitops")
		require.NoError(t, err)

		var obj unstructured.Unstructured
		require.NoError(t, json.Unmarshal(out, &obj))
		assert.Equal(t, "openshift-gitops", obj.GetNamespace())
	})

	t.Run("fills in a missing namespace", func(t *testing.T) {
		raw, err := json.Marshal(testArgoCDCRObject(""))
		require.NoError(t, err)
		out, err := enforceArgoCDCRNamespace(raw, "openshift-gitops")
		require.NoError(t, err)

		var obj unstructured.Unstructured
		require.NoError(t, json.Unmarshal(out, &obj))
		assert.Equal(t, "openshift-gitops", obj.GetNamespace())
	})
}

func TestInjectAgentServerEndpoint(t *testing.T) {
	t.Run("nil raw data is an error", func(t *testing.T) {
		_, err := injectAgentServerEndpoint(nil, "addr", "443", "managed")
		assert.Error(t, err)
	})

	t.Run("non-ArgoCD manifest passes through unmodified", func(t *testing.T) {
		raw, err := json.Marshal(map[string]interface{}{"apiVersion": "v1", "kind": "Namespace"})
		require.NoError(t, err)
		out, err := injectAgentServerEndpoint(raw, "addr", "443", "managed")
		require.NoError(t, err)
		assert.Equal(t, raw, out)
	})

	t.Run("ArgoCD manifest with no argoCDAgent.agent path passes through unmodified", func(t *testing.T) {
		raw, err := json.Marshal(testArgoCDCRObject("openshift-gitops"))
		require.NoError(t, err)
		out, err := injectAgentServerEndpoint(raw, "addr", "443", "managed")
		require.NoError(t, err)
		assert.Equal(t, raw, out)
	})

	t.Run("injects into empty client map", func(t *testing.T) {
		raw, err := json.Marshal(testArgoCDAgentCRObject("openshift-gitops", map[string]interface{}{}))
		require.NoError(t, err)
		out, err := injectAgentServerEndpoint(raw, "principal.example.com", "443", "managed")
		require.NoError(t, err)

		var obj unstructured.Unstructured
		require.NoError(t, json.Unmarshal(out, &obj))
		addr, _, _ := unstructured.NestedString(obj.Object, "spec", "argoCDAgent", "agent", "client", "principalServerAddress")
		port, _, _ := unstructured.NestedString(obj.Object, "spec", "argoCDAgent", "agent", "client", "principalServerPort")
		mode, _, _ := unstructured.NestedString(obj.Object, "spec", "argoCDAgent", "agent", "client", "mode")
		assert.Equal(t, "principal.example.com", addr)
		assert.Equal(t, "443", port)
		assert.Equal(t, "managed", mode)
	})

	t.Run("preserves user-provided values", func(t *testing.T) {
		raw, err := json.Marshal(testArgoCDAgentCRObject("openshift-gitops", map[string]interface{}{
			"principalServerAddress": "user-set.example.com",
			"principalServerPort":    "8443",
			"mode":                   "autonomous",
		}))
		require.NoError(t, err)
		out, err := injectAgentServerEndpoint(raw, "principal.example.com", "443", "managed")
		require.NoError(t, err)

		var obj unstructured.Unstructured
		require.NoError(t, json.Unmarshal(out, &obj))
		addr, _, _ := unstructured.NestedString(obj.Object, "spec", "argoCDAgent", "agent", "client", "principalServerAddress")
		port, _, _ := unstructured.NestedString(obj.Object, "spec", "argoCDAgent", "agent", "client", "principalServerPort")
		mode, _, _ := unstructured.NestedString(obj.Object, "spec", "argoCDAgent", "agent", "client", "mode")
		assert.Equal(t, "user-set.example.com", addr)
		assert.Equal(t, "8443", port)
		assert.Equal(t, "autonomous", mode)
	})

	t.Run("empty mode argument never sets the field", func(t *testing.T) {
		raw, err := json.Marshal(testArgoCDAgentCRObject("openshift-gitops", map[string]interface{}{}))
		require.NoError(t, err)
		out, err := injectAgentServerEndpoint(raw, "principal.example.com", "443", "")
		require.NoError(t, err)

		var obj unstructured.Unstructured
		require.NoError(t, json.Unmarshal(out, &obj))
		_, found, _ := unstructured.NestedString(obj.Object, "spec", "argoCDAgent", "agent", "client", "mode")
		assert.False(t, found)
	})

	t.Run("never injects an agent image", func(t *testing.T) {
		raw, err := json.Marshal(testArgoCDAgentCRObject("openshift-gitops", map[string]interface{}{}))
		require.NoError(t, err)
		out, err := injectAgentServerEndpoint(raw, "principal.example.com", "443", "managed")
		require.NoError(t, err)
		assert.False(t, strings.Contains(string(out), "\"image\""))
	})
}

func TestArgoCDPolicyExistsTestEnvironmentFallback(t *testing.T) {
	// No DynamicClient is configured on the reconciler (as in every other test in this file) -
	// calling a method on the zero-value dynamic.DynamicClient panics, and argoCDPolicyExists
	// must recover from that and report "no policy found" rather than propagating the panic,
	// matching isPolicyCRDAvailable's established test-environment fallback in argocd_policy.go.
	reconciler := &ReconcileGitOpsCluster{}
	instance := &gitopsclusterV1beta1.GitOpsCluster{
		ObjectMeta: metav1.ObjectMeta{Name: "mc-gitops", Namespace: "openshift-gitops"},
	}

	exists, err := reconciler.argoCDPolicyExists(instance)
	require.NoError(t, err)
	assert.False(t, exists)
}

func testScheme(t *testing.T) *runtime.Scheme {
	t.Helper()
	scheme := runtime.NewScheme()
	require.NoError(t, workv1.AddToScheme(scheme))
	require.NoError(t, spokeclusterv1.AddToScheme(scheme))
	require.NoError(t, gitopsclusterV1beta1.AddToScheme(scheme))
	return scheme
}

func TestDeliverArgoCDCRManifestWorkRequiresSkipArgoCDPolicyAnnotation(t *testing.T) {
	scheme := testScheme(t)

	tests := []struct {
		name        string
		annotations map[string]string
	}{
		{name: "annotation absent"},
		{name: "annotation set to false", annotations: map[string]string{skipArgoCDPolicyAnnotation: "false"}},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			instance := &gitopsclusterV1beta1.GitOpsCluster{
				ObjectMeta: metav1.ObjectMeta{
					Name:        "mc-gitops",
					Namespace:   "openshift-gitops",
					Annotations: tt.annotations,
				},
				Spec: gitopsclusterV1beta1.GitOpsClusterSpec{
					GitOpsAddon: &gitopsclusterV1beta1.GitOpsAddonSpec{
						ArgoCDCRManifestWork: &gitopsclusterV1beta1.ArgoCDCRManifestWorkSpec{
							Manifests: []runtime.RawExtension{rawExtensionFromObject(t, testArgoCDCRObject("openshift-gitops"))},
						},
					},
				},
			}

			fakeClient := fake.NewClientBuilder().WithScheme(scheme).Build()
			reconciler := &ReconcileGitOpsCluster{Client: fakeClient}

			err := reconciler.DeliverArgoCDCRManifestWork(instance, []*spokeclusterv1.ManagedCluster{
				{ObjectMeta: metav1.ObjectMeta{Name: "cluster1"}},
			})
			require.Error(t, err)
			assert.Contains(t, err.Error(), skipArgoCDPolicyAnnotation)

			mwName := getArgoCDCRManifestWorkName(instance.Namespace, instance.Name)
			getErr := fakeClient.Get(context.TODO(), types.NamespacedName{Name: mwName, Namespace: "cluster1"}, &workv1.ManifestWork{})
			assert.Error(t, getErr, "nothing should be delivered when the skip-argocd-policy annotation isn't set to true")
		})
	}
}

func TestDeliverArgoCDCRManifestWork(t *testing.T) {
	scheme := testScheme(t)

	instance := &gitopsclusterV1beta1.GitOpsCluster{
		ObjectMeta: metav1.ObjectMeta{
			Name:        "mc-gitops",
			Namespace:   "openshift-gitops",
			Annotations: map[string]string{skipArgoCDPolicyAnnotation: "true"},
		},
		Spec: gitopsclusterV1beta1.GitOpsClusterSpec{
			GitOpsAddon: &gitopsclusterV1beta1.GitOpsAddonSpec{
				ArgoCDCRManifestWork: &gitopsclusterV1beta1.ArgoCDCRManifestWorkSpec{
					Manifests: []runtime.RawExtension{rawExtensionFromObject(t, testArgoCDCRObject("openshift-gitops"))},
				},
			},
		},
	}

	managedClusters := []*spokeclusterv1.ManagedCluster{
		{ObjectMeta: metav1.ObjectMeta{Name: "cluster1"}},
		{ObjectMeta: metav1.ObjectMeta{Name: "local-cluster"}},
	}

	fakeClient := fake.NewClientBuilder().WithScheme(scheme).Build()
	reconciler := &ReconcileGitOpsCluster{Client: fakeClient}

	err := reconciler.DeliverArgoCDCRManifestWork(instance, managedClusters)
	require.NoError(t, err)

	mwName := getArgoCDCRManifestWorkName(instance.Namespace, instance.Name)

	mw := &workv1.ManifestWork{}
	require.NoError(t, fakeClient.Get(context.TODO(), types.NamespacedName{Name: mwName, Namespace: "cluster1"}, mw))
	require.Len(t, mw.Spec.Workload.Manifests, 1)

	var deployed unstructured.Unstructured
	require.NoError(t, json.Unmarshal(mw.Spec.Workload.Manifests[0].RawExtension.Raw, &deployed))
	assert.Equal(t, "ArgoCD", deployed.GetKind())
	assert.Equal(t, "argoproj.io/v1beta1", deployed.GetAPIVersion())

	// local-cluster must never receive the custom ArgoCD CR ManifestWork.
	err = fakeClient.Get(context.TODO(), types.NamespacedName{Name: mwName, Namespace: "local-cluster"}, &workv1.ManifestWork{})
	assert.Error(t, err)

	// Calling again with the same spec should be a no-op update (idempotent).
	err = reconciler.DeliverArgoCDCRManifestWork(instance, managedClusters)
	require.NoError(t, err)

	// Updating the manifest content updates the existing ManifestWork in place. The manifest's own
	// namespace ("custom-ns") is forced back to the GitOpsCluster's own namespace regardless -
	// see TestEnforceArgoCDCRNamespace and TestDeliverArgoCDCRManifestWorkForcesArgoCDCRNamespace.
	instance.Spec.GitOpsAddon.ArgoCDCRManifestWork.Manifests = []runtime.RawExtension{
		rawExtensionFromObject(t, testArgoCDCRObject("custom-ns")),
	}
	err = reconciler.DeliverArgoCDCRManifestWork(instance, managedClusters)
	require.NoError(t, err)

	updated := &workv1.ManifestWork{}
	require.NoError(t, fakeClient.Get(context.TODO(), types.NamespacedName{Name: mwName, Namespace: "cluster1"}, updated))
	var updatedObj unstructured.Unstructured
	require.NoError(t, json.Unmarshal(updated.Spec.Workload.Manifests[0].RawExtension.Raw, &updatedObj))
	assert.Equal(t, "openshift-gitops", updatedObj.GetNamespace())
}

func TestDeliverArgoCDCRManifestWorkForcesArgoCDCRNamespace(t *testing.T) {
	scheme := testScheme(t)

	instance := &gitopsclusterV1beta1.GitOpsCluster{
		ObjectMeta: metav1.ObjectMeta{
			Name:        "mc-gitops",
			Namespace:   "openshift-gitops",
			Annotations: map[string]string{skipArgoCDPolicyAnnotation: "true"},
		},
		Spec: gitopsclusterV1beta1.GitOpsClusterSpec{
			GitOpsAddon: &gitopsclusterV1beta1.GitOpsAddonSpec{
				ArgoCDCRManifestWork: &gitopsclusterV1beta1.ArgoCDCRManifestWorkSpec{
					Manifests: []runtime.RawExtension{
						rawExtensionFromObject(t, testArgoCDCRObject("user-chosen-ns")),
					},
				},
			},
		},
	}

	fakeClient := fake.NewClientBuilder().WithScheme(scheme).Build()
	reconciler := &ReconcileGitOpsCluster{Client: fakeClient}

	require.NoError(t, reconciler.DeliverArgoCDCRManifestWork(instance, []*spokeclusterv1.ManagedCluster{
		{ObjectMeta: metav1.ObjectMeta{Name: "cluster1"}},
	}))

	mwName := getArgoCDCRManifestWorkName(instance.Namespace, instance.Name)
	mw := &workv1.ManifestWork{}
	require.NoError(t, fakeClient.Get(context.TODO(), types.NamespacedName{Name: mwName, Namespace: "cluster1"}, mw))

	var deployed unstructured.Unstructured
	require.NoError(t, json.Unmarshal(mw.Spec.Workload.Manifests[0].RawExtension.Raw, &deployed))
	assert.Equal(t, "openshift-gitops", deployed.GetNamespace(),
		"the ArgoCD CR's namespace must always match the GitOpsCluster's own (effective) namespace, "+
			"regardless of what the user wrote in the manifest")
}

func TestDeliverArgoCDCRManifestWorkInjectsAgentServerEndpointWhenAgentEnabled(t *testing.T) {
	scheme := testScheme(t)

	trueVal := true
	instance := &gitopsclusterV1beta1.GitOpsCluster{
		ObjectMeta: metav1.ObjectMeta{Name: "mc-gitops", Namespace: "openshift-gitops", Annotations: map[string]string{skipArgoCDPolicyAnnotation: "true"}},
		Spec: gitopsclusterV1beta1.GitOpsClusterSpec{
			GitOpsAddon: &gitopsclusterV1beta1.GitOpsAddonSpec{
				ArgoCDAgent: &gitopsclusterV1beta1.ArgoCDAgentSpec{
					Enabled:       &trueVal,
					ServerAddress: "principal.example.com",
					ServerPort:    "443",
				},
				ArgoCDCRManifestWork: &gitopsclusterV1beta1.ArgoCDCRManifestWorkSpec{
					Manifests: []runtime.RawExtension{
						rawExtensionFromObject(t, testArgoCDAgentCRObject("openshift-gitops", map[string]interface{}{})),
					},
				},
			},
		},
	}

	fakeClient := fake.NewClientBuilder().WithScheme(scheme).Build()
	reconciler := &ReconcileGitOpsCluster{Client: fakeClient}

	require.NoError(t, reconciler.DeliverArgoCDCRManifestWork(instance, []*spokeclusterv1.ManagedCluster{
		{ObjectMeta: metav1.ObjectMeta{Name: "cluster1"}},
	}))

	mwName := getArgoCDCRManifestWorkName(instance.Namespace, instance.Name)
	mw := &workv1.ManifestWork{}
	require.NoError(t, fakeClient.Get(context.TODO(), types.NamespacedName{Name: mwName, Namespace: "cluster1"}, mw))

	var deployed unstructured.Unstructured
	require.NoError(t, json.Unmarshal(mw.Spec.Workload.Manifests[0].RawExtension.Raw, &deployed))
	addr, _, _ := unstructured.NestedString(deployed.Object, "spec", "argoCDAgent", "agent", "client", "principalServerAddress")
	port, _, _ := unstructured.NestedString(deployed.Object, "spec", "argoCDAgent", "agent", "client", "principalServerPort")
	mode, _, _ := unstructured.NestedString(deployed.Object, "spec", "argoCDAgent", "agent", "client", "mode")
	assert.Equal(t, "principal.example.com", addr)
	assert.Equal(t, "443", port)
	assert.Equal(t, "managed", mode, "Mode left unset on the GitOpsCluster must default to managed, matching generateArgoCDSpec's Policy-path default")
}

func TestDeliverArgoCDCRManifestWorkInjectsExplicitAutonomousMode(t *testing.T) {
	scheme := testScheme(t)

	trueVal := true
	instance := &gitopsclusterV1beta1.GitOpsCluster{
		ObjectMeta: metav1.ObjectMeta{Name: "mc-gitops", Namespace: "openshift-gitops", Annotations: map[string]string{skipArgoCDPolicyAnnotation: "true"}},
		Spec: gitopsclusterV1beta1.GitOpsClusterSpec{
			GitOpsAddon: &gitopsclusterV1beta1.GitOpsAddonSpec{
				ArgoCDAgent: &gitopsclusterV1beta1.ArgoCDAgentSpec{
					Enabled:       &trueVal,
					ServerAddress: "principal.example.com",
					ServerPort:    "443",
					Mode:          "autonomous",
				},
				ArgoCDCRManifestWork: &gitopsclusterV1beta1.ArgoCDCRManifestWorkSpec{
					Manifests: []runtime.RawExtension{
						rawExtensionFromObject(t, testArgoCDAgentCRObject("openshift-gitops", map[string]interface{}{})),
					},
				},
			},
		},
	}

	fakeClient := fake.NewClientBuilder().WithScheme(scheme).Build()
	reconciler := &ReconcileGitOpsCluster{Client: fakeClient}

	require.NoError(t, reconciler.DeliverArgoCDCRManifestWork(instance, []*spokeclusterv1.ManagedCluster{
		{ObjectMeta: metav1.ObjectMeta{Name: "cluster1"}},
	}))

	mwName := getArgoCDCRManifestWorkName(instance.Namespace, instance.Name)
	mw := &workv1.ManifestWork{}
	require.NoError(t, fakeClient.Get(context.TODO(), types.NamespacedName{Name: mwName, Namespace: "cluster1"}, mw))

	var deployed unstructured.Unstructured
	require.NoError(t, json.Unmarshal(mw.Spec.Workload.Manifests[0].RawExtension.Raw, &deployed))
	mode, _, _ := unstructured.NestedString(deployed.Object, "spec", "argoCDAgent", "agent", "client", "mode")
	assert.Equal(t, "autonomous", mode)
}

func TestDeliverArgoCDCRManifestWorkSkipsInjectionWhenAgentDisabled(t *testing.T) {
	scheme := testScheme(t)

	instance := &gitopsclusterV1beta1.GitOpsCluster{
		ObjectMeta: metav1.ObjectMeta{Name: "mc-gitops", Namespace: "openshift-gitops", Annotations: map[string]string{skipArgoCDPolicyAnnotation: "true"}},
		Spec: gitopsclusterV1beta1.GitOpsClusterSpec{
			GitOpsAddon: &gitopsclusterV1beta1.GitOpsAddonSpec{
				// ArgoCDAgent intentionally nil: this is a plain, non-agent custom ArgoCD CR.
				ArgoCDCRManifestWork: &gitopsclusterV1beta1.ArgoCDCRManifestWorkSpec{
					Manifests: []runtime.RawExtension{
						rawExtensionFromObject(t, testArgoCDAgentCRObject("openshift-gitops", map[string]interface{}{})),
					},
				},
			},
		},
	}

	fakeClient := fake.NewClientBuilder().WithScheme(scheme).Build()
	reconciler := &ReconcileGitOpsCluster{Client: fakeClient}

	require.NoError(t, reconciler.DeliverArgoCDCRManifestWork(instance, []*spokeclusterv1.ManagedCluster{
		{ObjectMeta: metav1.ObjectMeta{Name: "cluster1"}},
	}))

	mwName := getArgoCDCRManifestWorkName(instance.Namespace, instance.Name)
	mw := &workv1.ManifestWork{}
	require.NoError(t, fakeClient.Get(context.TODO(), types.NamespacedName{Name: mwName, Namespace: "cluster1"}, mw))

	var deployed unstructured.Unstructured
	require.NoError(t, json.Unmarshal(mw.Spec.Workload.Manifests[0].RawExtension.Raw, &deployed))
	_, addrFound, _ := unstructured.NestedString(deployed.Object, "spec", "argoCDAgent", "agent", "client", "principalServerAddress")
	assert.False(t, addrFound, "server endpoint must not be injected when ArgoCDAgent is not enabled")
	_, modeFound, _ := unstructured.NestedString(deployed.Object, "spec", "argoCDAgent", "agent", "client", "mode")
	assert.False(t, modeFound, "mode must not be injected when ArgoCDAgent is not enabled")
}

func TestDeliverArgoCDCRManifestWorkRemovesStaleClusters(t *testing.T) {
	scheme := testScheme(t)

	instance := &gitopsclusterV1beta1.GitOpsCluster{
		ObjectMeta: metav1.ObjectMeta{
			Name:        "mc-gitops",
			Namespace:   "openshift-gitops",
			Annotations: map[string]string{skipArgoCDPolicyAnnotation: "true"},
		},
		Spec: gitopsclusterV1beta1.GitOpsClusterSpec{
			GitOpsAddon: &gitopsclusterV1beta1.GitOpsAddonSpec{
				ArgoCDCRManifestWork: &gitopsclusterV1beta1.ArgoCDCRManifestWorkSpec{
					Manifests: []runtime.RawExtension{rawExtensionFromObject(t, testArgoCDCRObject("openshift-gitops"))},
				},
			},
		},
	}

	fakeClient := fake.NewClientBuilder().WithScheme(scheme).Build()
	reconciler := &ReconcileGitOpsCluster{Client: fakeClient}

	// First deliver to two clusters.
	require.NoError(t, reconciler.DeliverArgoCDCRManifestWork(instance, []*spokeclusterv1.ManagedCluster{
		{ObjectMeta: metav1.ObjectMeta{Name: "cluster1"}},
		{ObjectMeta: metav1.ObjectMeta{Name: "cluster2"}},
	}))

	mwName := getArgoCDCRManifestWorkName(instance.Namespace, instance.Name)
	require.NoError(t, fakeClient.Get(context.TODO(), types.NamespacedName{Name: mwName, Namespace: "cluster2"}, &workv1.ManifestWork{}))

	// cluster2 is removed from the Placement on the next reconcile.
	require.NoError(t, reconciler.DeliverArgoCDCRManifestWork(instance, []*spokeclusterv1.ManagedCluster{
		{ObjectMeta: metav1.ObjectMeta{Name: "cluster1"}},
	}))

	require.NoError(t, fakeClient.Get(context.TODO(), types.NamespacedName{Name: mwName, Namespace: "cluster1"}, &workv1.ManifestWork{}))
	err := fakeClient.Get(context.TODO(), types.NamespacedName{Name: mwName, Namespace: "cluster2"}, &workv1.ManifestWork{})
	assert.Error(t, err, "stale ManifestWork for cluster2 should have been cleaned up")
}

func TestCleanupArgoCDCRManifestWorks(t *testing.T) {
	scheme := testScheme(t)

	instance := &gitopsclusterV1beta1.GitOpsCluster{
		ObjectMeta: metav1.ObjectMeta{
			Name:      "mc-gitops",
			Namespace: "openshift-gitops",
		},
	}

	mwName := getArgoCDCRManifestWorkName(instance.Namespace, instance.Name)

	existing := &workv1.ManifestWork{
		ObjectMeta: metav1.ObjectMeta{
			Name:      mwName,
			Namespace: "cluster1",
			Labels: map[string]string{
				argoCDCRManifestWorkGitOpsClusterNamespaceLabel: instance.Namespace,
				argoCDCRManifestWorkGitOpsClusterNameLabel:      instance.Name,
			},
		},
	}

	// A ManifestWork belonging to a DIFFERENT GitOpsCluster must never be touched.
	unrelated := &workv1.ManifestWork{
		ObjectMeta: metav1.ObjectMeta{
			Name:      "argocd-cr-other-ns-other-name",
			Namespace: "cluster1",
			Labels: map[string]string{
				argoCDCRManifestWorkGitOpsClusterNamespaceLabel: "other-ns",
				argoCDCRManifestWorkGitOpsClusterNameLabel:      "other-name",
			},
		},
	}

	fakeClient := fake.NewClientBuilder().WithScheme(scheme).WithObjects(existing, unrelated).Build()
	reconciler := &ReconcileGitOpsCluster{Client: fakeClient}

	reconciler.CleanupArgoCDCRManifestWorks(instance, nil)

	err := fakeClient.Get(context.TODO(), types.NamespacedName{Name: mwName, Namespace: "cluster1"}, &workv1.ManifestWork{})
	assert.Error(t, err, "ManifestWork should have been deleted")

	err = fakeClient.Get(context.TODO(), types.NamespacedName{Name: "argocd-cr-other-ns-other-name", Namespace: "cluster1"}, &workv1.ManifestWork{})
	assert.NoError(t, err, "unrelated GitOpsCluster's ManifestWork must not be deleted")
}

func TestCleanupArgoCDCRManifestWorksKeepsSelectedClusters(t *testing.T) {
	scheme := testScheme(t)

	instance := &gitopsclusterV1beta1.GitOpsCluster{
		ObjectMeta: metav1.ObjectMeta{
			Name:      "mc-gitops",
			Namespace: "openshift-gitops",
		},
	}

	mwName := getArgoCDCRManifestWorkName(instance.Namespace, instance.Name)

	labels := map[string]string{
		argoCDCRManifestWorkGitOpsClusterNamespaceLabel: instance.Namespace,
		argoCDCRManifestWorkGitOpsClusterNameLabel:      instance.Name,
	}

	keep := &workv1.ManifestWork{ObjectMeta: metav1.ObjectMeta{Name: mwName, Namespace: "cluster1", Labels: labels}}
	drop := &workv1.ManifestWork{ObjectMeta: metav1.ObjectMeta{Name: mwName, Namespace: "cluster2", Labels: labels}}

	fakeClient := fake.NewClientBuilder().WithScheme(scheme).WithObjects(keep, drop).Build()
	reconciler := &ReconcileGitOpsCluster{Client: fakeClient}

	reconciler.CleanupArgoCDCRManifestWorks(instance, map[string]bool{"cluster1": true})

	require.NoError(t, fakeClient.Get(context.TODO(), types.NamespacedName{Name: mwName, Namespace: "cluster1"}, &workv1.ManifestWork{}))

	err := fakeClient.Get(context.TODO(), types.NamespacedName{Name: mwName, Namespace: "cluster2"}, &workv1.ManifestWork{})
	assert.Error(t, err)
}

// TestCleanupArgoCDCRManifestWorksReturnsErrorWhileDeletionIsPending verifies that
// CleanupArgoCDCRManifestWorks reports an error (rather than silently succeeding) for a
// ManifestWork that has a finalizer - Delete only sets its deletionTimestamp, it is not actually
// gone, exactly like a real ManifestWork waiting on the OCM work-agent to undo its manifests on the
// managed cluster and clear the finalizer. A caller about to switch to Policy-based delivery relies
// on this to avoid both mechanisms being active at once.
func TestCleanupArgoCDCRManifestWorksReturnsErrorWhileDeletionIsPending(t *testing.T) {
	scheme := testScheme(t)

	instance := &gitopsclusterV1beta1.GitOpsCluster{
		ObjectMeta: metav1.ObjectMeta{
			Name:      "mc-gitops",
			Namespace: "openshift-gitops",
		},
	}

	mwName := getArgoCDCRManifestWorkName(instance.Namespace, instance.Name)

	existing := &workv1.ManifestWork{
		ObjectMeta: metav1.ObjectMeta{
			Name:       mwName,
			Namespace:  "cluster1",
			Finalizers: []string{"cluster.open-cluster-management.io/manifest-work-cleanup"},
			Labels: map[string]string{
				argoCDCRManifestWorkGitOpsClusterNamespaceLabel: instance.Namespace,
				argoCDCRManifestWorkGitOpsClusterNameLabel:      instance.Name,
			},
		},
	}

	fakeClient := fake.NewClientBuilder().WithScheme(scheme).WithObjects(existing).Build()
	reconciler := &ReconcileGitOpsCluster{Client: fakeClient}

	err := reconciler.CleanupArgoCDCRManifestWorks(instance, nil)
	require.Error(t, err, "deletion is only pending (finalizer present) - this must not be reported as success")
	assert.Contains(t, err.Error(), "still exists")

	// The ManifestWork itself must still exist (with its deletionTimestamp set), confirming the
	// fake client's finalizer semantics are actually what this test exercises.
	stillThere := &workv1.ManifestWork{}
	require.NoError(t, fakeClient.Get(context.TODO(), types.NamespacedName{Name: mwName, Namespace: "cluster1"}, stillThere))
	assert.NotNil(t, stillThere.DeletionTimestamp)
}

// TestDeliverAndCleanupArgoCDCRManifestWorkWithLongGitOpsClusterName guards against a label-value
// regression: a GitOpsCluster name can be up to 253 characters (the standard Kubernetes object name
// limit), but Kubernetes caps label VALUES at 63 characters. The fake client used throughout this
// file does not enforce that limit (a real API server would reject the Create/Update outright), so
// this test can't observe the original failure directly - what it guards is the fix staying
// internally consistent: whatever ownerLabelValue derives when DeliverArgoCDCRManifestWork writes
// the ownership labels must be the exact value CleanupArgoCDCRManifestWorks's label-based List later
// matches on, and that derived value must itself be a valid label value.
func TestDeliverAndCleanupArgoCDCRManifestWorkWithLongGitOpsClusterName(t *testing.T) {
	scheme := testScheme(t)

	longName := strings.Repeat("a", 200)

	instance := &gitopsclusterV1beta1.GitOpsCluster{
		ObjectMeta: metav1.ObjectMeta{
			Name:        longName,
			Namespace:   "openshift-gitops",
			Annotations: map[string]string{skipArgoCDPolicyAnnotation: "true"},
		},
		Spec: gitopsclusterV1beta1.GitOpsClusterSpec{
			GitOpsAddon: &gitopsclusterV1beta1.GitOpsAddonSpec{
				ArgoCDCRManifestWork: &gitopsclusterV1beta1.ArgoCDCRManifestWorkSpec{
					Manifests: []runtime.RawExtension{rawExtensionFromObject(t, testArgoCDCRObject("openshift-gitops"))},
				},
			},
		},
	}

	fakeClient := fake.NewClientBuilder().WithScheme(scheme).Build()
	reconciler := &ReconcileGitOpsCluster{Client: fakeClient}

	require.NoError(t, reconciler.DeliverArgoCDCRManifestWork(instance, []*spokeclusterv1.ManagedCluster{
		{ObjectMeta: metav1.ObjectMeta{Name: "cluster1"}},
	}))

	mwName := getArgoCDCRManifestWorkName(instance.Namespace, instance.Name)
	mw := &workv1.ManifestWork{}
	require.NoError(t, fakeClient.Get(context.TODO(), types.NamespacedName{Name: mwName, Namespace: "cluster1"}, mw))

	nameLabel := mw.Labels[argoCDCRManifestWorkGitOpsClusterNameLabel]
	assert.LessOrEqual(t, len(nameLabel), labelValueMaxLength)
	assert.Empty(t, validation.IsValidLabelValue(nameLabel))

	// Dropping the cluster from the Placement must still find and delete this ManifestWork by its
	// (derived) ownership labels, even though instance.Name is 200 characters long.
	reconciler.CleanupArgoCDCRManifestWorks(instance, map[string]bool{})

	err := fakeClient.Get(context.TODO(), types.NamespacedName{Name: mwName, Namespace: "cluster1"}, &workv1.ManifestWork{})
	assert.Error(t, err, "ManifestWork for a long-named GitOpsCluster should still be found and deleted by its ownership labels")
}
