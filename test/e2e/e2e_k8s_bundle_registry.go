// Copyright 2026 Platform9, Inc. All Rights Reserved.
// SPDX-License-Identifier: Apache-2.0

// nolint: testpackage
package e2e

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"time"

	"github.com/moby/moby/client"

	"github.com/platform9/cluster-api-provider-bringyourownhost/installer"
)

const (
	// bundleRepoOverrideEnvVar lets a caller with real quay.io access for the k8s bundle (e.g. an
	// amd64 CI runner, where quay.io does have a published tag) skip the local build entirely and
	// point straight at a real registry, mirroring byohAgentBundleURLEnvVar's escape hatch.
	bundleRepoOverrideEnvVar = "BUNDLE_REPO_OVERRIDE"

	// e2eUbuntuVersionEnvVar selects the Ubuntu release of the e2e BYO host image
	// (test/e2e/BYOHDockerFile, built with BASE_IMAGE=ubuntu:$E2E_UBUNTU_VERSION by
	// `make prepare-byoh-docker-host-image`) and therefore the OS bundle the k8s bundle is built and
	// tagged for. Unset means defaultE2EUbuntuVersion.
	e2eUbuntuVersionEnvVar = "E2E_UBUNTU_VERSION"
	// defaultE2EUbuntuVersion is the Ubuntu release the e2e suite runs on unless E2E_UBUNTU_VERSION
	// says otherwise; it must match the Makefile's E2E_UBUNTU_VERSION default.
	defaultE2EUbuntuVersion = ubuntu26_04
	ubuntu22_04             = "22.04"
	ubuntu24_04             = "24.04"
	ubuntu26_04             = "26.04"

	// upgradeFromEnvVar and upgradeToEnvVar set the Kubernetes versions the two upgrade specs start
	// on and upgrade to. The suite builds a bundle for each, since a host can only install a version
	// that has a bundle in the registry.
	upgradeFromEnvVar  = "E2E_K8S_VERSION_FROM"
	upgradeToEnvVar    = "E2E_K8S_VERSION_TO"
	defaultUpgradeFrom = "v1.35.11"
	defaultUpgradeTo   = "v1.36.7"

	// upgradeEtcdEnvVar and upgradeCoreDNSEnvVar set the etcd and CoreDNS image tags the upgrade specs
	// wait for after the control plane upgrade. The defaults are the kubeadm defaults of defaultUpgradeTo.
	upgradeEtcdEnvVar     = "E2E_ETCD_VERSION_TO"
	upgradeCoreDNSEnvVar  = "E2E_COREDNS_VERSION_TO"
	defaultUpgradeEtcd    = "3.6.8-0"
	defaultUpgradeCoreDNS = "v1.14.2"

	archAMD64 = "amd64"
	archARM64 = "arm64"
	// k8sBundleContainerdVersion is independent of the requested Kubernetes version -- see
	// installer/bundle_builder/ingredients/deb/download.sh.
	k8sBundleContainerdVersion = "1.7.26"

	k8sBundleBuilderImageTag  = "byoh-bundle-e2e:local"
	k8sBundleBuilderContainer = "byoh-bundle-e2e-builder"

	// bundleBuilderBuildTimeout bounds the docker build of the bundle-builder image. Healthy e2e
	// runs spent 1 to 5 minutes in the bundle steps, so a build still running after ten minutes
	// is a stalled apt mirror.
	bundleBuilderBuildTimeout = 10 * time.Minute
)

// ensureLocalK8sBundleRegistry builds the k8s installer bundle (containerd + kubeadm/kubelet/
// kubectl/cri-tools -- the same content installer/bundle_builder normally pushes to quay.io)
// locally and serves it from the shared local registry (see startLocalBundleRegistry), returning
// the registry address to use as K8sInstallerConfig's bundleRepo.
//
// quay.io never gets an arm64-tagged k8s bundle at all: .ci/build-push-bundle.sh's bundle-name
// case statement only ever produces x86-64 tags regardless of $ARCH. So on an arm64 host (e.g.
// this suite running under test-e2e-linux-vm on Apple Silicon) the real quay.io pull 401s
// unconditionally -- this isn't a sandboxed-network workaround, building locally is the only way
// an arm64 e2e run gets a bundle at all today.
//
// k8sVersions builds and pushes a bundle for each distinct version given -- callers need more
// than one whenever a spec upgrades a cluster from one Kubernetes version to another (each version
// needs its own installable bundle, not just the one the cluster starts on).
//
// The second return value reports whether the returned registry is a plaintext local one that
// needs BYOH_BUNDLE_REGISTRY_INSECURE set on the ByoHost container (see install.sh.tmpl) --
// false when BUNDLE_REPO_OVERRIDE points at a real, presumably-TLS registry instead.
func ensureLocalK8sBundleRegistry(ctx context.Context, dockerClient *client.Client, dockerNetwork string, k8sVersions ...string) (bundleRepoAddr string, insecure bool, err error) {
	if override := os.Getenv(bundleRepoOverrideEnvVar); override != "" {
		return override, false, nil
	}

	repoRoot, err := resolveRepoRoot(ctx)
	if err != nil {
		return "", false, err
	}

	imgpkgPath, err := downloadImgpkg(ctx, repoRoot)
	if err != nil {
		return "", false, err
	}

	ubuntuVersion, err := e2eUbuntuVersion()
	if err != nil {
		return "", false, err
	}

	debianArch, osBundle, err := k8sBundleArchNames(runtime.GOARCH, ubuntuVersion)
	if err != nil {
		return "", false, err
	}

	if err := startLocalBundleRegistry(ctx, dockerClient, dockerNetwork); err != nil {
		return "", false, err
	}

	hostAddr := "localhost:" + localBundleRegistryHostPort
	for _, k8sVersion := range dedupeStrings(k8sVersions) {
		if err := buildAndPushK8sBundle(ctx, repoRoot, imgpkgPath, debianArch, ubuntuVersion, osBundle, hostAddr, k8sVersion); err != nil {
			return "", false, err
		}
	}

	return localBundleRegistryContainerName + ":5000", true, nil
}

