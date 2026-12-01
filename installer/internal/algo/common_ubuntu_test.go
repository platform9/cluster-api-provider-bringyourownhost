// Copyright 2026 Platform9, Inc. All Rights Reserved.
// SPDX-License-Identifier: Apache-2.0

package algo_test

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/platform9/cluster-api-provider-bringyourownhost/installer/internal/algo"
)

func TestBaseUbuntuInstallerUninstallKernelModuleCleanup(t *testing.T) {
	testCases := []struct {
		name                    string
		skipKernelModuleCleanup bool
		wantModprobeLine        bool
	}{
		{
			name:                    "kernel modules unloaded when cleanup is not skipped",
			skipKernelModuleCleanup: false,
			wantModprobeLine:        true,
		},
		{
			name:                    "kernel modules left alone when cleanup is skipped",
			skipKernelModuleCleanup: true,
			wantModprobeLine:        false,
		},
	}

	for _, tc := range testCases {
		t.Run(tc.name, func(t *testing.T) {
			installer, err := algo.NewBaseUbuntuInstaller(context.Background(), "amd64", "test-bundle", "", tc.skipKernelModuleCleanup)
			require.NoError(t, err)

			uninstallScript := installer.Uninstall()

			hasModprobeLine := strings.Contains(uninstallScript, "modprobe -rq overlay")
			assert.Equal(t, tc.wantModprobeLine, hasModprobeLine)
		})
	}
}

// TestBaseUbuntuInstallerInstallDoesNotSwallowFailuresViaAnd guards against a
// regression where a step is written as "cmd-that-can-fail && next-cmd": under
// `set -e`, a command on the left-hand side of && is treated as a conditional,
// not a statement, so its failure is silently swallowed and the script keeps
// running.
func TestBaseUbuntuInstallerInstallDoesNotSwallowFailuresViaAnd(t *testing.T) {
	installer, err := algo.NewBaseUbuntuInstaller(context.Background(), "amd64", "test-bundle", "", false)
	require.NoError(t, err)

	installScript := installer.Install()

	// Denylist of known-fixed chains, not a blanket "no &&" regex: && and ||
	// are fine when the left side's failure is meant to be non-fatal (e.g.
	// "cmd || true") or it's the last command in the chain.
	swallowedFailurePatterns := []string{
		"swapoff -a &&",
		"modprobe overlay &&",
		`tar -C / -xvf "$BUNDLE_PATH/conf.tar" &&`,
		`dpkg --install "$BUNDLE_PATH/$pkg.deb" &&`,
		"systemctl daemon-reload &&",
	}
	for _, pattern := range swallowedFailurePatterns {
		assert.NotContains(t, installScript, pattern)
	}

	assert.Contains(t, installScript, "dpkg --install \"$BUNDLE_PATH/$pkg.deb\"\n    apt-mark hold $pkg")
}

// scriptSection returns the part of script from the start marker up to the end marker.
func scriptSection(t *testing.T, script, start, end string) string {
	t.Helper()

	_, section, found := strings.Cut(script, start)
	require.True(t, found, "marker %q not found", start)
	section, _, found = strings.Cut(section, end)
	require.True(t, found, "marker %q not found", end)
	return section
}

func TestBaseUbuntuInstallerScripts(t *testing.T) {
	installer, err := algo.NewBaseUbuntuInstaller(t.Context(), "amd64", "test-bundle", "", false)
	require.NoError(t, err)

	scripts := map[string]string{
		"install":   installer.Install(),
		"uninstall": installer.Uninstall(),
	}
	for name, script := range scripts {
		t.Run(name, func(t *testing.T) {
			assert.NotContains(t, script, "&lt;")
			assert.NotContains(t, script, "&amp;")
			assert.NotContains(t, script, "&#")

			cmd := exec.CommandContext(t.Context(), "bash", "-n")
			cmd.Stdin = strings.NewReader(script)
			output, err := cmd.CombinedOutput()
			require.NoError(t, err, string(output))
		})
	}
}

