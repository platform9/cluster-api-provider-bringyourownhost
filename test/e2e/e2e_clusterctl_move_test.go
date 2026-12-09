// Copyright 2026 Platform9, Inc. All Rights Reserved.
// SPDX-License-Identifier: Apache-2.0

// nolint: testpackage
package e2e

import (
	"context"
	"fmt"
	"path/filepath"

	dockerclient "github.com/moby/moby/client"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"

	corev1 "k8s.io/api/core/v1"
	k8stypes "k8s.io/apimachinery/pkg/types"
	clusterv1 "sigs.k8s.io/cluster-api/api/core/v1beta2"
	"sigs.k8s.io/cluster-api/test/framework"
	"sigs.k8s.io/cluster-api/test/framework/clusterctl"
	"sigs.k8s.io/cluster-api/util"
	"sigs.k8s.io/cluster-api/util/conditions"
	deprecatedconditions "sigs.k8s.io/cluster-api/util/conditions/deprecated/v1beta1"
	ctrlclient "sigs.k8s.io/controller-runtime/pkg/client"

	infrastructurev1beta1 "github.com/platform9/cluster-api-provider-bringyourownhost/apis/infrastructure/v1beta1"
)

// moveHostCount is the number of hosts onboarded for the spec: one control plane, one worker and
// one host that no Machine uses.
const moveHostCount = 3

