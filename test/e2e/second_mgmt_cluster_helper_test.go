// Copyright 2026 Platform9, Inc. All Rights Reserved.
// SPDX-License-Identifier: Apache-2.0

// nolint: testpackage
package e2e

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	dockerclient "github.com/moby/moby/client"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"

	corev1 "k8s.io/api/core/v1"
	k8stypes "k8s.io/apimachinery/pkg/types"
	"sigs.k8s.io/cluster-api/test/framework"
	"sigs.k8s.io/cluster-api/test/framework/bootstrap"
	"sigs.k8s.io/cluster-api/util"
	ctrlclient "sigs.k8s.io/controller-runtime/pkg/client"

	infrastructurev1beta1 "github.com/platform9/cluster-api-provider-bringyourownhost/apis/infrastructure/v1beta1"
	"github.com/platform9/cluster-api-provider-bringyourownhost/cmd/byohctl/service"
)

const (
	// rehomeBootstrapConfPath is where the bootstrap kubeconfig of the new management cluster is
	// placed on a host before byohctl rehome reads it.
	rehomeBootstrapConfPath = "/rehome-bootstrap.conf"

	// hostAgentEnvDropInName is the systemd drop-in the e2e adds to the agent service of a byohctl
	// onboarded host. The service reads only its own EnvironmentFile, so the env set on the
	// container never reaches the agent.
	hostAgentEnvDropInName = "10-e2e-env.conf"

	shellName = "sh"
	shellCommandFlag = "-c"

	// Reasons of the events the host agent records on its ByoHost when it runs the install script,
	// when it bootstraps the node and when kubeadm reset finishes during host cleanup.
	eventReasonInstallScriptExecuted = "InstallScriptExecutionSucceeded"
	eventReasonNodeBootstrapped      = "BootstrapK8sNodeSucceeded"
	eventReasonNodeReset             = "ResetK8sNodeSucceeded"
)

// secondMgmtCluster is a kind management cluster created next to the suite's own one.
type secondMgmtCluster struct {
	name     string
	provider bootstrap.ClusterProvider
	proxy    framework.ClusterProxy
}

// byohctlHost is a host container that was onboarded with byohctl.
type byohctlHost struct {
	name        string
	containerID string
	logFile     string
}

// byoHostState is what a move or rehome must not change about a ByoHost, as read from the API.
type byoHostState struct {
	identity        string
	boundMachine    string
	installedFor    string
	bootstrappedFor string
	machineRef      *corev1.ObjectReference
}

// requireAgentBundle skips the spec when byohctl has no agent bundle to install. In CI a missing
// bundle fails the spec instead, so a broken prerequisite cannot drop coverage unnoticed.
func requireAgentBundle() {
	GinkgoHelper()

	if byohAgentBundleURLForContainers != "" {
		return
	}
	reason := fmt.Sprintf("no agent bundle available for byohctl's SetupAgent to install "+
		"(neither %s nor a local `make build-host-agent-deb` output was found; see "+
		"ensureLocalAgentBundleRegistry in e2e_agent_bundle_registry.go)", byohAgentBundleURLEnvVar)
	if os.Getenv("CI") != "" {
		Fail("in CI, this should never happen: " + reason)
	}
	Skip(reason)
}

