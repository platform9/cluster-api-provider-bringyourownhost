// Copyright 2026 Platform9, Inc. All Rights Reserved.
// SPDX-License-Identifier: Apache-2.0

// nolint: testpackage
package e2e

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/platform9/cluster-api-provider-bringyourownhost/installer"
)

func TestResolveE2EUbuntuVersion(t *testing.T) {
	testCases := []struct {
		name      string
		requested string
		want      string
		wantErr   string
	}{
		{name: "empty falls back to the default", requested: "", want: "26.04"},
		{name: "22.04 is accepted", requested: ubuntu22_04, want: ubuntu22_04},
		{name: "24.04 is accepted", requested: ubuntu24_04, want: ubuntu24_04},
		{name: "26.04 is accepted", requested: ubuntu26_04, want: ubuntu26_04},
		{name: "unsupported release is rejected", requested: "25.04", wantErr: "unsupported E2E_UBUNTU_VERSION"},
		{name: "point release is rejected", requested: "26.04.1", wantErr: "unsupported E2E_UBUNTU_VERSION"},
	}

	for _, tc := range testCases {
		t.Run(tc.name, func(t *testing.T) {
			got, err := resolveE2EUbuntuVersion(tc.requested)
			if tc.wantErr != "" {
				require.Error(t, err)
				assert.Contains(t, err.Error(), tc.wantErr)
				return
			}
			require.NoError(t, err)
			assert.Equal(t, tc.want, got)
		})
	}
}

func TestE2EUbuntuVersionFromEnv(t *testing.T) {
	t.Setenv(e2eUbuntuVersionEnvVar, "")
	got, err := e2eUbuntuVersion()
	require.NoError(t, err)
	assert.Equal(t, defaultE2EUbuntuVersion, got)

	t.Setenv(e2eUbuntuVersionEnvVar, ubuntu26_04)
	got, err = e2eUbuntuVersion()
	require.NoError(t, err)
	assert.Equal(t, ubuntu26_04, got)

	t.Setenv(e2eUbuntuVersionEnvVar, "bogus")
	_, err = e2eUbuntuVersion()
	require.Error(t, err)
}

func TestK8sBundleArchNames(t *testing.T) {
	testCases := []struct {
		name          string
		goarch        string
		ubuntuVersion string
		wantArch      string
		wantOSBundle  string
		wantErr       string
	}{
		{name: "22.04 amd64", goarch: archAMD64, ubuntuVersion: ubuntu22_04, wantArch: archAMD64, wantOSBundle: "Ubuntu_22.04_x86-64"},
		{name: "22.04 arm64", goarch: archARM64, ubuntuVersion: ubuntu22_04, wantArch: archARM64, wantOSBundle: "Ubuntu_22.04_arm64"},
		{name: "24.04 amd64", goarch: archAMD64, ubuntuVersion: ubuntu24_04, wantArch: archAMD64, wantOSBundle: "Ubuntu_24.04_x86-64"},
		{name: "24.04 arm64", goarch: archARM64, ubuntuVersion: ubuntu24_04, wantArch: archARM64, wantOSBundle: "Ubuntu_24.04_arm64"},
		{name: "26.04 amd64", goarch: archAMD64, ubuntuVersion: ubuntu26_04, wantArch: archAMD64, wantOSBundle: "Ubuntu_26.04_x86-64"},
		{name: "26.04 arm64", goarch: archARM64, ubuntuVersion: ubuntu26_04, wantArch: archARM64, wantOSBundle: "Ubuntu_26.04_arm64"},
		{name: "empty version defaults to 26.04", goarch: archAMD64, ubuntuVersion: "", wantArch: archAMD64, wantOSBundle: "Ubuntu_26.04_x86-64"},
		{name: "unsupported arch", goarch: "s390x", ubuntuVersion: ubuntu26_04, wantErr: "unsupported GOARCH"},
		{name: "unsupported ubuntu", goarch: archAMD64, ubuntuVersion: "18.04", wantErr: "unsupported E2E_UBUNTU_VERSION"},
	}

	for _, tc := range testCases {
		t.Run(tc.name, func(t *testing.T) {
			arch, osBundle, err := k8sBundleArchNames(tc.goarch, tc.ubuntuVersion)
			if tc.wantErr != "" {
				require.Error(t, err)
				assert.Contains(t, err.Error(), tc.wantErr)
				return
			}
			require.NoError(t, err)
			assert.Equal(t, tc.wantArch, arch)
			assert.Equal(t, tc.wantOSBundle, osBundle)
		})
	}
}

