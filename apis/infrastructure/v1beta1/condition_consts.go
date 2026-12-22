// Copyright 2021 VMware, Inc. All Rights Reserved.
// Copyright 2026 Platform9, Inc. All Rights Reserved.
// SPDX-License-Identifier: Apache-2.0

package v1beta1

import clusterv1 "sigs.k8s.io/cluster-api/api/core/v1beta2"

// Conditions and Reasons defined on BYOHost
const (
	// K8sNodeBootstrapSucceeded documents if the node is successfully bootstrapped by kubeadm
	// This condition is managed by the host agent. and it could be always true
	// if the host is unmanaged; instead, in case of managed host, it depends
	// on the node currently being hosting a ByoMachine or not.
	K8sNodeBootstrapSucceeded clusterv1.ConditionType = "K8sNodeBootstrapSucceeded"

	// K8sComponentsInstallationSucceeded documents if the required Kubernetes
	// components are currently installed on the node.
	K8sComponentsInstallationSucceeded clusterv1.ConditionType = "K8sComponentsInstallationSucceeded"

	// WaitingForMachineRefReason indicates when a ByoHost is registered into a capacity pool and
	// waiting for a byohost.Status.MachineRef to be assigned
	WaitingForMachineRefReason = "WaitingForMachineRefToBeAssigned"

	// BootstrapDataSecretUnavailableReason indicates that the bootstrap provider is yet to provide the
	// secret that contains bootstrap information
	// This secret is available on byohost.Spec.BootstrapSecret field
	BootstrapDataSecretUnavailableReason = "BootstrapDataSecretUnavailable"

	// K8sInstallationSecretUnavailableReason indicates that the installer controller is yet to provide the
	// secret that contains installation and uninstallation scripts
	// This secret is available on byohost.Spec.K8sInstallationSecret field
	K8sInstallationSecretUnavailableReason = "K8sInstallationSecretUnavailable"

	// CleanK8sDirectoriesFailedReason indicates that clean k8s directories failed for some reason, please
	// delete it manually for reconcile to proceed.
	// The cleaned directories are /run/kubeadm and /etc/cni/net.d
	CleanK8sDirectoriesFailedReason = "CleanK8sDirectoriesFailed"

	// CloudInitExecutionFailedReason indicates that cloudinit failed to parse and execute the directives
	// that are part of the cloud-config file
	CloudInitExecutionFailedReason = "CloudInitExecutionFailed"

	// K8sNodeAbsentReason indicates that the node is not a Kubernetes node
	// This is usually set after executing kubeadm reset on the node
	K8sNodeAbsentReason = "K8sNodeAbsent"

	// K8sComponentsInstallingReason indicates that the k8s components are being
	// downloaded and installed
	// TODO unused, remove it
	K8sComponentsInstallingReason = "K8sComponentsInstalling"

	// K8sComponentsInstallationFailedReason indicates that the installer failed to install all the
	// k8s components on this host
	K8sComponentsInstallationFailedReason = "K8sComponentsInstallationFailed"

	// AgentUpgradeSucceeded documents whether the most recently attempted
	// management-cluster-directed agent upgrade (ByoHostSpec.DesiredAgent)
	// on this host succeeded. Marked False with a specific reason on
	// failure. A successful upgrade itself never marks this True directly
	// — it re-execs into the new binary and never returns to this
	// reconcile tick — so this is instead cleared back to True on the
	// *next* tick, once Status.AgentVersion has converged with
	// DesiredAgent.Version.
	AgentUpgradeSucceeded clusterv1.ConditionType = "AgentUpgradeSucceeded"

	// AgentPackagePullFailedReason indicates `imgpkg pull` of
	// DesiredAgent.PackageURL failed.
	AgentPackagePullFailedReason = "AgentPackagePullFailed"

	// PackageBundleInvalidReason indicates the OCI bundle pulled from
	// DesiredAgent.PackageURL did not contain exactly one .deb/.rpm file
	// matching this host's package family (HostOSFamilyLabel).
	PackageBundleInvalidReason = "PackageBundleInvalid"

	// PackageChecksumMismatchReason indicates the extracted .deb/.rpm did not
	// match DesiredAgent.PackageChecksum.
	PackageChecksumMismatchReason = "PackageChecksumMismatch"

	// PackageInstallFailedReason indicates dpkg/rpm exited non-zero while
	// installing the extracted artifact.
	PackageInstallFailedReason = "PackageInstallFailed"
)

