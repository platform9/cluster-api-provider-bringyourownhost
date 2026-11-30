// Copyright 2021 VMware, Inc. All Rights Reserved.
// Copyright 2026 Platform9, Inc. All Rights Reserved.
// SPDX-License-Identifier: Apache-2.0

package e2e

import (
	"context"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"

	"github.com/docker/go-units"
	"github.com/moby/go-archive"
	"github.com/moby/moby/api/types/container"
	"github.com/moby/moby/api/types/network"
	"github.com/moby/moby/client"
	ginkgo "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega" //nolint: staticcheck
	"github.com/pkg/errors"
	"k8s.io/client-go/tools/clientcmd"
	"sigs.k8s.io/cluster-api/test/framework"
)

const (
	TempKubeconfigPath = "/tmp/mgmt.conf"
	// ipv4OctetCount is the number of dot-separated octets in an IPv4 subnet (e.g. "10.0.0.0/24").
	ipv4OctetCount = 4
	// kubeconfigFileMode restricts the temp kubeconfig to owner-only access (it contains cluster credentials).
	kubeconfigFileMode os.FileMode = 0600
)

// getEnvOrDefault returns the value of the given environment variable, or def if unset/empty.
func getEnvOrDefault(key, def string) string {
	if v := os.Getenv(key); v != "" {
		return v
	}
	return def
}

var kindImage = getEnvOrDefault("E2E_OS_IMAGE", "byoh/node:e2e")

type cpConfig struct {
	followLink bool
	copyUIDGID bool
	sourcePath string
	destPath   string
	container  string
}

// ByoHostRunner runs bring-you-own-host cluster in docker
type ByoHostRunner struct {
	Context                 context.Context
	clusterConName          string
	ByoHostName             string
	PathToHostAgentBinary   string
	Namespace               string
	DockerClient            *client.Client
	NetworkInterface        string
	bootstrapClusterProxy   framework.ClusterProxy
	CommandArgs             map[string]string
	Port                    string
	KubeconfigFile          string
	BootstrapKubeconfigData string
	// Env is passed as the ByoHost container's own environment -- ContainerExecCreate (see
	// ExecByoDockerHost) sets no Env of its own, so the host-agent process it execs (and anything
	// the agent itself execs, like the install script) inherits this container-level Env.
	Env []string
}

// uniqueTempFilePath returns a fresh path from os.CreateTemp without leaving the file open,
// so concurrent Ginkgo nodes staging a kubeconfig don't race on one hardcoded /tmp path.
func uniqueTempFilePath(pattern string) (string, error) {
	f, err := os.CreateTemp("", pattern)
	if err != nil {
		return "", err
	}
	path := f.Name()
	return path, f.Close()
}

func resolveLocalPath(localPath string) (absPath string, err error) {
	if absPath, err = filepath.Abs(localPath); err != nil {
		return
	}
	return archive.PreserveTrailingDotOrSeparator(absPath, localPath), nil
}

// validateOutputPathFileMode rejects a docker-cp destination that is neither a
// directory nor a regular file. Inlined from docker/cli so the e2e suite does
// not carry that module for one function.
func validateOutputPathFileMode(fileMode os.FileMode) error {
	switch {
	case fileMode&os.ModeDevice != 0:
		return errors.New("got a device")
	case fileMode&os.ModeIrregular != 0:
		return errors.New("got an irregular file")
	}
	return nil
}