// createSecondManagementCluster creates a kind cluster with a unique name, installs the same
// providers as on the suite's management cluster and registers its removal for the end of the
// current container node.
func createSecondManagementCluster(ctx context.Context) *secondMgmtCluster {
	GinkgoHelper()

	name := fmt.Sprintf("%s-move-%s", e2eConfig.ManagementClusterName, util.RandomString(6))
	provider := bootstrap.CreateKindBootstrapClusterAndLoadImages(ctx, bootstrap.CreateKindBootstrapClusterAndLoadImagesInput{
		Name:               name,
		KubernetesVersion:  "v1.26.6",
		RequiresDockerSock: e2eConfig.HasDockerProvider(),
		Images:             e2eConfig.Images,
		IPFamily:           e2eConfig.GetVariableOrEmpty(IPFamily),
	})
	Expect(provider).NotTo(BeNil(), "failed to create the second management cluster %s", name)

	kubeconfigPath := provider.GetKubeconfigPath()
	Expect(kubeconfigPath).To(BeAnExistingFile(), "no kubeconfig for the second management cluster %s", name)
	proxy := framework.NewClusterProxy(name, kubeconfigPath, initScheme())
	Expect(proxy).NotTo(BeNil(), "failed to get a proxy for the second management cluster %s", name)

	// Registered before the init so that a failed init still removes the kind cluster.
	if !skipCleanup {
		DeferCleanup(func() {
			tearDown(ctx, provider, proxy)
		})
	}

	initBootstrapCluster(ctx, proxy, e2eConfig, clusterctlConfigPath, artifactFolder)

	return &secondMgmtCluster{
		name:     name,
		provider: provider,
		proxy:    proxy,
	}
}

// onboardHostViaByohctl starts a host container on the kind network and onboards it to the
// management cluster named mgmtName with byohctl --bootstrap-kubeconfig. The caller removes the
// container with removeHostContainer: a DeferCleanup here would run at the end of the calling It,
// before the later Its of an ordered container. The host is added to hosts as soon as its container
// exists, so a failure during onboarding still leaves it in the caller's cleanup list.
func onboardHostViaByohctl(ctx context.Context, dockerClient *dockerclient.Client, mgmtProxy framework.ClusterProxy, mgmtName, namespace string, hosts *[]byohctlHost) {
	GinkgoHelper()

	host := byohctlHost{
		name:    fmt.Sprintf("move-host-%s", util.RandomString(6)),
		logFile: fmt.Sprintf("/tmp/byohctl-move-%s.log", util.RandomString(6)),
	}
	runner := ByoHostRunner{
		Context:               ctx,
		clusterConName:        mgmtName,
		ByoHostName:           host.name,
		Namespace:             namespace,
		DockerClient:          dockerClient,
		NetworkInterface:      dockerNetworkInterfaceKind,
		Env:                   byoHostRunnerEnv(),
		bootstrapClusterProxy: mgmtProxy,
		CommandArgs: map[string]string{
			agentFlagBootstrapKubeconfig: byohctlBootstrapConfPath,
		},
		BootstrapKubeconfigData: generateBootstrapKubeconfig(ctx, mgmtProxy, mgmtName, namespace, host.name),
	}

	created, err := runner.createDockerContainer()
	Expect(err).NotTo(HaveOccurred())
	host.containerID = created.ID
	*hosts = append(*hosts, host)

	_, err = dockerClient.ContainerStart(ctx, host.containerID, dockerclient.ContainerStartOptions{})
	Expect(err).NotTo(HaveOccurred())
	err = runner.raiseInotifyInstanceLimit(host.containerID)
	Expect(err).NotTo(HaveOccurred())

	binConfig := cpConfig{sourcePath: pathToByohctlBinary, destPath: byohctlContainerPath, container: host.containerID}
	err = copyToContainer(ctx, dockerClient, binConfig)
	Expect(err).NotTo(HaveOccurred())
	err = runner.copyKubeconfig(binConfig, dockerclient.ContainerListOptions{Filters: dockerclient.Filters{}})
	Expect(err).NotTo(HaveOccurred())

	runByohctlOnboard(ctx, dockerClient, host.containerID, namespace, host.logFile)

	setHostAgentEnv(ctx, dockerClient, host.containerID, byoHostRunnerEnv())
}

