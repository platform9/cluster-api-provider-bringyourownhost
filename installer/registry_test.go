// Copyright 2026 Platform9, Inc. All Rights Reserved.
// SPDX-License-Identifier: Apache-2.0

package installer_test

import (
	"context"
	"testing"

	"github.com/go-logr/logr"
	"github.com/stretchr/testify/require"

	"github.com/platform9/cluster-api-provider-bringyourownhost/installer"
)

func TestSupportedRegistryResolvesUbuntu(t *testing.T) {
	reg := installer.GetSupportedRegistry()

	tests := []struct {
		host       string
		wantBundle string
	}{
		{"Ubuntu_20.04.6_x86-64", "Ubuntu_20.04.1_x86-64"},
		{"Ubuntu_22.04.5_x86-64", "Ubuntu_22.04_x86-64"},
		{"Ubuntu_24.04.2_x86-64", "Ubuntu_24.04_x86-64"},
		{"Ubuntu_26.04_x86-64", "Ubuntu_26.04_x86-64"},
		{"Ubuntu_26.04.1_x86-64", "Ubuntu_26.04_x86-64"},
		{"Ubuntu_26.04_arm64", "Ubuntu_26.04_arm64"},
		{"Ubuntu_26.04.1_arm64", "Ubuntu_26.04_arm64"},
	}
	for _, tt := range tests {
		t.Run(tt.host, func(t *testing.T) {
			require.Equal(t, tt.wantBundle, reg.ResolveOsToOsBundle(tt.host))
			require.NotEmpty(t, reg.ListK8s(tt.host), "no k8s versions registered for %s", tt.host)
		})
	}
}

func TestSupportedRegistryRejectsUnknownUbuntu(t *testing.T) {
	reg := installer.GetSupportedRegistry()

	for _, host := range []string{"Ubuntu_25.04_x86-64", "Ubuntu_26.10_x86-64", "Ubuntu_26.04_riscv64", "Ubuntu_28.04_arm64"} {
		t.Run(host, func(t *testing.T) {
			require.Empty(t, reg.ResolveOsToOsBundle(host))
			require.Empty(t, reg.ListK8s(host))
		})
	}
}

func TestNewInstallerUbuntu2604(t *testing.T) {
	downloader := installer.NewBundleDownloader("k8s", "repoAddr", "downloadPath", logr.Discard())

	for _, arch := range []string{"amd64", "arm64"} {
		t.Run(arch, func(t *testing.T) {
			inst, err := installer.NewInstaller(context.Background(), "Ubuntu 26.04", arch, "v1.32.2", downloader, false)
			require.NoError(t, err)
			require.NotNil(t, inst)
			require.NotEmpty(t, inst.Install())
			require.NotEmpty(t, inst.Uninstall())
		})
	}
}
