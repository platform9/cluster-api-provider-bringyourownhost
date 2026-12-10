// Copyright 2021 VMware, Inc. All Rights Reserved.
// Copyright 2026 Platform9, Inc. All Rights Reserved.
// SPDX-License-Identifier: Apache-2.0

package registration

import (
	"context"
	"errors"
	"fmt"
	"net"
	"os"
	"os/exec"
	"regexp"
	"runtime"
	"strings"

	"github.com/jackpal/gateway"
	pkgerrors "github.com/pkg/errors"
	infrastructurev1beta1 "github.com/platform9/cluster-api-provider-bringyourownhost/apis/infrastructure/v1beta1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	klog "k8s.io/klog/v2"
	"sigs.k8s.io/cluster-api/util/patch"
	"sigs.k8s.io/controller-runtime/pkg/client"
)

var (
	// LocalHostRegistrar is a HostRegistrar that registers the local host.
	LocalHostRegistrar *HostRegistrar

	// ErrIdentityConflict means a ByoHost with the same name exists and belongs to
	// a different identity.
	ErrIdentityConflict = errors.New("byohost belongs to another identity")
)

// HostInfo contains information about the host.
type HostInfo struct {
	DefaultNetworkInterfaceName string
	// ByoHostName is the name of the host's ByoHost. Cloud-init bootstrap data
	// reads it as .ByoHostName.
	ByoHostName string
	// ipv6DefaultInterface is the interface holding the IPv6 default route,
	// found with DefaultNetworkInterfaceName. Empty if the host has none.
	ipv6DefaultInterface string
	// nodeIPs are picked at registration from the reported network status,
	// and nil before that. Bootstrap data reads them as .NodeIPv4 and .NodeIPv6.
	nodeIPs *nodeIPs
}

// HostRegistrar used to register a host.
type HostRegistrar struct {
	K8sClient   client.Client
	ByoHostInfo HostInfo
	// Identity is the common name of the agent's client certificate.
	Identity string
}

// Register is called on agent startup
// This function registers the byohost as available capacity in the management cluster
// If the CR is already present for the same identity, we consider this to be a restart / reboot of the agent process
// If it has another identity it is never patched and ErrIdentityConflict is returned.
func (hr *HostRegistrar) Register(ctx context.Context, byoHostName, namespace string, hostLabels map[string]string) error {
	klog.Info("Registering ByoHost")
	byoHost := &infrastructurev1beta1.ByoHost{}
	err := hr.K8sClient.Get(ctx, types.NamespacedName{Name: byoHostName, Namespace: namespace}, byoHost)
	if err != nil {
		if !apierrors.IsNotFound(err) {
			klog.Errorf("error getting host %s in namespace %s, err=%v", byoHostName, namespace, err)
			return err
		}
		byoHost = &infrastructurev1beta1.ByoHost{
			TypeMeta: metav1.TypeMeta{
				Kind:       "ByoHost",
				APIVersion: "infrastructure.cluster.x-k8s.io/v1beta1",
			},
			ObjectMeta: metav1.ObjectMeta{
				Name:      byoHostName,
				Namespace: namespace,
				Labels:    hostLabels,
			},
			Spec:   infrastructurev1beta1.ByoHostSpec{},
			Status: infrastructurev1beta1.ByoHostStatus{},
		}
		err = hr.K8sClient.Create(ctx, byoHost)
		if err != nil {
			klog.Errorf("error creating host %s in namespace %s, err=%v", byoHostName, namespace, err)
			return err
		}
	} else if hr.Identity != "" && byoHost.Spec.Identity != "" && byoHost.Spec.Identity != hr.Identity {
		return fmt.Errorf("byohost %s/%s was created by %q and this agent is %q, decommission the host first: %w",
			namespace, byoHostName, byoHost.Spec.Identity, hr.Identity, ErrIdentityConflict)
	}

	// run it at startup or reboot
	return hr.UpdateHost(ctx, byoHost)
}