// Every OS bundle name the e2e suite can build and tag must be what the installer's registry
// resolves the e2e host's OS to, otherwise the host's installer would look for a different tag than
// the one the suite pushed.
func TestK8sBundleArchNamesMatchInstallerRegistry(t *testing.T) {
	reg := installer.GetSupportedRegistry()
	hostArchSuffix := map[string]string{archAMD64: "x86-64", archARM64: archARM64}

	for _, ubuntuVersion := range supportedE2EUbuntuVersions {
		for goarch, suffix := range hostArchSuffix {
			t.Run(ubuntuVersion+"/"+goarch, func(t *testing.T) {
				_, osBundle, err := k8sBundleArchNames(goarch, ubuntuVersion)
				require.NoError(t, err)

				// What the host agent derives from /etc/os-release for a point release of this series.
				hostOS := "Ubuntu_" + ubuntuVersion + ".1_" + suffix
				assert.Equal(t, osBundle, reg.ResolveOsToOsBundle(hostOS))
			})
		}
	}
}

func TestUpgradeVersions(t *testing.T) {
	testCases := []struct {
		name     string
		from     string
		to       string
		wantFrom string
		wantTo   string
	}{
		{
			name:     "empty env uses the defaults",
			wantFrom: "v1.35.11",
			wantTo:   "v1.36.7",
		},
		{
			name:     "set env overrides both",
			from:     "v1.34.13",
			to:       "v1.35.11",
			wantFrom: "v1.34.13",
			wantTo:   "v1.35.11",
		},
	}

	for _, tc := range testCases {
		t.Run(tc.name, func(t *testing.T) {
			t.Setenv(upgradeFromEnvVar, tc.from)
			t.Setenv(upgradeToEnvVar, tc.to)

			from, to := upgradeVersions()

			assert.Equal(t, tc.wantFrom, from)
			assert.Equal(t, tc.wantTo, to)
		})
	}
}

// e2eMatrixCell is the values of the pull_request cell in .ci/e2e-matrix.json, which local runs
// default to.
type e2eMatrixCell struct {
	ubuntu      string
	kubernetes  string
	upgradeFrom string
	etcd        string
	coreDNS     string
}

// loadPullRequestCell reads .ci/e2e-matrix.json and joins the pull_request set's one Ubuntu release
// and one Kubernetes version with that version's row in the kubernetes table.
func loadPullRequestCell(t *testing.T) e2eMatrixCell {
	t.Helper()
	repoRoot, err := resolveRepoRoot(t.Context())
	require.NoError(t, err)
	data, err := os.ReadFile(filepath.Join(repoRoot, ".ci", "e2e-matrix.json"))
	require.NoError(t, err)

	var matrix struct {
		PullRequest struct {
			Ubuntu     []string `json:"ubuntu"`
			Kubernetes []string `json:"kubernetes"`
		} `json:"pull_request"`
		Kubernetes map[string]struct {
			UpgradeFrom string `json:"upgrade_from"`
			Etcd        string `json:"etcd"`
			CoreDNS     string `json:"coredns"`
		} `json:"kubernetes"`
	}
	err = json.Unmarshal(data, &matrix)
	require.NoError(t, err)
	require.Len(t, matrix.PullRequest.Ubuntu, 1, "pull_request.ubuntu in .ci/e2e-matrix.json must hold one release")
	require.Len(t, matrix.PullRequest.Kubernetes, 1, "pull_request.kubernetes in .ci/e2e-matrix.json must hold one version")

	version := matrix.PullRequest.Kubernetes[0]
	details, ok := matrix.Kubernetes[version]
	require.True(t, ok, "kubernetes in .ci/e2e-matrix.json has no row for %q", version)
	return e2eMatrixCell{
		ubuntu:      matrix.PullRequest.Ubuntu[0],
		kubernetes:  version,
		upgradeFrom: details.UpgradeFrom,
		etcd:        details.Etcd,
		coreDNS:     details.CoreDNS,
	}
}