// setHostAgentEnv passes env to the agent service of a byohctl onboarded host through a systemd
// drop-in and restarts the service. Without it the agent would not see the registry setting that
// byoHostRunnerEnv puts on the container. It does nothing when env is empty.
func setHostAgentEnv(ctx context.Context, dockerClient *dockerclient.Client, containerID string, env []string) {
	GinkgoHelper()

	if len(env) == 0 {
		return
	}

	dropInDir := fmt.Sprintf("/etc/systemd/system/%s.service.d", service.ByohAgentServiceName)
	content := "[Service]\n"
	for _, e := range env {
		content += fmt.Sprintf("Environment=%s\n", e)
	}
	writeCmd := []string{shellName, shellCommandFlag, `mkdir -p "$1" && printf '%b' "$2" > "$1/$3"`, shellName, dropInDir, content, hostAgentEnvDropInName}
	out, exitCode, err := execInContainer(ctx, dockerClient, containerID, writeCmd)
	Expect(err).NotTo(HaveOccurred())
	Expect(exitCode).To(BeZero(), "write drop-in: %s", out)

	for _, args := range [][]string{{"daemon-reload"}, {"restart", service.ByohAgentServiceName}} {
		cmd := append([]string{"systemctl"}, args...)
		out, exitCode, err = execInContainer(ctx, dockerClient, containerID, cmd)
		Expect(err).NotTo(HaveOccurred())
		Expect(exitCode).To(BeZero(), "%s: %s", strings.Join(cmd, " "), out)
	}

	Eventually(func() string {
		out, _, _ := execInContainer(ctx, dockerClient, containerID, []string{"systemctl", "is-active", service.ByohAgentServiceName})
		return strings.TrimSpace(out)
	}, 30*time.Second, time.Second).Should(Equal("active"))
}

// removeHostContainer stops and removes a host container and its byohctl log file. Failures are
// printed, not asserted, so the rest of the cleanup still runs.
func removeHostContainer(ctx context.Context, dockerClient *dockerclient.Client, host byohctlHost) {
	if _, err := dockerClient.ContainerStop(ctx, host.containerID, dockerclient.ContainerStopOptions{}); err != nil {
		Showf("error stopping container %s: %v", host.containerID, err)
	}
	if _, err := dockerClient.ContainerRemove(ctx, host.containerID, dockerclient.ContainerRemoveOptions{}); err != nil {
		Showf("error removing container %s: %v", host.containerID, err)
	}
	if err := os.Remove(host.logFile); err != nil {
		Showf("error removing file %s: %v", host.logFile, err)
	}
}

// collectHostAgentLogs saves what the agent service of a host wrote, and how systemd runs it, into
// destDir, so a failed install can be diagnosed after the container is removed. Failures are
// printed, not asserted, so the logs of the other hosts are still collected.
func collectHostAgentLogs(ctx context.Context, dockerClient *dockerclient.Client, host byohctlHost, destDir string) {
	if err := os.MkdirAll(destDir, 0o755); err != nil { // #nosec G301 -- artifacts folder, matches the other e2e outputs
		Showf("error creating %s: %v", destDir, err)
		return
	}

	commands := map[string][]string{
		"agent.log":   {"cat", service.ByohAgentLogPath},
		"journal.log": {"journalctl", "-u", service.ByohAgentServiceName, "--no-pager", "-n", "200"},
		"unit.txt":    {"systemctl", "show", service.ByohAgentServiceName, "--property=Environment,EnvironmentFiles,ExecStart,ActiveState,SubState"},
	}
	for fileName, cmd := range commands {
		output, exitCode, err := execInContainer(ctx, dockerClient, host.containerID, cmd)
		if err != nil {
			Showf("error running %v in container %s: %v", cmd, host.containerID, err)
			continue
		}
		if exitCode != 0 {
			output = fmt.Sprintf("%v exited with %d\n%s", cmd, exitCode, output)
		}
		destFile := filepath.Join(destDir, host.name+"-"+fileName)
		if err := os.WriteFile(destFile, []byte(output), 0o600); err != nil {
			Showf("error writing %s: %v", destFile, err)
		}
	}
}

