// Copyright 2021 VMware, Inc. All Rights Reserved.
// Copyright 2026 Platform9, Inc. All Rights Reserved.
// SPDX-License-Identifier: Apache-2.0

package v1beta1

import (
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	clusterv1 "sigs.k8s.io/cluster-api/api/core/v1beta2"
)

const (
	// MachineFinalizer allows ReconcileByoMachine to clean up Byo
	// resources associated with ByoMachine before removing it from the
	// API Server.
	MachineFinalizer = "byomachine.infrastructure.cluster.x-k8s.io"
)

// ByoMachineSpec defines the desired state of ByoMachine
type ByoMachineSpec struct {
	// Label Selector to choose the byohost
	Selector *metav1.LabelSelector `json:"selector,omitempty"`

	ProviderID string `json:"providerID,omitempty"`

	// InstallerRef is an optional reference to a installer-specific resource that holds
	// the details of InstallationSecret to be used to install BYOH Bundle.
	// +optional
	InstallerRef *corev1.ObjectReference `json:"installerRef,omitempty"`
}

// NetworkStatus provides information about one of a VM's networks.
type NetworkStatus struct {
	// Connected is a flag that indicates whether this network is currently
	// connected to the VM.
	Connected bool `json:"connected,omitempty"`

	// IPAddrs is one or more IP addresses reported by vm-tools.
	// +optional
	IPAddrs []string `json:"ipAddrs,omitempty"`

	// MACAddr is the MAC address of the network device.
	MACAddr string `json:"macAddr"`

	// NetworkInterfaceName is the name of the network interface.
	// +optional
	NetworkInterfaceName string `json:"networkInterfaceName,omitempty"`

	// IsDefault is a flag that indicates whether this interface name is where
	// the default gateway sit on.
	IsDefault bool `json:"isDefault,omitempty"`
}

// ByoMachineInitialization represents the initialization status of the machine.
type ByoMachineInitialization struct {
	// Provisioned is set to true when the initial provisioning of the machine infrastructure is completed.
	// The value of this field is never updated after provisioning is completed.
	// +optional
	Provisioned bool `json:"provisioned,omitempty"`
}

// ByoMachineStatus defines the observed state of ByoMachine
type ByoMachineStatus struct {
	// INSERT ADDITIONAL STATUS FIELD - define observed state of cluster
	// Important: Run "make" to regenerate code after modifying this file

	// HostInfo has the attached host platform details.
	// +optional
	HostInfo HostInfo `json:"hostinfo,omitempty"`

	// Ready is true when the machine infrastructure is ready.
	//
	// Deprecated: This field is deprecated and will be removed in a future API version.
	// Use status.initialization.provisioned instead.
	// +optional
	Ready bool `json:"ready"`

	// Initialization contains information about the initialization status of the machine.
	// +optional
	Initialization *ByoMachineInitialization `json:"initialization,omitempty"`

	// Conditions defines current service state of the BYOMachine.
	// +optional
	Conditions clusterv1.Conditions `json:"conditions,omitempty"`

	// V1Beta2 groups the status fields that Cluster API reads under the v1beta2 contract.
	// +optional
	V1Beta2 *ByoMachineV1Beta2Status `json:"v1beta2,omitempty"`
}

// ByoMachineV1Beta2Status groups the status fields that Cluster API reads under the v1beta2 contract.
type ByoMachineV1Beta2Status struct {
	// Conditions represents the observations of a ByoMachine's current state.
	// Known condition types are Ready and Paused.
	// +optional
	// +listType=map
	// +listMapKey=type
	// +kubebuilder:validation:MaxItems=32
	Conditions []metav1.Condition `json:"conditions,omitempty"`
}

//+kubebuilder:object:root=true
//+kubebuilder:resource:path=byomachines,scope=Namespaced,shortName=byom
//+kubebuilder:subresource:status

// ByoMachine is the Schema for the byomachines API
type ByoMachine struct {
	metav1.TypeMeta   `json:",inline"`
	metav1.ObjectMeta `json:"metadata,omitempty"`

	Spec   ByoMachineSpec   `json:"spec,omitempty"`
	Status ByoMachineStatus `json:"status,omitempty"`
}

//+kubebuilder:object:root=true

// ByoMachineList contains a list of ByoMachine
type ByoMachineList struct {
	metav1.TypeMeta `json:",inline"`
	metav1.ListMeta `json:"metadata,omitempty"`
	Items           []ByoMachine `json:"items"`
}

func init() {
	SchemeBuilder.Register(&ByoMachine{}, &ByoMachineList{})
}

// GetV1Beta1Conditions returns the conditions of ByoMachine status
func (byoMachine *ByoMachine) GetV1Beta1Conditions() clusterv1.Conditions {
	return byoMachine.Status.Conditions
}

// SetV1Beta1Conditions sets the conditions of ByoMachine status
func (byoMachine *ByoMachine) SetV1Beta1Conditions(conditions clusterv1.Conditions) {
	byoMachine.Status.Conditions = conditions
}

// GetConditions returns the v1beta2 conditions of the ByoMachine.
func (byoMachine *ByoMachine) GetConditions() []metav1.Condition {
	if byoMachine.Status.V1Beta2 == nil {
		return nil
	}
	return byoMachine.Status.V1Beta2.Conditions
}

// SetConditions sets the v1beta2 conditions of the ByoMachine.
func (byoMachine *ByoMachine) SetConditions(conditions []metav1.Condition) {
	if byoMachine.Status.V1Beta2 == nil {
		byoMachine.Status.V1Beta2 = &ByoMachineV1Beta2Status{}
	}
	byoMachine.Status.V1Beta2.Conditions = conditions
}