// UpdateHost updates the network interface and host platform details status for the host
func (hr *HostRegistrar) UpdateHost(ctx context.Context, byoHost *infrastructurev1beta1.ByoHost) error {
	klog.Info("Add Network Info")
	helper, err := patch.NewHelper(byoHost, hr.K8sClient)
	if err != nil {
		return err
	}

	byoHost.Status.Network = hr.GetNetworkStatus()
	hr.ByoHostInfo.nodeIPs = &nodeIPs{
		v4: selectIPv4(byoHost.Status.Network, hr.ByoHostInfo.DefaultNetworkInterfaceName),
		v6: selectIPv6(byoHost.Status.Network, hr.ByoHostInfo.DefaultNetworkInterfaceName, hr.ByoHostInfo.ipv6DefaultInterface),
	}
	klog.Infof("Node IPs: IPv4 %s, IPv6 %s", hr.ByoHostInfo.nodeIPs.v4, hr.ByoHostInfo.nodeIPs.v6)

	klog.Info("Attach Host Platform details")
	if byoHost.Status.HostDetails, err = hr.getHostInfo(); err != nil {
		return err
	}

	if byoHost.Labels == nil {
		byoHost.Labels = map[string]string{}
	}
	byoHost.Labels[infrastructurev1beta1.HostArchitectureLabel] = byoHost.Status.HostDetails.Architecture
	if family := GetOSFamily(exec.LookPath); family != "" {
		byoHost.Labels[infrastructurev1beta1.HostOSFamilyLabel] = family
	}

	return helper.Patch(ctx, byoHost)
}

// GetOSFamily reports which package manager this host uses, by probing for
// dpkg or rpm on PATH. This is what actually determines which install
// command an agent upgrade can run — unlike parsing the free-text OS name
// getOperatingSystem returns, which was never meant to answer that question.
func GetOSFamily(lookPath func(string) (string, error)) string {
	if _, err := lookPath("dpkg"); err == nil {
		return infrastructurev1beta1.HostOSFamilyDebian
	}
	if _, err := lookPath("rpm"); err == nil {
		return infrastructurev1beta1.HostOSFamilyRHEL
	}
	return ""
}

// netInterface decouples GetNetworkStatus from net.Interface so tests can
// supply fake interfaces without a real OS routing table.
type netInterface struct {
	Name    string
	Flags   net.Flags
	MACAddr string
	Addrs   []net.Addr
}

func systemInterfaces() ([]netInterface, error) {
	ifaces, err := net.Interfaces()
	if err != nil {
		return nil, err
	}
	result := make([]netInterface, 0, len(ifaces))
	for _, iface := range ifaces {
		addrs, err := iface.Addrs()
		if err != nil {
			continue
		}
		result = append(result, netInterface{
			Name:    iface.Name,
			Flags:   iface.Flags,
			MACAddr: iface.HardwareAddr.String(),
			Addrs:   addrs,
		})
	}
	return result, nil
}

// GetNetworkStatus returns the network interface(s) status for the host
func (hr *HostRegistrar) GetNetworkStatus() []infrastructurev1beta1.NetworkStatus {
	return hr.getNetworkStatus(gateway.DiscoverInterface, gateway.DiscoverInterfaceIPv6, systemInterfaces)
}