func copyToContainer(ctx context.Context, cli *client.Client, copyConfig cpConfig) (err error) {
	srcPath := copyConfig.sourcePath
	dstPath := copyConfig.destPath

	srcPath, err = resolveLocalPath(srcPath)
	if err != nil {
		return err
	}

	// Prepare destination copy info by stat-ing the container path.
	dstInfo := archive.CopyInfo{Path: dstPath}
	statRes, err := cli.ContainerStatPath(ctx, copyConfig.container, client.ContainerStatPathOptions{Path: dstPath})
	dstStat := statRes.Stat

	// If the destination is a symbolic link, we should evaluate it.
	if err == nil && dstStat.Mode&os.ModeSymlink != 0 {
		linkTarget := dstStat.LinkTarget
		if !filepath.IsAbs(linkTarget) {
			// Join with the parent directory.
			dstParent, _ := archive.SplitPathDirEntry(dstPath)
			linkTarget = filepath.Join(dstParent, linkTarget)
		}

		dstInfo.Path = linkTarget
		statRes, _ = cli.ContainerStatPath(ctx, copyConfig.container, client.ContainerStatPathOptions{Path: linkTarget})
		dstStat = statRes.Stat
	}

	// Validate the destination path
	if err = validateOutputPathFileMode(dstStat.Mode); err != nil {
		return errors.Wrapf(err, `destination "%s:%s" must be a directory or a regular file`, copyConfig.container, dstPath)
	}

	// Ignore any error and assume that the parent directory of the destination
	// path exists, in which case the copy may still succeed. If there is any
	// type of conflict (e.g., non-directory overwriting an existing directory
	// or vice versa) the extraction will fail. If the destination simply did
	// not exist, but the parent directory does, the extraction will still
	// succeed.
	if err == nil {
		dstInfo.Exists, dstInfo.IsDir = true, dstStat.Mode.IsDir()
	}

	var (
		content         io.ReadCloser
		resolvedDstPath string
	)

	// Prepare source copy info.
	srcInfo, err := archive.CopyInfoSourcePath(srcPath, copyConfig.followLink)
	if err != nil {
		return err
	}

	srcArchive, err := archive.TarResource(srcInfo)
	if err != nil {
		return err
	}
	defer func() {
		deferredErr := srcArchive.Close()
		if deferredErr != nil {
			Showf("error in closing the src archive %v", deferredErr)
		}
	}()

	// With the stat info about the local source as well as the
	// destination, we have enough information to know whether we need to
	// alter the archive that we upload so that when the server extracts
	// it to the specified directory in the container we get the desired
	// copy behavior.

	// See comments in the implementation of `archive.PrepareArchiveCopy`
	// for exactly what goes into deciding how and whether the source
	// archive needs to be altered for the correct copy behavior when it is
	// extracted. This function also infers from the source and destination
	// info which directory to extract to, which may be the parent of the
	// destination that the user specified.
	dstDir, preparedArchive, err := archive.PrepareArchiveCopy(srcArchive, srcInfo, dstInfo)
	if err != nil {
		return err
	}
	defer func() {
		deferredErr := preparedArchive.Close()
		if deferredErr != nil {
			Showf("error in closing the prepared archive %v", deferredErr)
		}
	}()

	resolvedDstPath = dstDir
	content = preparedArchive

	options := client.CopyToContainerOptions{
		DestinationPath:           resolvedDstPath,
		Content:                   content,
		AllowOverwriteDirWithFile: false,
		CopyUIDGID:                copyConfig.copyUIDGID,
	}

	_, err = cli.CopyToContainer(ctx, copyConfig.container, options)
	return err
}

func (r *ByoHostRunner) createDockerContainer() (container.CreateResponse, error) {
	tmpfs := map[string]string{"/run": "", "/tmp": ""}

	created, err := r.DockerClient.ContainerCreate(r.Context, client.ContainerCreateOptions{
		Name: r.ByoHostName,
		Config: &container.Config{Hostname: r.ByoHostName,
			Image: kindImage,
			Env:   r.Env,
		},
		HostConfig: &container.HostConfig{Privileged: true,
			SecurityOpt: []string{"seccomp=unconfined"},
			Tmpfs:       tmpfs,
			NetworkMode: container.NetworkMode(r.NetworkInterface),
			Binds:       []string{"/var", "/lib/modules:/lib/modules:ro"},
			// kube-proxy's iptables/netlink usage exhausts Docker's default 1024
			// nofile limit almost immediately; match kind's own node ulimit.
			Resources: container.Resources{
				Ulimits: []*units.Ulimit{
					{
						Name: "nofile",
						Soft: 1048576,
						Hard: 1048576,
					},
				},
			},
		},
		NetworkingConfig: &network.NetworkingConfig{EndpointsConfig: map[string]*network.EndpointSettings{r.NetworkInterface: {}}},
	})
	return container.CreateResponse{ID: created.ID, Warnings: created.Warnings}, err
}

// raiseInotifyInstanceLimit bumps fs.inotify.max_user_instances inside the container.
//
// Docker's --sysctl rejects fs.inotify.* at container-create time (not on its namespaced-sysctl
// allowlist), so it has to be applied with an exec after the container starts. Running several
// byohost containers alongside the management kind cluster on one Linux VM exhausts the host's
// default of 128 instances, which makes containerd's CRI plugin fail to load ("too many open
// files") and leaves kubeadm join stuck retrying against a dead CRI socket.
func (r *ByoHostRunner) raiseInotifyInstanceLimit(containerID string) error {
	execCommand, err := r.DockerClient.ExecCreate(r.Context, containerID, client.ExecCreateOptions{
		AttachStdout: true,
		AttachStderr: true,
		Cmd:          []string{"sysctl", "-w", "fs.inotify.max_user_instances=8192"},
	})
	if err != nil {
		return errors.Wrapf(err, "create exec for raising inotify instance limit in container %q", containerID)
	}
	_, err = r.DockerClient.ExecStart(r.Context, execCommand.ID, client.ExecStartOptions{})
	return errors.Wrapf(err,
		"raise inotify instance limit in container %q", containerID)
}

