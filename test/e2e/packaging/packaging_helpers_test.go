// Copyright 2026 Platform9, Inc. All Rights Reserved.
// SPDX-License-Identifier: Apache-2.0

package packaging_test

import (
	"archive/tar"
	"bytes"
	"context"
	"fmt"
	"io"
	"os"
	"strings"
	"time"

	"github.com/moby/moby/api/types/container"
	"github.com/moby/moby/client"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
)

func copyFileToContainer(ctx context.Context, containerID, localPath, containerPath string) error {
	content, err := os.ReadFile(localPath)
	if err != nil {
		return err
	}

	var buf bytes.Buffer
	tw := tar.NewWriter(&buf)
	if err := tw.WriteHeader(&tar.Header{
		Name: strings.TrimPrefix(containerPath, "/"),
		Mode: 0644,
		Size: int64(len(content)),
	}); err != nil {
		return err
	}
	if _, err := tw.Write(content); err != nil {
		return err
	}
	if err := tw.Close(); err != nil {
		return err
	}

	if _, err := dockerClient.CopyToContainer(ctx, containerID, client.CopyToContainerOptions{DestinationPath: "/", Content: &buf}); err != nil {
		return err
	}
	return nil
}

// execTimeout bounds a single command run in the container, so a hung command fails
// its spec naming the command instead of using up the whole suite's -timeout.
const execTimeout = 2 * time.Minute

func execInContainer(ctx context.Context, containerID string, cmd, env []string) (output string, exitCode int, err error) {
	ctx, cancel := context.WithTimeout(ctx, execTimeout)
	defer cancel()

	created, err := dockerClient.ExecCreate(ctx, containerID, client.ExecCreateOptions{
		Cmd:          cmd,
		Env:          env,
		AttachStdout: true,
		AttachStderr: true,
		TTY:          true,
	})
	if err != nil {
		return "", 0, err
	}

	// Tty must match the exec's own creation config: mismatched Tty here can
	// leave the daemon multiplexing stdout/stderr with an 8-byte frame header
	// per chunk instead of returning the raw stream, corrupting the output.
	attached, err := dockerClient.ExecAttach(ctx, created.ID, client.ExecAttachOptions{TTY: true})
	if err != nil {
		return "", 0, err
	}
	defer attached.Close()
	// The attached stream is a hijacked connection that ignores ctx, so close it
	// when ctx expires to unblock the read below.
	stop := context.AfterFunc(ctx, attached.Close)
	defer stop()

	outputBytes, err := io.ReadAll(attached.Reader)
	if ctxErr := ctx.Err(); ctxErr != nil {
		return string(outputBytes), 0, fmt.Errorf("%v: %w", cmd, ctxErr)
	}
	if err != nil {
		return "", 0, err
	}

	inspected, err := dockerClient.ExecInspect(ctx, created.ID, client.ExecInspectOptions{})
	if err != nil {
		return string(outputBytes), 0, err
	}
	return string(outputBytes), inspected.ExitCode, nil
}

func startPackagingContainer(ctx context.Context, image string) (containerID string, cleanup func()) {
	created, err := dockerClient.ContainerCreate(ctx, client.ContainerCreateOptions{
		Config: &container.Config{Image: image},
		HostConfig: &container.HostConfig{
			Privileged: true,
			Tmpfs:      map[string]string{"/run": "", "/run/lock": "", "/tmp": ""},
		},
	})
	Expect(err).NotTo(HaveOccurred())
	containerID = created.ID
	cleanup = func() {
		_, _ = dockerClient.ContainerRemove(ctx, containerID, client.ContainerRemoveOptions{Force: true})
	}

	_, err = dockerClient.ContainerStart(ctx, containerID, client.ContainerStartOptions{})
	Expect(err).To(Succeed())

	By("waiting for systemd to come up")
	Eventually(func() (string, error) {
		output, _, execErr := execInContainer(ctx, containerID, []string{"systemctl", "is-system-running"}, nil)
		return output, execErr
	}, 30*time.Second, time.Second).Should(SatisfyAny(
		ContainSubstring("running"), ContainSubstring("degraded"),
	))

	return containerID, cleanup
}