func (hr *HostRegistrar) getNetworkStatus(
	discoverIPv4 func() (net.IP, error),
	discoverIPv6 func() (net.IP, error),
	interfaces func() ([]netInterface, error),
) []infrastructurev1beta1.NetworkStatus {

	Network := make([]infrastructurev1beta1.NetworkStatus, 0)

	var ipv4Default, ipv6Default net.IP
	if ip, err := discoverIPv4(); err == nil {
		ipv4Default = ip
	}
	if ip, err := discoverIPv6(); err == nil {
		ipv6Default = ip
	}

	ifaces, err := interfaces()
	if err != nil {
		return Network
	}

	// Both default-route interfaces are marked IsDefault, but
	// DefaultNetworkInterfaceName stays the IPv4 one: reset removes the
	// control-plane VIP from it, and templates use it as kube-vip's interface.
	// The IPv6 one is used only on a host with no IPv4 default route. It is
	// also kept as ipv6DefaultInterface, the only interface .NodeIPv6 reads.
	var ipv4DefaultName, ipv6DefaultName string
	for _, iface := range ifaces {
		netStatus := infrastructurev1beta1.NetworkStatus{}

		if iface.Flags&net.FlagUp > 0 {
			netStatus.Connected = true
		}

		netStatus.MACAddr = iface.MACAddr
		netStatus.NetworkInterfaceName = iface.Name
		for _, addr := range iface.Addrs {
			var ip net.IP
			switch v := addr.(type) {
			case *net.IPNet:
				ip = v.IP
			case *net.IPAddr:
				ip = v.IP
			}
			switch {
			case ip == nil:
			case ip.Equal(ipv4Default):
				netStatus.IsDefault = true
				ipv4DefaultName = iface.Name
			case ip.Equal(ipv6Default):
				netStatus.IsDefault = true
				ipv6DefaultName = iface.Name
			}
			netStatus.IPAddrs = append(netStatus.IPAddrs, addr.String())
		}
		Network = append(Network, netStatus)
	}

	// DefaultNetworkInterfaceName is used to remove VIP from that interface during the host cleanup.
	// It is set to ipv4 default route interface if exists, otherwise, both DefaultNetworkInterfaceName and
	// ipv6DefaultInterface is set to the ipv6 default route interface.
	// DefaultNetworkInterfaceName here may drift with where the VIP is actually bounded ( KAAP-2780 )
	switch {
	case ipv4DefaultName != "":
		hr.ByoHostInfo.DefaultNetworkInterfaceName = ipv4DefaultName
	case ipv6DefaultName != "":
		hr.ByoHostInfo.DefaultNetworkInterfaceName = ipv6DefaultName
	}
	hr.ByoHostInfo.ipv6DefaultInterface = ipv6DefaultName
	return Network
}

// getHostInfo gets the host platform details.
func (hr *HostRegistrar) getHostInfo() (infrastructurev1beta1.HostInfo, error) {
	hostInfo := infrastructurev1beta1.HostInfo{}

	hostInfo.Architecture = runtime.GOARCH
	hostInfo.OSName = runtime.GOOS

	if distribution, err := getOperatingSystem(os.ReadFile); err != nil {
		return hostInfo, pkgerrors.Wrap(err, "failed to get host operating system image")
	} else {
		hostInfo.OSImage = distribution
	}
	return hostInfo, nil
}

// getOperatingSystem gets the name of the current operating system image.
func getOperatingSystem(f func(string) ([]byte, error)) (string, error) {
	rex := regexp.MustCompile("(PRETTY_NAME)=(.*)")

	bytes, err := f("/etc/os-release")
	if err != nil && os.IsNotExist(err) {
		// /usr/lib/os-release in stateless systems like Clear Linux
		bytes, err = f("/usr/lib/os-release")
	}
	if err != nil {
		return "", fmt.Errorf("error opening file : %v", err)
	}
	line := rex.FindAllStringSubmatch(string(bytes), -1)
	if len(line) > 0 {
		return strings.Trim(line[0][2], "\""), nil
	}
	return "Unknown", nil
}

func GetMachineID(f func(string) ([]byte, error)) (string, error) {
	bytes, err := f("/etc/machine-id")
	if err != nil && os.IsNotExist(err) {
		bytes, err = f("/var/lib/dbus/machine-id")
	}
	if err != nil {
		return "", fmt.Errorf("error opening file : %v", err)
	}
	return strings.TrimSpace(string(bytes)), nil
}