func TestBaseUbuntuInstallerAppArmorProfile(t *testing.T) {
	installer, err := algo.NewBaseUbuntuInstaller(t.Context(), "amd64", "test-bundle", "", false)
	require.NoError(t, err)
	installSection := scriptSection(t, installer.Install(), "## containerd's default apparmor profile", "## starting containerd service")
	uninstallSection := scriptSection(t, installer.Uninstall(), "## removing the apparmor profile", "## removing deb packages")

	const (
		sysctlPath    = "/proc/sys/kernel/apparmor_restrict_unprivileged_unconfined"
		apparmorFS    = "/sys/kernel/security/apparmor"
		profilePath   = "/etc/apparmor.d/cri-containerd.apparmor.d"
		stackedSignal = "signal (send,receive) peer=cri-containerd.apparmor.d//&unconfined,"
		stackedPtrace = "ptrace (trace,tracedby,read,readby) peer=cri-containerd.apparmor.d//&unconfined,"
	)

	// newHost returns a fake root directory with a stub apparmor_parser that logs its arguments.
	newHost := func(t *testing.T) string {
		t.Helper()

		root := t.TempDir()
		for _, dir := range []string{"bin", filepath.Dir(sysctlPath), filepath.Dir(profilePath)} {
			err := os.MkdirAll(filepath.Join(root, dir), 0o755)
			require.NoError(t, err)
		}
		stub := "#!/bin/sh\necho \"$1\" >> " + filepath.Join(root, "parser.log") + "\n"
		err := os.WriteFile(filepath.Join(root, "bin", "apparmor_parser"), []byte(stub), 0o755)
		require.NoError(t, err)
		return root
	}

	// run executes a script section against the fake root directory.
	run := func(t *testing.T, root, section string) {
		t.Helper()

		// the section starts with the rest of its comment line
		script := "set -euo pipefail\n#" + section
		for _, path := range []string{sysctlPath, apparmorFS, profilePath} {
			script = strings.ReplaceAll(script, path, root+path)
		}
		cmd := exec.CommandContext(t.Context(), "bash", "-c", script)
		cmd.Env = append(os.Environ(), "PATH="+filepath.Join(root, "bin")+":"+os.Getenv("PATH"))
		output, err := cmd.CombinedOutput()
		require.NoError(t, err, string(output))
	}

	enableAppArmor := func(t *testing.T, root string) {
		t.Helper()

		err := os.MkdirAll(filepath.Join(root, apparmorFS), 0o755)
		require.NoError(t, err)
	}
	setSysctl := func(t *testing.T, root, value string) {
		t.Helper()

		err := os.WriteFile(filepath.Join(root, sysctlPath), []byte(value+"\n"), 0o600)
		require.NoError(t, err)
	}

	t.Run("loads the profile on install and removes it on uninstall", func(t *testing.T) {
		root := newHost(t)
		enableAppArmor(t, root)
		setSysctl(t, root, "1")

		run(t, root, installSection)

		profile, err := os.ReadFile(filepath.Join(root, profilePath))
		require.NoError(t, err)
		assert.Contains(t, string(profile), stackedSignal)
		assert.Contains(t, string(profile), stackedPtrace)

		run(t, root, uninstallSection)

		assert.NoFileExists(t, filepath.Join(root, profilePath))
		parserLog, err := os.ReadFile(filepath.Join(root, "parser.log"))
		require.NoError(t, err)
		assert.Equal(t, "-r\n-R\n", string(parserLog))
	})

	skipCases := []struct {
		name    string
		prepare func(t *testing.T, root string)
	}{
		{
			name: "sysctl is off",
			prepare: func(t *testing.T, root string) {
				enableAppArmor(t, root)
				setSysctl(t, root, "0")
			},
		},
		{
			name: "sysctl does not exist",
			prepare: func(t *testing.T, root string) {
				enableAppArmor(t, root)
			},
		},
		{
			name: "apparmor filesystem is not mounted",
			prepare: func(t *testing.T, root string) {
				setSysctl(t, root, "1")
			},
		},
	}
	for _, tc := range skipCases {
		t.Run("does nothing when "+tc.name, func(t *testing.T) {
			root := newHost(t)
			tc.prepare(t, root)

			run(t, root, installSection)
			run(t, root, uninstallSection)

			assert.NoFileExists(t, filepath.Join(root, profilePath))
			assert.NoFileExists(t, filepath.Join(root, "parser.log"))
		})
	}
}