// buildAndPushK8sBundle builds one Kubernetes version's bundle and pushes it to hostAddr.
func buildAndPushK8sBundle(ctx context.Context, repoRoot, imgpkgPath, debianArch, ubuntuVersion, osBundle, hostAddr, k8sVersion string) error {
	bundleDir, err := buildK8sBundle(ctx, repoRoot, debianArch, ubuntuVersion, k8sVersion)
	if err != nil {
		return err
	}
	defer os.RemoveAll(bundleDir)

	bundleTag := fmt.Sprintf("%s/%s:%s", hostAddr, installer.GetBundleName(osBundle), k8sVersion)
	pushCmd := exec.CommandContext(ctx, imgpkgPath, "push", "-f", bundleDir, "-i", bundleTag) // #nosec G204 -- fixed args, no user input
	if output, err := pushCmd.CombinedOutput(); err != nil {
		return fmt.Errorf("failed to push local k8s bundle %s: %w\n%s", k8sVersion, err, output)
	}
	return nil
}

func upgradeVersions() (from, to string) {
	return getEnvOrDefault(upgradeFromEnvVar, defaultUpgradeFrom), getEnvOrDefault(upgradeToEnvVar, defaultUpgradeTo)
}

// upgradeImageTags reads E2E_ETCD_VERSION_TO and E2E_COREDNS_VERSION_TO, each falling back to its
// default. It returns an error when E2E_K8S_VERSION_TO is set but either tag is not, because the
// defaults belong to defaultUpgradeTo and would be wrong for another release.
func upgradeImageTags() (etcd, coreDNS string, err error) {
	if os.Getenv(upgradeToEnvVar) != "" {
		var missing []string
		for _, name := range []string{upgradeEtcdEnvVar, upgradeCoreDNSEnvVar} {
			if os.Getenv(name) == "" {
				missing = append(missing, name)
			}
		}
		if len(missing) > 0 {
			return "", "", fmt.Errorf("%s is set without %s: the etcd and CoreDNS tags are the target release's kubeadm defaults, and .ci/e2e-matrix.json lists them for matrix versions",
				upgradeToEnvVar, strings.Join(missing, " and "))
		}
	}
	return getEnvOrDefault(upgradeEtcdEnvVar, defaultUpgradeEtcd), getEnvOrDefault(upgradeCoreDNSEnvVar, defaultUpgradeCoreDNS), nil
}

// dedupeStrings drops repeats while preserving first-seen order (e.g. when the cluster's starting
// version and an upgrade target happen to be the same version).
func dedupeStrings(values []string) []string {
	seen := make(map[string]bool, len(values))
	out := make([]string, 0, len(values))
	for _, v := range values {
		if !seen[v] {
			seen[v] = true
			out = append(out, v)
		}
	}
	return out
}

// supportedE2EUbuntuVersions lists the Ubuntu releases the e2e BYO host image can be built for.
// Each needs matching AddOsFilter/AddBundleInstaller wiring in installer/registry.go's
// GetSupportedRegistry() and a case arm in .ci/build-push-bundle.sh.
var supportedE2EUbuntuVersions = []string{ubuntu22_04, ubuntu24_04, ubuntu26_04}

// e2eUbuntuVersion returns the Ubuntu release of the e2e BYO host image: E2E_UBUNTU_VERSION if
// set, else defaultE2EUbuntuVersion. An unsupported value is an error rather than a silent
// fallback, so a typo can't quietly run the default suite while claiming to cover another release.
func e2eUbuntuVersion() (string, error) {
	return resolveE2EUbuntuVersion(os.Getenv(e2eUbuntuVersionEnvVar))
}

// resolveE2EUbuntuVersion validates a requested Ubuntu release, treating "" as the default.
func resolveE2EUbuntuVersion(requested string) (string, error) {
	if requested == "" {
		return defaultE2EUbuntuVersion, nil
	}
	for _, supported := range supportedE2EUbuntuVersions {
		if requested == supported {
			return requested, nil
		}
	}
	return "", fmt.Errorf("unsupported %s %q: supported Ubuntu versions are %s",
		e2eUbuntuVersionEnvVar, requested, strings.Join(supportedE2EUbuntuVersions, ", "))
}

