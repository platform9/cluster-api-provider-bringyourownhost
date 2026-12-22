// Copyright 2022 VMware, Inc. All Rights Reserved.
// Copyright 2026 Platform9, Inc. All Rights Reserved.
// SPDX-License-Identifier: Apache-2.0

// nolint: testpackage
package e2e

import (
	"context"
	"fmt"
	"time"

	"github.com/moby/moby/client"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	infrastructurev1beta1 "github.com/platform9/cluster-api-provider-bringyourownhost/apis/infrastructure/v1beta1"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	clusterv1 "sigs.k8s.io/cluster-api/api/core/v1beta2"
	"sigs.k8s.io/cluster-api/test/framework/clusterctl"
	"sigs.k8s.io/cluster-api/util"
	ctrlclient "sigs.k8s.io/controller-runtime/pkg/client"
)

// creating a workload cluster
// This test is meant to provide a first, fast signal to detect regression; it is recommended to use it as a PR blocker test.
var _ = Describe("When BYOH joins existing cluster [Cluster-Class]", func() {

	var (
		ctx              context.Context
		specName         = "quick-start"
		namespace        *corev1.Namespace
		clusterName      string
		cancelWatches    context.CancelFunc
		clusterResources *clusterctl.ApplyClusterTemplateAndWaitResult
		dockerClient     *client.Client
		err              error
		hosts            []byoHostHandle
		agentLogFile1    string
		agentLogFile2    string
		byoHostName1     string
		byoHostName2     string
	)

	BeforeEach(func() {
		ctx, namespace, cancelWatches, clusterResources = commonSpecSetup(specName)
	})

	It("Should create a workload cluster and hold a ByoCluster delete until its ByoMachines are gone", func() {
		clusterName = fmt.Sprintf("%s-%s", specName, util.RandomString(6))

		dockerClient, err = client.New(client.FromEnv)
		Expect(err).NotTo(HaveOccurred())

		hosts, err = spinUpByoHosts(ctx, dockerClient, namespace.Name, 2)
		Expect(err).NotTo(HaveOccurred())
		for _, host := range hosts {
			defer host.StopLog()
		}
		byoHostName1, agentLogFile1 = hosts[0].Name, hosts[0].LogFilePath
		byoHostName2, agentLogFile2 = hosts[1].Name, hosts[1].LogFilePath

		setControlPlaneIP(ctx, dockerClient)
		applyClusterAndWait(ctx, namespace.Name, clusterName, specName, e2eConfig.GetVariableOrEmpty(KubernetesVersion), "topology", 1, 1, clusterResources)

		By("Checking the ByoHost conditions reflect a successful join")
		for _, byoHostName := range []string{byoHostName1, byoHostName2} {
			AssertByoHostConditionsTrue(ctx, bootstrapClusterProxy, namespace.Name, byoHostName, specName,
				infrastructurev1beta1.AgentConnected,
				infrastructurev1beta1.K8sComponentsInstallationSucceeded,
				infrastructurev1beta1.K8sNodeBootstrapSucceeded,
			)
		}

		By("Reading the ByoCluster that the topology created for the Cluster")
		mgmtClient := bootstrapClusterProxy.GetClient()
		cluster := &clusterv1.Cluster{}
		err = mgmtClient.Get(ctx, ctrlclient.ObjectKeyFromObject(clusterResources.Cluster), cluster)
		Expect(err).NotTo(HaveOccurred(), "the workload Cluster should be readable after it is created")

		byoCluster := &unstructured.Unstructured{}
		byoCluster.SetGroupVersionKind(infrastructurev1beta1.GroupVersion.WithKind(cluster.Spec.InfrastructureRef.Kind))
		byoClusterKey := ctrlclient.ObjectKey{
			Namespace: cluster.Namespace,
			Name:      cluster.Spec.InfrastructureRef.Name,
		}
		err = mgmtClient.Get(ctx, byoClusterKey, byoCluster)
		Expect(err).NotTo(HaveOccurred(), "the Cluster infrastructureRef should point at an existing ByoCluster")
		Expect(byoCluster.GetName()).NotTo(Equal(cluster.Name), "the ByoCluster name should differ from the Cluster name, or the delete wait is not exercised")

		_, endpointFound, err := unstructured.NestedFieldNoCopy(byoCluster.Object, "spec", "controlPlaneEndpoint")
		Expect(err).NotTo(HaveOccurred(), "the ByoCluster spec should be readable")
		Expect(endpointFound).To(BeFalse(), "the ByoCluster should have no controlPlaneEndpoint when the endpoint is set on the Cluster")

		By("Checking the finalizer is stored on a ByoCluster without a control plane endpoint")
		Eventually(func(g Gomega) {
			current := byoCluster.DeepCopy()
			err = mgmtClient.Get(ctx, byoClusterKey, current)
			g.Expect(err).NotTo(HaveOccurred(), "the ByoCluster should be readable")
			g.Expect(current.GetFinalizers()).To(ContainElement(infrastructurev1beta1.ClusterFinalizer), "the finalizer was not stored on a ByoCluster without a controlPlaneEndpoint")
		}, "1m", "2s").Should(Succeed())

		byoMachineListOptions := []ctrlclient.ListOption{
			ctrlclient.InNamespace(cluster.Namespace),
			ctrlclient.MatchingLabels{clusterv1.ClusterNameLabel: cluster.Name},
		}
		byoMachines := &infrastructurev1beta1.ByoMachineList{}
		err = mgmtClient.List(ctx, byoMachines, byoMachineListOptions...)
		Expect(err).NotTo(HaveOccurred(), "ByoMachines should be listable by the Cluster name label")
		Expect(byoMachines.Items).NotTo(BeEmpty(), "ByoMachines labeled with the Cluster name should exist, or the delete wait has nothing to wait for")

		By("Deleting the ByoCluster directly and checking it is held while ByoMachines exist")
		byoClusterUID := byoCluster.GetUID()
		err = mgmtClient.Delete(ctx, byoCluster.DeepCopy())
		Expect(err).NotTo(HaveOccurred(), "the ByoCluster delete request should be accepted")

		// The window covers several of the controller's delete requeues.
		Consistently(func(g Gomega) {
			current := &unstructured.Unstructured{}
			current.SetGroupVersionKind(byoCluster.GroupVersionKind())
			err = mgmtClient.Get(ctx, byoClusterKey, current)
			g.Expect(err).NotTo(HaveOccurred(), "the ByoCluster was removed while ByoMachines still exist")
			g.Expect(current.GetUID()).To(Equal(byoClusterUID), "the ByoCluster was replaced while ByoMachines still exist")
			g.Expect(current.GetDeletionTimestamp()).NotTo(BeNil(), "the ByoCluster lost its deletionTimestamp")
			g.Expect(current.GetFinalizers()).To(ContainElement(infrastructurev1beta1.ClusterFinalizer), "the finalizer was removed while ByoMachines still exist")

			remaining := &infrastructurev1beta1.ByoMachineList{}
			err = mgmtClient.List(ctx, remaining, byoMachineListOptions...)
			g.Expect(err).NotTo(HaveOccurred(), "ByoMachines should be listable")
			g.Expect(remaining.Items).NotTo(BeEmpty(), "the ByoMachines disappeared, so the ByoCluster delete wait was not exercised")
		}, 40*time.Second, 2*time.Second).Should(Succeed())

		By("Deleting the Cluster and waiting for the ByoCluster and ByoMachines to go with it")
		err = mgmtClient.Delete(ctx, cluster)
		Expect(err).NotTo(HaveOccurred(), "the Cluster delete request should be accepted")

		Eventually(func(g Gomega) {
			err = mgmtClient.Get(ctx, ctrlclient.ObjectKeyFromObject(cluster), &clusterv1.Cluster{})
			g.Expect(apierrors.IsNotFound(err)).To(BeTrue(), "the Cluster was not deleted: %v", err)
			err = mgmtClient.Get(ctx, byoClusterKey, byoCluster.DeepCopy())
			g.Expect(apierrors.IsNotFound(err)).To(BeTrue(), "the ByoCluster finalizer was not released after the ByoMachines were deleted: %v", err)

			remaining := &infrastructurev1beta1.ByoMachineList{}
			err = mgmtClient.List(ctx, remaining, byoMachineListOptions...)
			g.Expect(err).NotTo(HaveOccurred(), "ByoMachines should be listable")
			g.Expect(remaining.Items).To(BeEmpty(), "ByoMachines were not deleted with the Cluster")
		}, e2eConfig.GetIntervals(specName, "wait-delete-cluster")...).Should(Succeed())
	})

	JustAfterEach(func() {
		if CurrentSpecReport().Failed() {
			ShowInfo([]string{agentLogFile1, agentLogFile2})
		}
	})

	AfterEach(func() {
		// Dumps all the resources in the spec namespace, then cleanups the cluster object and the spec namespace itself.
		dumpSpecResourcesAndCleanup(ctx, specName, bootstrapClusterProxy, artifactFolder, namespace, cancelWatches, clusterResources.Cluster, e2eConfig.GetIntervals, skipCleanup)

		teardownByoHosts(ctx, dockerClient, hosts)
	})
})