func (r *ByoHostRunner) copyKubeconfig(config cpConfig, listopt client.ContainerListOptions) error {
	var kubeconfig []byte
	if r.NetworkInterface == "host" {
		listopt.Filters.Add("name", r.ByoHostName)
		listed, err := r.DockerClient.ContainerList(r.Context, listopt)
		Expect(err).NotTo(HaveOccurred())
		containers := listed.Items
		Expect(len(containers)).To(Equal(1))

		kubeconfig, err = os.ReadFile(r.KubeconfigFile)
		Expect(err).NotTo(HaveOccurred())

		re := regexp.MustCompile("server:.*")
		kubeconfig = re.ReplaceAll(kubeconfig, []byte("server: https://127.0.0.1:"+r.Port))
		Expect(os.WriteFile(TempKubeconfigPath, kubeconfig, kubeconfigFileMode)).NotTo(HaveOccurred()) // #nosec G703 -- TempKubeconfigPath is a fixed local const, not user input

		// If the --bootstrap-kubeconfig is not provided, the tests will use
		// kubeconfig placed in ~/.byoh/config
		if r.CommandArgs["--bootstrap-kubeconfig"] == "" {
			// get the $HOME env variable to set the destination path for kubeconfig
			execCommand, err := r.DockerClient.ExecCreate(r.Context, containers[0].ID, client.ExecCreateOptions{
				AttachStdin:  false,
				AttachStdout: true,
				AttachStderr: true,
				Cmd:          []string{"sh", "-c", "echo ${HOME}"},
			})
			Expect(err).ShouldNot(HaveOccurred())
			resp, err := r.DockerClient.ExecAttach(r.Context, execCommand.ID, client.ExecAttachOptions{})
			Expect(err).ShouldNot(HaveOccurred())
			defer resp.Close()
			homeDir, err := resp.Reader.ReadString('\n')
			Expect(err).ShouldNot(HaveOccurred())
			homeDir = strings.TrimSuffix(homeDir, "\n")
			// create the directory to place the kubeconfig
			execCommand, err = r.DockerClient.ExecCreate(r.Context, containers[0].ID, client.ExecCreateOptions{
				AttachStdin:  false,
				AttachStdout: true,
				AttachStderr: true,
				Cmd:          []string{"sh", "-c", "mkdir ${HOME}/.byoh"},
			})
			Expect(err).ShouldNot(HaveOccurred())
			_, err = r.DockerClient.ExecStart(r.Context, execCommand.ID, client.ExecStartOptions{})
			Expect(err).ShouldNot(HaveOccurred())

			config.sourcePath = TempKubeconfigPath
			// SplitAfterN used to remove the unwanted special characters in the homeDir
			config.destPath = strings.SplitAfterN(strings.TrimSpace(homeDir)+"/.byoh/config", "/", 2)[1] //nolint: mnd
		} else {
			config.sourcePath = TempKubeconfigPath
			config.destPath = r.CommandArgs["--bootstrap-kubeconfig"]
		}
	} else {
		listopt.Filters.Add("name", r.clusterConName+"-control-plane")
		listed, err := r.DockerClient.ContainerList(r.Context, listopt)
		Expect(err).NotTo(HaveOccurred())
		containers := listed.Items
		Expect(len(containers)).To(Equal(1))
		profile, err := r.DockerClient.ContainerInspect(r.Context, containers[0].ID, client.ContainerInspectOptions{})
		Expect(err).NotTo(HaveOccurred())

		endpoint := profile.Container.NetworkSettings.Networks[r.NetworkInterface]
		Expect(endpoint != nil && endpoint.IPAddress.IsValid()).To(BeTrue(),
			"container %q has no IP address on network %q", containers[0].ID, r.NetworkInterface)

		kubeconfig := []byte(r.BootstrapKubeconfigData)

		re := regexp.MustCompile("server:.*")
		kubeconfig = re.ReplaceAll(kubeconfig, []byte("server: https://"+endpoint.IPAddress.String()+":6443"))
		config.destPath = r.CommandArgs["--bootstrap-kubeconfig"]

		bootstrapKubeconfigFileData, err := clientcmd.Load(kubeconfig)
		Expect(err).NotTo(HaveOccurred())

		bootstrapKubeconfigPath, err := uniqueTempFilePath("bootstrap-kubeconfig-*")
		Expect(err).NotTo(HaveOccurred())
		defer func() {
			if removeErr := os.Remove(bootstrapKubeconfigPath); removeErr != nil {
				Showf("error removing temp kubeconfig file %s: %v", bootstrapKubeconfigPath, removeErr)
			}
		}()

		err = clientcmd.WriteToFile(*bootstrapKubeconfigFileData, bootstrapKubeconfigPath)
		Expect(err).ShouldNot(HaveOccurred())

		config.sourcePath = bootstrapKubeconfigPath
	}
	err := copyToContainer(r.Context, r.DockerClient, config)
	return err
}