// The spec is ordered: each It starts from the state the previous one left behind and shares the
// variables declared below.
var _ = Describe("When a cluster is moved to another management cluster with clusterctl move [ClusterctlMove] [Byohctl]", Ordered, func() {
	const specName = "clusterctl-move"

	var (
		ctx              context.Context
		namespace        *corev1.Namespace
		cancelWatches    context.CancelFunc
		clusterResources *clusterctl.ApplyClusterTemplateAndWaitResult
		dockerClient     *dockerclient.Client
		clusterName      string
		target           *secondMgmtCluster
		hosts            []byohctlHost

		// activeProxy is the management cluster that currently holds the workload cluster.
		activeProxy framework.ClusterProxy

		// preMove is the state of every ByoHost, keyed by ByoHost name, before the move.
		preMove map[string]byoHostState

		// preMoveNodeUIDs is the UID of every workload Node, keyed by Node name, before the move.
		preMoveNodeUIDs map[string]k8stypes.UID
	)

	BeforeAll(func() {
		requireAgentBundle()

		ctx, namespace, cancelWatches, clusterResources = commonSpecSetup(specName)
		activeProxy = bootstrapClusterProxy

		var err error
		dockerClient, err = dockerclient.New(dockerclient.FromEnv)
		Expect(err).NotTo(HaveOccurred())

		Byf("Creating the second management cluster")
		target = createSecondManagementCluster(ctx)
	})

	It("Should create a workload cluster on hosts onboarded with byohctl", func() {
		clusterName = fmt.Sprintf("%s-%s", specName, util.RandomString(6))

		Byf("Onboarding %d hosts with byohctl", moveHostCount)
		for range moveHostCount {
			onboardHostViaByohctl(ctx, dockerClient, bootstrapClusterProxy, clusterConName, namespace.Name, &hosts)
		}
		for _, host := range hosts {
			AssertByoHostConditionsTrue(ctx, bootstrapClusterProxy, namespace.Name, host.name, specName,
				infrastructurev1beta1.AgentConnected,
			)
		}

		By("Creating a workload cluster with one control plane node and one worker node")
		setControlPlaneIP(ctx, dockerClient)
		applyClusterAndWait(ctx, namespace.Name, clusterName, specName, e2eConfig.GetVariableOrEmpty(KubernetesVersion), clusterctl.DefaultFlavor, 1, 1, clusterResources)

		By("Recording the state of the hosts and nodes before the move")
		var err error
		preMove, err = listByoHostStates(ctx, bootstrapClusterProxy.GetClient(), namespace.Name)
		Expect(err).NotTo(HaveOccurred())
		Expect(preMove).To(HaveLen(moveHostCount))
		boundHosts := 0
		for name, state := range preMove {
			if state.machineRef == nil {
				continue
			}
			boundHosts++
			Expect(state.boundMachine).NotTo(BeEmpty(), "ByoHost %s has a machineRef but no byomachine-name label", name)
			Expect(state.installedFor).To(Equal(state.boundMachine), "ByoHost %s install annotation", name)
			Expect(state.bootstrappedFor).To(Equal(state.boundMachine), "ByoHost %s bootstrap annotation", name)
		}
		Expect(boundHosts).To(Equal(2), "the control plane and the worker should each use one host")

		// The install and bootstrap events must show up here, otherwise their absence after the
		// rehome proves nothing.
		Eventually(func(g Gomega) {
			counts, countErr := countByoHostEvents(ctx, bootstrapClusterProxy.GetClient(), namespace.Name)
			g.Expect(countErr).NotTo(HaveOccurred())
			for name, state := range preMove {
				if state.machineRef == nil {
					continue
				}
				g.Expect(counts[name][eventReasonInstallScriptExecuted]).To(BeNumerically(">", 0), "install event of ByoHost %s", name)
				g.Expect(counts[name][eventReasonNodeBootstrapped]).To(BeNumerically(">", 0), "bootstrap event of ByoHost %s", name)
			}
		}, e2eConfig.GetIntervals(specName, "wait-controllers")...).Should(Succeed())

		preMoveNodeUIDs, err = workloadNodeUIDs(ctx, bootstrapClusterProxy, namespace.Name, clusterName)
		Expect(err).NotTo(HaveOccurred())
		Expect(preMoveNodeUIDs).To(HaveLen(2))
	})

	It("Should move the cluster and its hosts to the second management cluster", func() {
		clusterctl.Move(ctx, clusterctl.MoveInput{
			LogFolder:            filepath.Join(artifactFolder, "clusters", bootstrapClusterProxy.GetName()),
			ClusterctlConfigPath: clusterctlConfigPath,
			FromKubeconfigPath:   bootstrapClusterProxy.GetKubeconfigPath(),
			ToKubeconfigPath:     target.proxy.GetKubeconfigPath(),
			Namespace:            namespace.Name,
		})
		activeProxy = target.proxy

		By("Checking the cluster objects arrived on the second management cluster")
		cluster := &clusterv1.Cluster{}
		err := target.proxy.GetClient().Get(ctx, k8stypes.NamespacedName{Namespace: namespace.Name, Name: clusterName}, cluster)
		Expect(err).NotTo(HaveOccurred())

		byoMachines := &infrastructurev1beta1.ByoMachineList{}
		err = target.proxy.GetClient().List(ctx, byoMachines, ctrlclient.InNamespace(namespace.Name))
		Expect(err).NotTo(HaveOccurred())
		Expect(byoMachines.Items).To(HaveLen(2))

		moved, err := listByoHostStates(ctx, target.proxy.GetClient(), namespace.Name)
		Expect(err).NotTo(HaveOccurred())
		Expect(moved).To(HaveLen(moveHostCount))
		for name, before := range preMove {
			Expect(moved).To(HaveKey(name), "ByoHost %s did not move", name)
			Expect(moved[name].identity).To(Equal(before.identity), "ByoHost %s identity changed in the move", name)
		}
	})

	It("Should rehome every moved host", func() {
		for _, host := range hosts {
			Byf("Rehoming host %s", host.name)
			rehomeHost(ctx, dockerClient, target, namespace.Name, host)
		}
	})

	It("Should keep the cluster running on the second management cluster without installing again", func() {
		targetClient := target.proxy.GetClient()

		By("Checking the hosts reconnect and keep their names and identities")
		// A separate interval from AssertByoHostConditionsTrue, which always waits wait-controllers.
		for _, host := range hosts {
			Eventually(func(g Gomega) {
				byoHost, err := findByoHost(ctx, targetClient, namespace.Name, host.name)
				g.Expect(err).NotTo(HaveOccurred())
				g.Expect(deprecatedconditions.IsTrue(byoHost, infrastructurev1beta1.AgentConnected)).To(BeTrue(), "ByoHost of host %s is not connected", host.name)
			}, e2eConfig.GetIntervals(specName, "wait-agent-reconnect")...).Should(Succeed())
		}

		By("Checking the machine references and annotations are restored")
		Eventually(func(g Gomega) {
			after, err := listByoHostStates(ctx, targetClient, namespace.Name)
			g.Expect(err).NotTo(HaveOccurred())
			g.Expect(after).To(HaveLen(moveHostCount), "rehome must not create a second ByoHost for a host")
			for name, before := range preMove {
				g.Expect(after).To(HaveKey(name))
				g.Expect(after[name].identity).To(Equal(before.identity), "ByoHost %s identity", name)
				g.Expect(after[name].boundMachine).To(Equal(before.boundMachine), "ByoHost %s byomachine-name label", name)
				g.Expect(after[name].installedFor).To(Equal(before.installedFor), "ByoHost %s install annotation", name)
				g.Expect(after[name].bootstrappedFor).To(Equal(before.bootstrappedFor), "ByoHost %s bootstrap annotation", name)
				if before.machineRef == nil {
					g.Expect(after[name].machineRef).To(BeNil(), "ByoHost %s was free and must stay free", name)
					continue
				}
				g.Expect(after[name].machineRef).NotTo(BeNil(), "ByoHost %s machineRef not restored", name)
				g.Expect(after[name].machineRef.Name).To(Equal(before.machineRef.Name), "ByoHost %s machineRef name", name)
				g.Expect(after[name].machineRef.Namespace).To(Equal(before.machineRef.Namespace), "ByoHost %s machineRef namespace", name)

				// The move recreates objects with new UIDs, so the reference must point at the
				// ByoMachine that exists on the second management cluster now.
				byoMachine := &infrastructurev1beta1.ByoMachine{}
				err = target.proxy.GetClient().Get(ctx, k8stypes.NamespacedName{Namespace: before.machineRef.Namespace, Name: before.machineRef.Name}, byoMachine)
				g.Expect(err).NotTo(HaveOccurred())
				g.Expect(after[name].machineRef.UID).To(Equal(byoMachine.UID), "ByoHost %s machineRef UID", name)
			}
		}, e2eConfig.GetIntervals(specName, "wait-agent-reconnect")...).Should(Succeed())

		By("Checking the hosts that run a Machine still report the install and bootstrap conditions")
		for _, host := range hosts {
			byoHost, err := findByoHost(ctx, targetClient, namespace.Name, host.name)
			Expect(err).NotTo(HaveOccurred())
			if preMove[byoHost.Name].machineRef == nil {
				continue
			}
			AssertByoHostConditionsTrue(ctx, target.proxy, namespace.Name, host.name, specName,
				infrastructurev1beta1.K8sComponentsInstallationSucceeded,
				infrastructurev1beta1.K8sNodeBootstrapSucceeded,
			)
		}

		By("Checking the cluster is healthy on the second management cluster")
		Eventually(func(g Gomega) {
			cluster := &clusterv1.Cluster{}
			err := targetClient.Get(ctx, k8stypes.NamespacedName{Namespace: namespace.Name, Name: clusterName}, cluster)
			g.Expect(err).NotTo(HaveOccurred())
			g.Expect(conditions.IsTrue(cluster, clusterv1.ClusterAvailableCondition)).To(BeTrue(), "Cluster %s is not Available", clusterName)

			machines := &clusterv1.MachineList{}
			err = targetClient.List(ctx, machines, ctrlclient.InNamespace(namespace.Name), ctrlclient.MatchingLabels{clusterv1.ClusterNameLabel: clusterName})
			g.Expect(err).NotTo(HaveOccurred())
			g.Expect(machines.Items).To(HaveLen(2))
			for i := range machines.Items {
				g.Expect(machines.Items[i].Status.Phase).To(Equal(string(clusterv1.MachinePhaseRunning)), "Machine %s", machines.Items[i].Name)
			}
		}, e2eConfig.GetIntervals(specName, "wait-agent-reconnect")...).Should(Succeed())

		By("Checking the workload nodes were not recreated")
		Eventually(func(g Gomega) {
			uids, err := workloadNodeUIDs(ctx, target.proxy, namespace.Name, clusterName)
			g.Expect(err).NotTo(HaveOccurred())
			g.Expect(uids).To(Equal(preMoveNodeUIDs))
		}, e2eConfig.GetIntervals(specName, "wait-controllers")...).Should(Succeed())

		By("Checking the agents did not run the install script or bootstrap the node again")
		// The agent records these events from the code paths that install and join. Events are
		// not moved, so any such event on the second management cluster came from a new run.
		Consistently(func(g Gomega) {
			counts, err := countByoHostEvents(ctx, targetClient, namespace.Name)
			g.Expect(err).NotTo(HaveOccurred())
			for name := range preMove {
				g.Expect(counts[name][eventReasonInstallScriptExecuted]).To(BeZero(), "ByoHost %s ran the install script again", name)
				g.Expect(counts[name][eventReasonNodeBootstrapped]).To(BeZero(), "ByoHost %s bootstrapped the node again", name)
			}
		}, "60s", "10s").Should(Succeed())

		By("Checking nothing was left or created on the first management cluster")
		leftBehind, err := listByoHostStates(ctx, bootstrapClusterProxy.GetClient(), namespace.Name)
		Expect(err).NotTo(HaveOccurred())
		Expect(leftBehind).To(BeEmpty())
	})

	JustAfterEach(func() {
		if CurrentSpecReport().Failed() && dockerClient != nil {
			var logFiles []string
			for _, host := range hosts {
				logFiles = append(logFiles, host.logFile)
				collectHostAgentLogs(ctx, dockerClient, host, filepath.Join(artifactFolder, "clusters", "host-agents"))
			}
			ShowInfo(logFiles)
		}
	})

	AfterAll(func() {
		// BeforeAll can skip or fail before it sets these up.
		if namespace != nil && clusterResources != nil {
			// activeProxy is the management cluster that holds the cluster now, which is the second
			// one once the move has happened.
			dumpSpecResourcesAndCleanup(ctx, specName, activeProxy, artifactFolder, namespace, cancelWatches, clusterResources.Cluster, e2eConfig.GetIntervals, skipCleanup)

			// The move leaves the spec namespace behind on the first management cluster.
			if activeProxy != bootstrapClusterProxy && !skipCleanup {
				framework.DeleteNamespace(ctx, framework.DeleteNamespaceInput{
					Deleter: bootstrapClusterProxy.GetClient(),
					Name:    namespace.Name,
				})
			}
		}

		// Hosts go last so the agents can still reset the nodes while the cluster is deleted.
		if dockerClient != nil {
			for _, host := range hosts {
				removeHostContainer(ctx, dockerClient, host)
			}
		}
	})
})