func TestDefaultsMatchPullRequestCell(t *testing.T) {
	cell := loadPullRequestCell(t)

	assert.Equal(t, cell.ubuntu, defaultE2EUbuntuVersion,
		"defaultE2EUbuntuVersion must equal pull_request.ubuntu in .ci/e2e-matrix.json")
	assert.Equal(t, cell.upgradeFrom, defaultUpgradeFrom,
		"defaultUpgradeFrom must equal upgrade_from of the pull_request Kubernetes version in .ci/e2e-matrix.json")
	assert.Equal(t, cell.kubernetes, defaultUpgradeTo,
		"defaultUpgradeTo must equal pull_request.kubernetes in .ci/e2e-matrix.json")
	assert.Equal(t, cell.etcd, defaultUpgradeEtcd,
		"defaultUpgradeEtcd must equal etcd of the pull_request Kubernetes version in .ci/e2e-matrix.json")
	assert.Equal(t, cell.coreDNS, defaultUpgradeCoreDNS,
		"defaultUpgradeCoreDNS must equal coredns of the pull_request Kubernetes version in .ci/e2e-matrix.json")
}

func TestUpgradeImageTags(t *testing.T) {
	testCases := []struct {
		name        string
		to          string
		etcd        string
		coreDNS     string
		wantEtcd    string
		wantCoreDNS string
		wantErr     string
	}{
		{
			name:        "empty env uses the defaults",
			wantEtcd:    "3.6.8-0",
			wantCoreDNS: "v1.14.2",
		},
		{
			name:        "set env overrides both",
			to:          "v1.34.13",
			etcd:        "3.6.5-0",
			coreDNS:     "v1.12.1",
			wantEtcd:    "3.6.5-0",
			wantCoreDNS: "v1.12.1",
		},
		{
			name:    "TO set without tags errors",
			to:      "v1.34.13",
			wantErr: "E2E_K8S_VERSION_TO is set without E2E_ETCD_VERSION_TO and E2E_COREDNS_VERSION_TO: the etcd and CoreDNS tags are the target release's kubeadm defaults, and .ci/e2e-matrix.json lists them for matrix versions",
		},
		{
			name:    "TO set, only etcd set",
			to:      "v1.34.13",
			etcd:    "3.6.5-0",
			wantErr: "E2E_K8S_VERSION_TO is set without E2E_COREDNS_VERSION_TO: the etcd and CoreDNS tags are the target release's kubeadm defaults, and .ci/e2e-matrix.json lists them for matrix versions",
		},
		{
			name:    "TO set, only CoreDNS set",
			to:      "v1.34.13",
			coreDNS: "v1.12.1",
			wantErr: "E2E_K8S_VERSION_TO is set without E2E_ETCD_VERSION_TO: the etcd and CoreDNS tags are the target release's kubeadm defaults, and .ci/e2e-matrix.json lists them for matrix versions",
		},
		{
			name:        "TO unset, tags set",
			etcd:        "3.6.5-0",
			coreDNS:     "v1.12.1",
			wantEtcd:    "3.6.5-0",
			wantCoreDNS: "v1.12.1",
		},
	}

	for _, tc := range testCases {
		t.Run(tc.name, func(t *testing.T) {
			t.Setenv(upgradeToEnvVar, tc.to)
			t.Setenv(upgradeEtcdEnvVar, tc.etcd)
			t.Setenv(upgradeCoreDNSEnvVar, tc.coreDNS)

			etcd, coreDNS, err := upgradeImageTags()

			if tc.wantErr != "" {
				require.EqualError(t, err, tc.wantErr)
				return
			}
			require.NoError(t, err)
			assert.Equal(t, tc.wantEtcd, etcd)
			assert.Equal(t, tc.wantCoreDNS, coreDNS)
		})
	}
}
