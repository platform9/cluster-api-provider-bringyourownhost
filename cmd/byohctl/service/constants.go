// Copyright 2026 Platform9, Inc. All Rights Reserved.
// SPDX-License-Identifier: Apache-2.0

package service

import (
	"fmt"
	"os"
	"path/filepath"
	"time"

	"github.com/platform9/cluster-api-provider-bringyourownhost/cmd/byohctl/version"
)

const (
	// DefaultDirPerms is the default directory permission
	DefaultDirPerms = 0755
	// DefaultFilePerms is the default file permission
	DefaultFilePerms = 0644

	// byohAgentDebRepo is the OCI repo that holds the agent deb bundle. The tag is resolved at
	// runtime by byohAgentBundleURL.
	byohAgentDebRepo = "quay.io/platform9/cluster-api-provider-bringyourownhost/agent"
	// ByohAgentDebPackageFilename is the filename of the agent package
	ByohAgentDebPackageFilename = "pf9-byohost-agent.deb"
	// ByohAgentServiceName is the name of the agent service
	ByohAgentServiceName = "pf9-byohost-agent"
	// ByohAgentBinaryPath is where the agent package installs the agent
	ByohAgentBinaryPath = "/binary/pf9-byoh-hostagent"
	// ByohAgentLogPath is the path to the BYOH agent log file
	ByohAgentLogPath = "/var/log/pf9/byoh/byoh-agent.log"
	// ByohConfigDir is the directory for BYOH configuration
	ByohConfigDir = ".byoh"

	// CanonicalBinaryPath is where the pf9-byohost-agent package installs byohctl. It's the only
	// path the OS package manager keeps up to date on future agent package upgrades.
	CanonicalBinaryPath = "/usr/bin/byohctl"

	// ImgPkgVersion is the version of imgpkg to install
	ImgPkgVersion = "v0.45.0"
	// ImgPkgURL is the URL to download imgpkg
	ImgPkgURL = "https://github.com/carvel-dev/imgpkg/releases/download/" + ImgPkgVersion + "/imgpkg-linux-amd64"
	// ImgPkgPath is the path where imgpkg will be installed
	ImgPkgPath = "/usr/local/bin/imgpkg"

	// Timeout for waiting for machineRef to be unset
	WaitForMachineRefToBeUnsetTimeout = 5 * time.Minute

	// Systemctl constants
	Systemctl = "systemctl"

	// pcd-kaapi region key
	PcdKaapiRegionKey = "pcd-kaapi.pf9.io/region"
)

// byohAgentBundleURLOverrideEnvVar lets callers point SetupAgent at an agent bundle other than
// the one matching byohctl's own git-describe tag -- e.g. a bundle built and pushed from a PR
// branch that quay.io doesn't have a published tag for yet (only main/ci-* pushes are published;
// see .github/workflows/build-byohctl.yml).
const byohAgentBundleURLOverrideEnvVar = "BYOH_AGENT_BUNDLE_URL"

// byohAgentBundleInsecureEnvVar opts into imgpkg's --registry-insecure for the SetupAgent pull.
// Off by default.
const byohAgentBundleInsecureEnvVar = "BYOH_AGENT_BUNDLE_INSECURE_REGISTRY"

// byohAgentBundleURL returns the OCI bundle reference for the agent deb package matching byohctl's
// own build version. byohctl and the agent bundle are always published from the same commit under
// the same git-describe tag.
func byohAgentBundleURL() string {
	if override := os.Getenv(byohAgentBundleURLOverrideEnvVar); override != "" {
		return override
	}
	return fmt.Sprintf("%s:%s", byohAgentDebRepo, version.GetVersion())
}

func byohAgentBundleInsecure() bool {
	return os.Getenv(byohAgentBundleInsecureEnvVar) != ""
}

var (
	HomeDir, _ = os.UserHomeDir()
	ByohDir    = filepath.Join(HomeDir, ByohConfigDir)

	KubeconfigFilePath = filepath.Join(ByohDir, "config")

	SystemctlServiceExists = []string{"list-unit-files", ByohAgentServiceName + ".service"}
)

// Config defines the structure of our kubeconfig file.
type Config struct {
	CurrentContext string `yaml:"current-context"`
	Contexts       []struct {
		Name    string `yaml:"name"`
		Context struct {
			Cluster   string `yaml:"cluster"`
			Namespace string `yaml:"namespace"`
			User      string `yaml:"user"`
		} `yaml:"context"`
	} `yaml:"contexts"`
}
