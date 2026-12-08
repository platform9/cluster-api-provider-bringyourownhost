// Copyright 2026 Platform9, Inc. All Rights Reserved.
// SPDX-License-Identifier: Apache-2.0

package registration

import (
	"errors"
	"fmt"
	"net"
	"strings"

	infrastructurev1beta1 "github.com/platform9/cluster-api-provider-bringyourownhost/apis/infrastructure/v1beta1"
)

// errNodeIPsNotSet is returned for a HostInfo that never went through
// registration, which is where the node IPs are picked.
var errNodeIPsNotSet = errors.New("node IPs are not set: the host has not registered")

// nodeIPs are the host's addresses for kubelet's --node-ip, picked at
// registration.
type nodeIPs struct {
	v4, v6 nodeIP
}

// nodeIP is an address for kubelet's --node-ip, or the reason the host has none.
type nodeIP struct {
	ip  string
	err error
}

func (n nodeIP) get() (string, error) {
	if n.ip == "" && n.err == nil {
		return "", errNodeIPsNotSet
	}
	return n.ip, n.err
}

func (n nodeIP) String() string {
	ip, err := n.get()
	if err != nil {
		return "none (" + err.Error() + ")"
	}
	return ip
}

// NodeIPv4 returns the host's IPv4 address for kubelet's --node-ip. Bootstrap
// templates read it as {{ .NodeIPv4 }}. If the host has none, rendering fails
// with the reason.
func (h HostInfo) NodeIPv4() (string, error) {
	if h.nodeIPs == nil {
		return "", errNodeIPsNotSet
	}
	return h.nodeIPs.v4.get()
}

// NodeIPv6 returns the host's IPv6 address for kubelet's --node-ip. Bootstrap
// templates read it as {{ .NodeIPv6 }}. If the host has none, or more than one
// candidate, rendering fails with the reason.
func (h HostInfo) NodeIPv6() (string, error) {
	if h.nodeIPs == nil {
		return "", errNodeIPsNotSet
	}
	return h.nodeIPs.v6.get()
}

// selectNodeIPs picks kubelet's node IPs from the network status the agent
// reports on its ByoHost, so the agent and anything that reads the ByoHost get
// the same answer.
//
//   - IPv4: the first global unicast IPv4 address on defaultInterface, the IPv4
//     default-route interface. This is the address the IPv4 default-route
//     lookup returns.
//   - IPv6: the one global unicast IPv6 address, ULA included, on the
//     interfaces marked IsDefault. Other interfaces are never looked at: they
//     can hold addresses that aren't the host's, such as the pod-range address
//     Cilium's cilium_host keeps after a reset. No address, or more than one,
//     is an error. The agent does not guess.
func selectNodeIPs(network []infrastructurev1beta1.NetworkStatus, defaultInterface string) *nodeIPs {
	return &nodeIPs{v4: selectIPv4(network, defaultInterface), v6: selectIPv6(network)}
}

func selectIPv4(network []infrastructurev1beta1.NetworkStatus, defaultInterface string) nodeIP {
	if defaultInterface == "" {
		return nodeIP{err: errors.New("no IPv4 node address: the host has no default route")}
	}
	for _, iface := range network {
		if iface.NetworkInterfaceName != defaultInterface {
			continue
		}
		for _, addr := range iface.IPAddrs {
			if ip := parseAddr(addr); ip.To4() != nil && ip.IsGlobalUnicast() {
				return nodeIP{ip: ip.String()}
			}
		}
	}
	return nodeIP{err: fmt.Errorf("no IPv4 on default-route interface %s", defaultInterface)}
}

func selectIPv6(network []infrastructurev1beta1.NetworkStatus) nodeIP {
	var ifaces, found []string
	for _, iface := range network {
		if !iface.IsDefault {
			continue
		}
		ifaces = append(ifaces, iface.NetworkInterfaceName)
		for _, addr := range iface.IPAddrs {
			if ip := parseAddr(addr); ip != nil && ip.To4() == nil && ip.IsGlobalUnicast() {
				found = append(found, ip.String())
			}
		}
	}

	switch {
	case len(ifaces) == 0:
		return nodeIP{err: errors.New("no IPv6 node address: the host has no default route")}
	case len(found) == 0:
		return nodeIP{err: fmt.Errorf(
			"no IPv6 node address: no global IPv6 address on default-route interfaces %s; add one, then restart the agent",
			strings.Join(ifaces, ", "))}
	case len(found) > 1:
		return nodeIP{err: fmt.Errorf(
			"no IPv6 node address: %d global IPv6 addresses on default-route interfaces %s (%s); leave one, then restart the agent",
			len(found), strings.Join(ifaces, ", "), strings.Join(found, ", "))}
	}
	return nodeIP{ip: found[0]}
}

// parseAddr parses an IPAddrs entry: "address/prefix" for an interface
// address, or a bare address. It returns nil for anything else.
func parseAddr(s string) net.IP {
	if ip, _, err := net.ParseCIDR(s); err == nil {
		return ip
	}
	return net.ParseIP(s)
}
