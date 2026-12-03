// Copyright 2022 VMware, Inc. All Rights Reserved.
// Copyright 2026 Platform9, Inc. All Rights Reserved.
// SPDX-License-Identifier: Apache-2.0

// nolint: testpackage
package e2e

import (
	"context"
	"fmt"

	"github.com/moby/moby/client"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	corev1 "k8s.io/api/core/v1"
	"sigs.k8s.io/cluster-api/test/framework"
	"sigs.k8s.io/cluster-api/test/framework/clusterctl"
	"sigs.k8s.io/cluster-api/util"
)

var _ = Describe("Clusterclass upgrade test [K8s-Upgrade-ClusterClass]", func() {

	var (
		ctx                 context.Context
		specName            = "upgrade"
		namespace           *corev1.Namespace
		cancelWatches       context.CancelFunc
		clusterResources    *clusterctl.ApplyClusterTemplateAndWaitResult
		byoHostCapacityPool = 4
		dockerClient        *client.Client
		hosts               []byoHostHandle
		allAgentLogFiles    []string
	)

	BeforeEach(func() {
		ctx, namespace, cancelWatches, clusterResources = commonSpecSetup(specName)
	})

	It("Should successfully upgrade cluster", func() {
		clusterName := fmt.Sprintf("%s-%s", specName, util.RandomString(6))
		var err error
		dockerClient, err = client.New(client.FromEnv)
		Expect(err).NotTo(HaveOccurred())

		By("Creating byohost capacity pool containing 4 docker hosts")
		hosts, err = spinUpByoHosts(ctx, dockerClient, namespace.Name, byoHostCapacityPool)
		Expect(err).NotTo(HaveOccurred())
		for _, host := range hosts {
			defer host.StopLog()
			allAgentLogFiles = append(allAgentLogFiles, host.LogFilePath)
		}

		By("creating a workload cluster with one control plane node and one worker node")

		setControlPlaneIP(ctx, dockerClient)
		applyClusterAndWait(ctx, namespace.Name, clusterName, specName, upgradeTargets.from, "topology", 1, 1, clusterResources)

		// The framework only sets variables the Cluster already has, so without these two the patches never run.
		variableNames := make([]string, 0, len(clusterResources.Cluster.Spec.Topology.Variables))
		for _, variable := range clusterResources.Cluster.Spec.Topology.Variables {
			variableNames = append(variableNames, variable.Name)
		}
		Expect(variableNames).To(ContainElements("etcdImageTag", "coreDNSImageTag"),
			"cluster topology must define etcdImageTag and coreDNSImageTag, or the upgrade waits pass on kubeadm defaults")

		By("Upgrading the control plane")
		framework.UpgradeClusterTopologyAndWaitForUpgrade(ctx, framework.UpgradeClusterTopologyAndWaitForUpgradeInput{
			ClusterProxy:                         bootstrapClusterProxy,
			Cluster:                              clusterResources.Cluster,
			ControlPlane:                         clusterResources.ControlPlane,
			MachineDeployments:                   clusterResources.MachineDeployments,
			KubernetesUpgradeVersion:             upgradeTargets.to,
			EtcdImageTag:                         upgradeTargets.etcd,
			DNSImageTag:                          upgradeTargets.coreDNS,
			WaitForControlPlaneToBeUpgraded:      e2eConfig.GetIntervals(specName, "wait-machine-upgrade"),
			WaitForMachineDeploymentToBeUpgraded: e2eConfig.GetIntervals(specName, "wait-machine-upgrade"),
			WaitForKubeProxyUpgrade:              e2eConfig.GetIntervals(specName, "wait-machine-upgrade"),
			WaitForDNSUpgrade:                    e2eConfig.GetIntervals(specName, "wait-machine-upgrade"),
			WaitForEtcdUpgrade:                   e2eConfig.GetIntervals(specName, "wait-machine-upgrade"),
		})

		// The framework waits pass on kubeadm defaults alone, so check the ClusterClass patches rendered the tags.
		By("Checking the ClusterClass patches set the etcd and CoreDNS image tags")
		controlPlane := framework.GetKubeadmControlPlaneByCluster(ctx, framework.GetKubeadmControlPlaneByClusterInput{
			Lister:      bootstrapClusterProxy.GetClient(),
			ClusterName: clusterResources.Cluster.Name,
			Namespace:   namespace.Name,
		})
		Expect(controlPlane).NotTo(BeNil(), "no KubeadmControlPlane found for cluster %s", clusterResources.Cluster.Name)
		clusterConfiguration := controlPlane.Spec.KubeadmConfigSpec.ClusterConfiguration
		Expect(clusterConfiguration.Etcd.Local.ImageTag).To(Equal(upgradeTargets.etcd),
			"KubeadmControlPlane etcd imageTag was not patched from the etcdImageTag variable")
		Expect(clusterConfiguration.DNS.ImageTag).To(Equal(upgradeTargets.coreDNS),
			"KubeadmControlPlane dns imageTag was not patched from the coreDNSImageTag variable")

		By("Waiting until nodes are ready")
		workloadProxy := bootstrapClusterProxy.GetWorkloadCluster(ctx, namespace.Name, clusterResources.Cluster.Name)
		workloadClient := workloadProxy.GetClient()
		framework.WaitForNodesReady(ctx, framework.WaitForNodesReadyInput{
			Lister:            workloadClient,
			KubernetesVersion: upgradeTargets.to,
			Count:             int(clusterResources.ExpectedTotalNodes()),
			WaitForNodesReady: e2eConfig.GetIntervals(specName, "wait-nodes-ready"),
		})
	})
	JustAfterEach(func() {
		if CurrentSpecReport().Failed() {
			ShowInfo(allAgentLogFiles)
		}
	})

	AfterEach(func() {
		// Dumps all the resources in the spec namespace, then cleanups the cluster object and the spec namespace itself.
		dumpSpecResourcesAndCleanup(ctx, specName, bootstrapClusterProxy, artifactFolder, namespace, cancelWatches, clusterResources.Cluster, e2eConfig.GetIntervals, skipCleanup)

		teardownByoHosts(ctx, dockerClient, hosts)
	})
})
