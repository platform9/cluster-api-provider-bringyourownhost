// Copyright 2021 VMware, Inc. All Rights Reserved.
// Copyright 2026 Platform9, Inc. All Rights Reserved.
// SPDX-License-Identifier: Apache-2.0

package v1beta1

import (
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	clusterv1beta1 "sigs.k8s.io/cluster-api/api/core/v1beta1" //nolint:staticcheck // stays on the v1beta1 schema until the v1beta2 contract is adopted (KAAP-2449)
	clusterv1 "sigs.k8s.io/cluster-api/api/core/v1beta2"
)

const (
	// ClusterFinalizer allows ReconcileByoCluster to clean up Byo
	// resources associated with ByoCluster before removing it from the
	// API server.
	ClusterFinalizer = "byocluster.infrastructure.cluster.x-k8s.io"
)

// ByoClusterSpec defines the desired state of ByoCluster
type ByoClusterSpec struct {
	// ControlPlaneEndpoint represents the endpoint used to communicate with the control plane.
	// +optional
	ControlPlaneEndpoint APIEndpoint `json:"controlPlaneEndpoint"`

	// BundleLookupBaseRegistry is the base Registry URL that is used for pulling byoh bundle images,
	// if not set, the default will be set to https://quay.io/platform9
	// +optional
	BundleLookupBaseRegistry string `json:"bundleLookupBaseRegistry,omitempty"`
}

// ByoClusterInitialization represents the initialization status of the cluster.
type ByoClusterInitialization struct {
	// Provisioned is set to true when the initial provisioning of the cluster infrastructure is completed.
	// The value of this field is never updated after provisioning is completed.
	// +optional
	Provisioned bool `json:"provisioned,omitempty"`
}

// ByoClusterStatus defines the observed state of ByoCluster
type ByoClusterStatus struct {
	// Ready is true when the cluster infrastructure is ready.
	//
	// Deprecated: This field is deprecated and will be removed in a future API version.
	// Use status.initialization.provisioned instead.
	// +optional
	Ready bool `json:"ready,omitempty"`

	// Initialization contains information about the initialization status of the cluster.
	// +optional
	Initialization *ByoClusterInitialization `json:"initialization,omitempty"`

	// Conditions defines current service state of the ByoCluster.
	// +optional
	Conditions clusterv1.Conditions `json:"conditions,omitempty"`

	// FailureDomains is a list of failure domain objects synced from the infrastructure provider.
	FailureDomains clusterv1beta1.FailureDomains `json:"failureDomains,omitempty"`

	// V1Beta2 groups the status fields that Cluster API reads under the v1beta2 contract.
	// +optional
	V1Beta2 *ByoClusterV1Beta2Status `json:"v1beta2,omitempty"`
}

// ByoClusterV1Beta2Status groups the status fields that Cluster API reads under the v1beta2 contract.
type ByoClusterV1Beta2Status struct {
	// Conditions represents the observations of a ByoCluster's current state.
	// Known condition types are Ready and Paused.
	// +optional
	// +listType=map
	// +listMapKey=type
	// +kubebuilder:validation:MaxItems=32
	Conditions []metav1.Condition `json:"conditions,omitempty"`
}

// APIEndpoint represents a reachable Kubernetes API endpoint.
type APIEndpoint struct {
	// Host is the hostname on which the API server is serving.
	Host string `json:"host"`

	// Port is the port on which the API server is serving.
	Port int32 `json:"port"`
}

//+kubebuilder:object:root=true
//+kubebuilder:resource:path=byoclusters,scope=Namespaced,shortName=byoc
//+kubebuilder:subresource:status
//+kubebuilder:printcolumn:name="READY",type=string,JSONPath=".status.ready",description="Indicates if the ByoCluster is ready"
//+kubebuilder:printcolumn:name="AGE",type=date,JSONPath=".metadata.creationTimestamp"

// ByoCluster is the Schema for the byoclusters API
type ByoCluster struct {
	metav1.TypeMeta   `json:",inline"`
	metav1.ObjectMeta `json:"metadata,omitempty"`

	Spec   ByoClusterSpec   `json:"spec,omitempty"`
	Status ByoClusterStatus `json:"status,omitempty"`
}

// GetV1Beta1Conditions gets the condition for the ByoCluster status
func (byoCluster *ByoCluster) GetV1Beta1Conditions() clusterv1.Conditions {
	return byoCluster.Status.Conditions
}

// SetV1Beta1Conditions sets the conditions for the ByoCluster status
func (byoCluster *ByoCluster) SetV1Beta1Conditions(conditions clusterv1.Conditions) {
	byoCluster.Status.Conditions = conditions
}

// GetConditions returns the v1beta2 conditions of the ByoCluster.
func (byoCluster *ByoCluster) GetConditions() []metav1.Condition {
	if byoCluster.Status.V1Beta2 == nil {
		return nil
	}
	return byoCluster.Status.V1Beta2.Conditions
}

// SetConditions sets the v1beta2 conditions of the ByoCluster.
func (byoCluster *ByoCluster) SetConditions(conditions []metav1.Condition) {
	if byoCluster.Status.V1Beta2 == nil {
		byoCluster.Status.V1Beta2 = &ByoClusterV1Beta2Status{}
	}
	byoCluster.Status.V1Beta2.Conditions = conditions
}

//+kubebuilder:object:root=true

// ByoClusterList contains a list of ByoCluster
type ByoClusterList struct {
	metav1.TypeMeta `json:",inline"`
	metav1.ListMeta `json:"metadata,omitempty"`
	Items           []ByoCluster `json:"items"`
}

func init() {
	SchemeBuilder.Register(&ByoCluster{}, &ByoClusterList{})
}