// k8sBundleArchNames maps a Go GOARCH and Ubuntu release (e.g. "22.04", "24.04", "26.04") to the Debian
// architecture name (for apt/containerd downloads) and the OS-bundle name
// installer/registry.go's GetSupportedRegistry() resolves BYO hosts to (for the imgpkg tag), e.g.
// Ubuntu_26.04_x86-64 or Ubuntu_26.04_arm64. Only the two architectures registry.go wires up for
// each supported Ubuntu release are supported.
func k8sBundleArchNames(goarch, ubuntuVersion string) (debianArch, osBundle string, err error) {
	version, err := resolveE2EUbuntuVersion(ubuntuVersion)
	if err != nil {
		return "", "", err
	}
	switch goarch {
	case archARM64:
		return archARM64, "Ubuntu_" + version + "_arm64", nil
	case archAMD64:
		return archAMD64, "Ubuntu_" + version + "_x86-64", nil
	default:
		return "", "", fmt.Errorf("unsupported GOARCH %q for local k8s bundle build", goarch)
	}
}

// k8sMajorMinor extracts "v1.31" out of "v1.31.0".
func k8sMajorMinor(k8sVersion string) (string, error) {
	parts := strings.Split(strings.TrimPrefix(k8sVersion, "v"), ".")
	if len(parts) < 2 {
		return "", fmt.Errorf("unexpected Kubernetes version format %q", k8sVersion)
	}
	return "v" + parts[0] + "." + parts[1], nil
}

// buildK8sBundle runs installer/bundle_builder's existing Docker-based pipeline with BUILD_ONLY=1
// (build content, skip its own quay.io push -- test code below pushes it locally instead),
// mirroring .ci/build-push-bundle.sh, and returns the directory containing the built bundle
// content ready for `imgpkg push -f <dir> -i <addr>`. Caller owns removing the returned directory.
//
// The Debian revision "-1.1" and the "<minor>.0-1.1" cri-tools version hold for v1.31 and
// v1.33 to v1.36 on pkgs.k8s.io. v1.36.2 is the known exception (revision "-2.1").
func buildK8sBundle(ctx context.Context, repoRoot, debianArch, ubuntuVersion, k8sVersion string) (string, error) {
	majorMinor, err := k8sMajorMinor(k8sVersion)
	if err != nil {
		return "", err
	}
	kubernetesVersion := strings.TrimPrefix(k8sVersion, "v") + "-1.1"
	critoolVersion := strings.TrimPrefix(majorMinor, "v") + ".0-1.1"

	builderDir := filepath.Join(repoRoot, "installer", "bundle_builder")
	buildCtx, cancelBuild := context.WithTimeout(ctx, bundleBuilderBuildTimeout)
	defer cancelBuild()
	buildCmd := exec.CommandContext(buildCtx, "docker", "build", "-t", k8sBundleBuilderImageTag, builderDir) // #nosec G204 -- fixed args, no user input
	if output, buildErr := buildCmd.CombinedOutput(); buildErr != nil {
		return "", fmt.Errorf("failed to build bundle-builder image: %w\n%s", buildErr, output)
	}

	// Best-effort cleanup of a leftover container from a prior interrupted run.
	_ = exec.CommandContext(ctx, "docker", "rm", "-f", k8sBundleBuilderContainer).Run() // #nosec G204 -- fixed args

	runCmd := exec.CommandContext(ctx, "docker", "run", //nolint:gosec // fixed args, no user input
		"--name", k8sBundleBuilderContainer,
		"-e", "BUILD_ONLY=1",
		"-e", "CONTAINERD_VERSION="+k8sBundleContainerdVersion,
		"-e", "KUBERNETES_VERSION="+kubernetesVersion,
		"-e", "KUBERNETES_MAJOR_VERSION="+majorMinor,
		"-e", "CRITOOL_VERSION="+critoolVersion,
		"-e", "ARCH="+debianArch,
		"-e", "UBUNTU_VERSION="+ubuntuVersion,
		k8sBundleBuilderImageTag,
	)
	if output, runErr := runCmd.CombinedOutput(); runErr != nil {
		return "", fmt.Errorf("failed to build k8s bundle content: %w\n%s", runErr, output)
	}
	defer func() { _ = exec.CommandContext(ctx, "docker", "rm", "-f", k8sBundleBuilderContainer).Run() }() // #nosec G204 -- fixed args

	bundleDir, err := os.MkdirTemp("", "byoh-k8s-bundle-*")
	if err != nil {
		return "", err
	}
	cpCmd := exec.CommandContext(ctx, "docker", "cp", k8sBundleBuilderContainer+":/bundle/.", bundleDir) // #nosec G204 -- fixed args, no user input
	if output, err := cpCmd.CombinedOutput(); err != nil {
		_ = os.RemoveAll(bundleDir)
		return "", fmt.Errorf("failed to copy bundle out of builder container: %w\n%s", err, output)
	}

	return bundleDir, nil
}