// rehomeHost points an onboarded host at the new management cluster with byohctl rehome. The
// bootstrap kubeconfig comes from the new cluster and has the host's name in its spec.
func rehomeHost(ctx context.Context, dockerClient *dockerclient.Client, target *secondMgmtCluster, namespace string, host byohctlHost) {
	GinkgoHelper()

	runner := ByoHostRunner{
		Context:          ctx,
		clusterConName:   target.name,
		ByoHostName:      host.name,
		Namespace:        namespace,
		DockerClient:     dockerClient,
		NetworkInterface: dockerNetworkInterfaceKind,
		CommandArgs: map[string]string{
			agentFlagBootstrapKubeconfig: rehomeBootstrapConfPath,
		},
		BootstrapKubeconfigData: generateBootstrapKubeconfig(ctx, target.proxy, target.name, namespace, host.name),
	}
	err := runner.copyKubeconfig(cpConfig{container: host.containerID}, dockerclient.ContainerListOptions{Filters: dockerclient.Filters{}})
	Expect(err).NotTo(HaveOccurred())

	runByohctl(ctx, dockerClient, host.containerID, host.logFile, nil,
		byohctlContainerPath, "rehome", "--bootstrap-kubeconfig", rehomeBootstrapConfPath)
}

// listByoHostStates reads every ByoHost in namespace, keyed by ByoHost name.
func listByoHostStates(ctx context.Context, c ctrlclient.Client, namespace string) (map[string]byoHostState, error) {
	byoHosts := &infrastructurev1beta1.ByoHostList{}
	if err := c.List(ctx, byoHosts, ctrlclient.InNamespace(namespace)); err != nil {
		return nil, fmt.Errorf("list ByoHosts in namespace %s: %w", namespace, err)
	}

	states := make(map[string]byoHostState, len(byoHosts.Items))
	for i := range byoHosts.Items {
		byoHost := &byoHosts.Items[i]
		states[byoHost.Name] = byoHostState{
			identity:        byoHost.Spec.Identity,
			boundMachine:    byoHost.Labels[infrastructurev1beta1.AttachedByoMachineLabel],
			installedFor:    byoHost.Annotations[infrastructurev1beta1.K8sInstalledForAnnotation],
			bootstrappedFor: byoHost.Annotations[infrastructurev1beta1.K8sBootstrappedForAnnotation],
			machineRef:      byoHost.Status.MachineRef,
		}
	}

	return states, nil
}

// countByoHostEvents counts the events in namespace per ByoHost name and reason.
func countByoHostEvents(ctx context.Context, c ctrlclient.Client, namespace string) (map[string]map[string]int, error) {
	events := &corev1.EventList{}
	if err := c.List(ctx, events, ctrlclient.InNamespace(namespace)); err != nil {
		return nil, fmt.Errorf("list events in namespace %s: %w", namespace, err)
	}

	counts := map[string]map[string]int{}
	for i := range events.Items {
		event := &events.Items[i]
		if event.InvolvedObject.Kind != "ByoHost" {
			continue
		}
		if counts[event.InvolvedObject.Name] == nil {
			counts[event.InvolvedObject.Name] = map[string]int{}
		}
		counts[event.InvolvedObject.Name][event.Reason]++
	}

	return counts, nil
}

// workloadNodeUIDs returns the UID of every Node of the workload cluster, keyed by Node name.
// The workload cluster is reached through the kubeconfig Secret stored in mgmtProxy's cluster.
func workloadNodeUIDs(ctx context.Context, mgmtProxy framework.ClusterProxy, namespace, clusterName string) (map[string]k8stypes.UID, error) {
	workload := mgmtProxy.GetWorkloadCluster(ctx, namespace, clusterName)
	nodes := &corev1.NodeList{}
	if err := workload.GetClient().List(ctx, nodes); err != nil {
		return nil, fmt.Errorf("list Nodes of workload cluster %s: %w", clusterName, err)
	}

	uids := make(map[string]k8stypes.UID, len(nodes.Items))
	for i := range nodes.Items {
		uids[nodes.Items[i].Name] = nodes.Items[i].UID
	}

	return uids, nil
}