// SetupByoDockerHost sets up the byohost docker container
func (r *ByoHostRunner) SetupByoDockerHost() (*container.CreateResponse, error) {
	var byohost container.CreateResponse
	var err error

	byohost, err = r.createDockerContainer()

	Expect(err).NotTo(HaveOccurred())
	_, err = r.DockerClient.ContainerStart(r.Context, byohost.ID, client.ContainerStartOptions{})
	Expect(err).NotTo(HaveOccurred())
	Expect(r.raiseInotifyInstanceLimit(byohost.ID)).To(Succeed())

	config := cpConfig{
		sourcePath: r.PathToHostAgentBinary,
		destPath:   "/agent",
		container:  byohost.ID,
	}
	Expect(copyToContainer(r.Context, r.DockerClient, config)).NotTo(HaveOccurred())

	listopt := client.ContainerListOptions{}
	listopt.Filters = client.Filters{}

	err = r.copyKubeconfig(config, listopt)
	return &byohost, err
}

// ExecByoDockerHost runs the exec command in the byohost docker container
func (r *ByoHostRunner) ExecByoDockerHost(byohost *container.CreateResponse) (client.HijackedResponse, string, error) {
	var cmdArgs []string
	cmdArgs = append(cmdArgs, "./agent")
	for flag, arg := range r.CommandArgs {
		cmdArgs = append(cmdArgs, flag, arg)
	}
	rconfig := client.ExecCreateOptions{
		AttachStdout: true,
		AttachStderr: true,
		Cmd:          cmdArgs,
	}

	resp, err := r.DockerClient.ExecCreate(r.Context, byohost.ID, rconfig)
	Expect(err).NotTo(HaveOccurred())

	output, err := r.DockerClient.ExecAttach(r.Context, resp.ID, client.ExecAttachOptions{})
	return output.HijackedResponse, byohost.ID, err
}

// controlPlaneEndpointIPBaseOctet is the lowest last-octet value handed out for a control-plane
// endpoint IP (process 1 gets this value, process 2 gets this+1, and so on). It's a static IP in
// the kind network's subnet but outside its DHCP range.
const controlPlaneEndpointIPBaseOctet = 151

// controlPlaneEndpointIP derives a control-plane endpoint IP from the kind network's subnet,
// offset by processIndex so that concurrently running Ginkgo processes (GINKGO_NODES>1) each get
// their own unique endpoint IP instead of colliding on the same static address.
func controlPlaneEndpointIP(subnet string, processIndex int) (string, error) {
	ipOctets := strings.Split(subnet, ".")
	if len(ipOctets) < ipv4OctetCount {
		return "", fmt.Errorf("unexpected subnet format: %s", subnet)
	}

	ipOctets[3] = strconv.Itoa(controlPlaneEndpointIPBaseOctet + processIndex - 1)
	return strings.Join(ipOctets[:ipv4OctetCount], "."), nil
}

func setControlPlaneIP(ctx context.Context, dockerClient *client.Client) {
	_, ok := os.LookupEnv("CONTROL_PLANE_ENDPOINT_IP")
	if ok {
		return
	}
	inspect, _ := dockerClient.NetworkInspect(ctx, "kind", client.NetworkInspectOptions{})

	// kind networks may include IPv6 IPAM configs; find the first IPv4 subnet.
	var ipv4Subnet string
	for _, cfg := range inspect.Network.IPAM.Config {
		if cfg.Subnet.Addr().Is4() {
			ipv4Subnet = cfg.Subnet.String()
			break
		}
	}
	Expect(ipv4Subnet).NotTo(BeEmpty(), "no IPv4 subnet found in kind network IPAM config")

	ip, err := controlPlaneEndpointIP(ipv4Subnet, ginkgo.GinkgoParallelProcess())
	Expect(err).NotTo(HaveOccurred())

	err = os.Setenv("CONTROL_PLANE_ENDPOINT_IP", ip)
	if err != nil {
		Expect(err).NotTo(HaveOccurred())
	}
}