// Conditions and Reasons defined on BYOMachine
const (

	// BYOHostReady documents the k8s node is ready and can take on workloads
	BYOHostReady clusterv1.ConditionType = "BYOHostReady"

	// WaitingForClusterInfrastructureReason indicates the cluster that the ByoMachine belongs to
	// is waiting to be owned by the corresponding CAPI Cluster
	WaitingForClusterInfrastructureReason = "WaitingForClusterInfrastructure"

	// WaitingForBootstrapDataSecretReason indicates that the bootstrap provider is yet to provide the
	// secret that contains bootstrap information
	// This secret is available on Machine.Spec.Bootstrap.DataSecretName
	WaitingForBootstrapDataSecretReason = "WaitingForBootstrapDataSecret"

	// BYOHostsUnavailableReason indicates that no byohosts are available in the capacity pool
	BYOHostsUnavailableReason = "BYOHostsUnavailable"

	// InstallationSecretNotAvailableReason indicates that the installation secret is not yet
	// generated for a given BYOMachine
	InstallationSecretNotAvailableReason = "InstallationSecretNotAvailable"
)

// Conditions and Reasons defined on ByoHost, set by the management-cluster
// ByoHostReconciler based on agent heartbeats — as opposed to the ByoHost
// conditions above, which are set by the host agent itself.
const (
	// AgentConnected reports whether the host agent has written a heartbeat
	// (ByoHost.Status.LastHeartbeatTime) within HeartbeatTimeoutPeriod.
	AgentConnected clusterv1.ConditionType = "AgentConnected"

	// HeartbeatTimeoutReason is used when a heartbeat has not been received
	// within HeartbeatTimeoutPeriod (or has never been received at all).
	//
	// IMPORTANT: always pass a static message to conditions.MarkFalse for
	// this reason — never a dynamic message (e.g. embedding elapsed time).
	// conditions.Set's hasSameState check compares Message too, so a
	// dynamic message would make every reconcile look like a real state
	// change, defeating patch.Helper's no-op diffing and causing a real
	// write every HeartbeatTimeoutPeriod even while steadily disconnected.
	HeartbeatTimeoutReason = "HeartbeatTimeout"
)

// Reasons for the v1beta2 Ready condition on ByoMachine and ByoCluster.
const (
	// ByoMachineReadyReason is used on ByoMachine Ready when BYOHostReady is True without a reason.
	ByoMachineReadyReason = "Ready"

	// ByoMachineNotReadyReason is used on ByoMachine Ready when BYOHostReady is not True and has no reason.
	ByoMachineNotReadyReason = "NotReady"

	// ByoMachineReadyNotYetReportedReason is used on ByoMachine Ready while BYOHostReady is not set.
	ByoMachineReadyNotYetReportedReason = "NotYetReported"

	// ByoClusterProvisionedReason is used on ByoCluster Ready when the cluster infrastructure is provisioned.
	ByoClusterProvisionedReason = "Provisioned"

	// ByoClusterNotProvisionedReason is used on ByoCluster Ready until the cluster infrastructure is provisioned.
	ByoClusterNotProvisionedReason = "NotProvisioned"
)

// Reasons common to all Byo Resources
const (
	// ClusterOrResourcePausedReason indicates that either
	// Spec.Paused field on the cluster is set to true
	// or the resource is marked with Paused annotation
	//
	// Deprecated: no longer set; pause is reported through the v1beta2 Paused condition. Kept for API compatibility.
	ClusterOrResourcePausedReason = "ClusterOrResourcePaused"
)
