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
		unset    bool
		wantFrom string
		wantTo   string
	}{
		{
			name:     "empty env uses the defaults",
			wantFrom: "v1.31.0",
			wantTo:   "v1.31.2",
		},
		{
			name:     "set env overrides both",
			from:     "v1.34.13",
			to:       "v1.35.11",
			wantFrom: "v1.34.13",
			wantTo:   "v1.35.11",
		},
		{
			name:     "only to set keeps the default from",
			to:       "v1.35.11",
			wantFrom: "v1.31.0",
			wantTo:   "v1.35.11",
		},
		{
			name:     "only from set keeps the default to",
			from:     "v1.34.13",
			wantFrom: "v1.34.13",
			wantTo:   "v1.31.2",
		},
		{
			name:     "unset env uses the defaults",
			unset:    true,
			wantFrom: "v1.31.0",
			wantTo:   "v1.31.2",
		},
	}

	for _, tc := range testCases {
		t.Run(tc.name, func(t *testing.T) {
			t.Setenv(upgradeFromEnvVar, tc.from)
			t.Setenv(upgradeToEnvVar, tc.to)
			if tc.unset {
				require.NoError(t, os.Unsetenv(upgradeFromEnvVar))
				require.NoError(t, os.Unsetenv(upgradeToEnvVar))
			}

			from, to := upgradeVersions()

			assert.Equal(t, tc.wantFrom, from)
			assert.Equal(t, tc.wantTo, to)
		})
	}
}

// e2eMatrixSet is one set in .ci/e2e-matrix.json: the cells are every Ubuntu release against every
// Kubernetes version.
type e2eMatrixSet struct {
	Ubuntu     []string `json:"ubuntu"`
	Kubernetes []string `json:"kubernetes"`
}

// loadPullRequestSet reads the set CI runs for pull requests, which local runs default to.
func loadPullRequestSet(t *testing.T) e2eMatrixSet {
	t.Helper()
	repoRoot, err := resolveRepoRoot(t.Context())
	require.NoError(t, err)
	data, err := os.ReadFile(filepath.Join(repoRoot, ".ci", "e2e-matrix.json"))
	require.NoError(t, err)

	var matrix struct {
		PullRequest e2eMatrixSet `json:"pull_request"`
	}
	err = json.Unmarshal(data, &matrix)
	require.NoError(t, err)
	return matrix.PullRequest
}

func TestDefaultsMatchPullRequestCell(t *testing.T) {
	pullRequest := loadPullRequestSet(t)

	require.Len(t, pullRequest.Ubuntu, 1, "the pull_request set in .ci/e2e-matrix.json must be one cell")
	assert.Equal(t, pullRequest.Ubuntu[0], defaultE2EUbuntuVersion,
		"defaultE2EUbuntuVersion must equal pull_request.ubuntu in .ci/e2e-matrix.json")
}