func assertByohctlRuns(ctx context.Context, containerID string) {
	By("asserting byohctl was installed executable and runs")
	byohctlOutput, exitCode, err := execInContainer(ctx, containerID, []string{"byohctl", "version"}, nil)
	Expect(err).NotTo(HaveOccurred())
	Expect(exitCode).To(Equal(0), "byohctl version failed:\n%s", byohctlOutput)
}

func assertEnvironmentFile(ctx context.Context, containerID, generatedBy string) {
	By("asserting " + generatedBy + " generated the EnvironmentFile the systemd unit reads BOOTSTRAP_KUBECONFIG from")
	confOutput, exitCode, err := execInContainer(ctx, containerID,
		[]string{"cat", "/etc/pf9-byohost-agent.service.d/pf9-byohost-agent.conf"}, nil)
	Expect(err).NotTo(HaveOccurred())
	Expect(exitCode).To(Equal(0))
	Expect(confOutput).To(ContainSubstring("BOOTSTRAP_KUBECONFIG="))
	Expect(confOutput).To(ContainSubstring("NAMESPACE="))
	Expect(confOutput).To(ContainSubstring("REGION="))
}

// Not asserting is-active: no real cluster for the agent to reach in this environment.
func assertServiceEnabled(ctx context.Context, containerID string) {
	By("asserting the service is enabled")
	enabledOutput, _, err := execInContainer(ctx, containerID, []string{"systemctl", "is-enabled", "pf9-byohost-agent"}, nil)
	Expect(err).NotTo(HaveOccurred())
	Expect(strings.TrimSpace(enabledOutput)).To(Equal("enabled"))
}

func assertPathsRemoved(ctx context.Context, containerID, removedBy string, paths []string) {
	for _, path := range paths {
		_, exitCode, err := execInContainer(ctx, containerID, []string{"test", "-e", path}, nil)
		Expect(err).NotTo(HaveOccurred())
		Expect(exitCode).NotTo(Equal(0), "%s should have been removed by %s", path, removedBy)
	}
}

// assertUpgradeKeepsHost installs the package over itself with upgradeCmd, so
// the old package's remove script runs as part of an upgrade, and asserts the
// host is left as onboarding set it up (KAAP-2698).
func assertUpgradeKeepsHost(ctx context.Context, containerID string, upgradeCmd []string) {
	By("writing the files onboarding leaves on the host")
	_, exitCode, err := execInContainer(ctx, containerID, []string{"sh", "-c",
		"mkdir -p /root/.byoh && echo kubeconfig > /root/.byoh/config && " +
			"echo test-ns > /root/.byoh/namespace && echo test-region > /root/.byoh/region"}, nil)
	Expect(err).NotTo(HaveOccurred())
	Expect(exitCode).To(Equal(0))

	By("upgrading the package over itself")
	output, exitCode, err := execInContainer(ctx, containerID, upgradeCmd, nil)
	Expect(err).NotTo(HaveOccurred())
	Expect(exitCode).To(Equal(0), "%v failed:\n%s", upgradeCmd, output)

	By("asserting the upgrade kept the binary, unit, config and registration")
	for _, path := range []string{
		"/binary/pf9-byoh-hostagent",
		"/etc/systemd/system/pf9-byohost-agent.service",
		"/etc/pf9-byohost-agent.service.d/pf9-byohost-agent.conf",
		"/root/.byoh/config",
	} {
		_, pathExitCode, pathErr := execInContainer(ctx, containerID, []string{"test", "-e", path}, nil)
		Expect(pathErr).NotTo(HaveOccurred())
		Expect(pathExitCode).To(Equal(0), "%s should survive %v", path, upgradeCmd)
	}
	confOutput, _, err := execInContainer(ctx, containerID,
		[]string{"cat", "/etc/pf9-byohost-agent.service.d/pf9-byohost-agent.conf"}, nil)
	Expect(err).NotTo(HaveOccurred())
	Expect(confOutput).To(ContainSubstring("NAMESPACE=test-ns"))
	assertServiceEnabled(ctx, containerID)

	By("asserting the remove script didn't run its uninstall")
	_, exitCode, err = execInContainer(ctx, containerID,
		[]string{"test", "-e", "/var/log/pf9/byoh/byoh-agent-uninstall.log"}, nil)
	Expect(err).NotTo(HaveOccurred())
	Expect(exitCode).NotTo(Equal(0), "before-remove.sh ran its uninstall during %v", upgradeCmd)
}
