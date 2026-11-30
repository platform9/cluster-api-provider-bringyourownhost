// Copyright 2026 Platform9, Inc. All Rights Reserved.
// SPDX-License-Identifier: Apache-2.0

package algo

import (
	"context"
)

const (
	// systemdCgroupConfig2604 is the command to enable systemd cgroup in containerd for Ubuntu 26.04
	systemdCgroupConfig2604 = "sed -i s/SystemdCgroup\\ =\\ false/SystemdCgroup\\ =\\ true/ /etc/containerd/config.toml"
)

// Ubuntu26_04Installer represent the installer implementation for ubuntu26.04.* os distribution
type Ubuntu26_04Installer struct {
	*BaseUbuntuInstaller
}

// NewUbuntu26_04Installer will return new Ubuntu26_04Installer instance
func NewUbuntu26_04Installer(ctx context.Context, arch, bundleAddrs string, skipKernelModuleCleanup bool) (*Ubuntu26_04Installer, error) {
	base, err := NewBaseUbuntuInstaller(ctx, arch, bundleAddrs, systemdCgroupConfig2604, skipKernelModuleCleanup)
	if err != nil {
		return nil, err
	}
	return &Ubuntu26_04Installer{
		BaseUbuntuInstaller: base,
	}, nil
}

// Install will return k8s install script
func (s *Ubuntu26_04Installer) Install() string {
	return s.BaseUbuntuInstaller.Install()
}

// Uninstall will return k8s uninstall script
func (s *Ubuntu26_04Installer) Uninstall() string {
	return s.BaseUbuntuInstaller.Uninstall()
}
