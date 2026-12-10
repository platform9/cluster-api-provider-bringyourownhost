// Copyright 2026 Platform9, Inc. All Rights Reserved.
// SPDX-License-Identifier: Apache-2.0

// nolint: nolintlint,testpackage
package registration

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/platform9/cluster-api-provider-bringyourownhost/agent/cloudinit"
	infrastructurev1beta1 "github.com/platform9/cluster-api-provider-bringyourownhost/apis/infrastructure/v1beta1"
)

func TestSelectNodeIPs(t *testing.T) {
	t.Parallel()

	lo := infrastructurev1beta1.NetworkStatus{NetworkInterfaceName: "lo", IPAddrs: []string{"127.0.0.1/8", "::1/128"}}
	// What a BYOH reset leaves behind on a Cilium host: pod-range addresses,
	// global scope, on an interface without a default route.
	ciliumHost := infrastructurev1beta1.NetworkStatus{
		NetworkInterfaceName: "cilium_host",
		IPAddrs:              []string{"10.244.1.104/32", "fd00:10:244::1f0/128", "fe80::d8a5:6dff:fe10:1/64"},
	}

	testCases := []struct {
		name             string
		network          []infrastructurev1beta1.NetworkStatus
		defaultIface     string
		ipv6DefaultIface string
		wantV4           string
		wantV4Err        string
		wantV6           string
		wantV6Err        string
	}{
		{
			name: "one NIC with both families (a Neutron port with both subnets)",
			network: []infrastructurev1beta1.NetworkStatus{
				lo,
				{
					NetworkInterfaceName: "enp3s0",
					IsDefault:            true,
					IPAddrs:              []string{"192.168.2.216/24", "fd12:3456:789a:0:f816:3eff:fe50:a861/64", "fe80::f816:3eff:fe50:a861/64"},
				},
			},
			defaultIface:     "enp3s0",
			ipv6DefaultIface: "enp3s0",
			wantV4:           "192.168.2.216",
			wantV6:           "fd12:3456:789a:0:f816:3eff:fe50:a861",
		},
		{
			name: "IPv4 and IPv6 default routes on different NICs, Cilium leftovers",
			network: []infrastructurev1beta1.NetworkStatus{
				lo,
				{NetworkInterfaceName: "ens3", IsDefault: true, IPAddrs: []string{"10.10.7.200/18", "fe80::f816:3eff:fe11:1/64"}},
				{NetworkInterfaceName: "ens4", IsDefault: true, IPAddrs: []string{"2001:db8::2159/128", "fe80::f816:3eff:fe22:2/64"}},
				ciliumHost,
			},
			defaultIface:     "ens3",
			ipv6DefaultIface: "ens4",
			wantV4:           "10.10.7.200",
			wantV6:           "2001:db8::2159",
		},
		{
			// Both NICs are marked IsDefault. Only the IPv6 default-route NIC's
			// address is the node IP; the IPv4 NIC's SLAAC address is not.
			name: "global IPv6 on both the IPv4 and the IPv6 default NIC",
			network: []infrastructurev1beta1.NetworkStatus{
				{NetworkInterfaceName: "ens3", IsDefault: true, IPAddrs: []string{"10.0.0.5/24", "2001:db8:a::5/64"}},
				{NetworkInterfaceName: "ens4", IsDefault: true, IPAddrs: []string{"2001:db8:b::7/64"}},
			},
			defaultIface:     "ens3",
			ipv6DefaultIface: "ens4",
			wantV4:           "10.0.0.5",
			wantV6:           "2001:db8:b::7",
		},
		{
			name: "IPv6 on the IPv4 default NIC, no IPv6 default route",
			network: []infrastructurev1beta1.NetworkStatus{
				{NetworkInterfaceName: "ens3", IsDefault: true, IPAddrs: []string{"10.0.0.5/24", "2001:db8::5/64"}},
			},
			defaultIface: "ens3",
			wantV4:       "10.0.0.5",
			wantV6:       "2001:db8::5",
		},
		{
			// With an IPv6 default route, the IPv4 NIC is not a fallback.
			name: "IPv6 default NIC with only a link-local address",
			network: []infrastructurev1beta1.NetworkStatus{
				{NetworkInterfaceName: "ens3", IsDefault: true, IPAddrs: []string{"10.0.0.5/24", "2001:db8:a::5/64"}},
				{NetworkInterfaceName: "ens4", IsDefault: true, IPAddrs: []string{"fe80::f816:3eff:fe22:2/64"}},
			},
			defaultIface:     "ens3",
			ipv6DefaultIface: "ens4",
			wantV4:           "10.0.0.5",
			wantV6Err:        "no global IPv6 address on IPv6 default-route interface ens4",
		},
		{
			name: "IPv6 only on a NIC without a default route",
			network: []infrastructurev1beta1.NetworkStatus{
				{NetworkInterfaceName: "ens3", IsDefault: true, IPAddrs: []string{"10.10.7.200/18"}},
				{NetworkInterfaceName: "ens4", IPAddrs: []string{"2001:db8::2159/128"}},
			},
			defaultIface: "ens3",
			wantV4:       "10.10.7.200",
			wantV6Err:    "no global IPv6 address on IPv4 default-route interface ens3 (the host has no IPv6 default route)",
		},
		{
			name: "two global IPv6 addresses on the default NIC",
			network: []infrastructurev1beta1.NetworkStatus{
				{NetworkInterfaceName: "ens3", IsDefault: true, IPAddrs: []string{"10.0.0.5/24", "2001:db8::5/64", "2001:db8::abcd/128"}},
			},
			defaultIface:     "ens3",
			ipv6DefaultIface: "ens3",
			wantV4:           "10.0.0.5",
			wantV6Err:        "2 global IPv6 addresses (2001:db8::5, 2001:db8::abcd) on IPv6 default-route interface ens3",
		},
		{
			name: "IPv4-only host",
			network: []infrastructurev1beta1.NetworkStatus{
				{NetworkInterfaceName: "ens3", IsDefault: true, IPAddrs: []string{"10.0.0.5/24", "fe80::1/64"}},
			},
			defaultIface: "ens3",
			wantV4:       "10.0.0.5",
			wantV6Err:    "no global IPv6 address on IPv4 default-route interface ens3 (the host has no IPv6 default route)",
		},
		{
			name: "no default route",
			network: []infrastructurev1beta1.NetworkStatus{
				{NetworkInterfaceName: "ens3", IPAddrs: []string{"10.0.0.5/24", "2001:db8::5/64"}},
			},
			wantV4Err: "the host has no default route",
			wantV6Err: "the host has no default route",
		},
		{
			name: "IPv6 default route only, IPv4 on-link on the same NIC",
			network: []infrastructurev1beta1.NetworkStatus{
				{NetworkInterfaceName: "ens3", IsDefault: true, IPAddrs: []string{"10.0.0.5/24", "2001:db8::5/64"}},
			},
			defaultIface:     "ens3",
			ipv6DefaultIface: "ens3",
			wantV4:           "10.0.0.5",
			wantV6:           "2001:db8::5",
		},
		{
			name: "no IPv4 address on the default NIC",
			network: []infrastructurev1beta1.NetworkStatus{
				{NetworkInterfaceName: "ens4", IsDefault: true, IPAddrs: []string{"2001:db8::5/64"}},
			},
			defaultIface:     "ens4",
			ipv6DefaultIface: "ens4",
			wantV4Err:        "no IPv4 on default-route interface ens4",
			wantV6:           "2001:db8::5",
		},
		{
			name: "IPv4 link-local and a kube-vip VIP around the host's address",
			network: []infrastructurev1beta1.NetworkStatus{
				{NetworkInterfaceName: "ens3", IsDefault: true, IPAddrs: []string{"169.254.10.1/16", "10.0.0.5/24", "10.0.0.100/32"}},
			},
			defaultIface: "ens3",
			wantV4:       "10.0.0.5",
			wantV6Err:    "no global IPv6 address on IPv4 default-route interface ens3",
		},
		{
			name: "bare addresses without a prefix",
			network: []infrastructurev1beta1.NetworkStatus{
				{NetworkInterfaceName: "ens3", IsDefault: true, IPAddrs: []string{"10.0.0.5", "2001:db8::5"}},
			},
			defaultIface:     "ens3",
			ipv6DefaultIface: "ens3",
			wantV4:           "10.0.0.5",
			wantV6:           "2001:db8::5",
		},
	}

	for _, tc := range testCases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			gotV4, err := selectIPv4(tc.network, tc.defaultIface).get()
			if tc.wantV4Err != "" {
				assert.ErrorContains(t, err, tc.wantV4Err)
				assert.Empty(t, gotV4)
			} else {
				assert.NoError(t, err)
				assert.Equal(t, tc.wantV4, gotV4)
			}

			gotV6, err := selectIPv6(tc.network, tc.defaultIface, tc.ipv6DefaultIface).get()
			if tc.wantV6Err != "" {
				assert.ErrorContains(t, err, tc.wantV6Err)
				assert.Empty(t, gotV6)
			} else {
				assert.NoError(t, err)
				assert.Equal(t, tc.wantV6, gotV6)
			}
		})
	}
}

// Bootstrap data reads the node IPs through the agent's template parser. A
// dual-stack template fails on a host without an IPv6 node address, and
// templates that don't ask for the node IPs are unaffected.
func TestHostInfo_TemplateNodeIPs(t *testing.T) {
	t.Parallel()

	const nodeIPTemplate = "node-ip: {{ .NodeIPv4 }},{{ .NodeIPv6 }}"

	dualStack := []infrastructurev1beta1.NetworkStatus{
		{NetworkInterfaceName: "ens3", IsDefault: true, IPAddrs: []string{"10.10.7.200/18"}},
		{NetworkInterfaceName: "ens4", IsDefault: true, IPAddrs: []string{"2001:db8::2159/128"}},
	}
	ipv4Only := []infrastructurev1beta1.NetworkStatus{
		{NetworkInterfaceName: "ens3", IsDefault: true, IPAddrs: []string{"10.10.7.200/18"}},
	}

	testCases := []struct {
		name string
		// network is nil for a host that never registered.
		network          []infrastructurev1beta1.NetworkStatus
		ipv6DefaultIface string
		template         string
		want             string
		// wantErr is the NodeIPError text, the part of the error the reconciler
		// shows on the ByoHost.
		wantErr string
	}{
		{
			name:             "dual-stack host",
			network:          dualStack,
			ipv6DefaultIface: "ens4",
			template:         nodeIPTemplate,
			want:             "node-ip: 10.10.7.200,2001:db8::2159",
		},
		{
			name:     "IPv4-only host",
			network:  ipv4Only,
			template: nodeIPTemplate,
			wantErr: "no global IPv6 address on IPv4 default-route interface ens3 " +
				"(the host has no IPv6 default route); add one, then restart the agent",
		},
		{
			name:     "template without node IPs",
			network:  ipv4Only,
			template: "name: {{ .ByoHostName }} iface: {{ .DefaultNetworkInterfaceName }}",
			want:     "name: host-1 iface: ens3",
		},
		{
			name:     "host that never registered",
			template: nodeIPTemplate,
			wantErr:  errNodeIPsNotSet.Error(),
		},
	}

	for _, tc := range testCases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			// ens3 holds the IPv4 default route. The dual-stack host also has
			// its IPv6 default route on ens4.
			info := HostInfo{DefaultNetworkInterfaceName: "ens3", ByoHostName: "host-1"}
			if tc.network != nil {
				info.nodeIPs = &nodeIPs{
					v4: selectIPv4(tc.network, "ens3"),
					v6: selectIPv6(tc.network, "ens3", tc.ipv6DefaultIface),
				}
			}
			got, err := cloudinit.TemplateParser{Template: info}.ParseTemplate(tc.template)

			if tc.wantErr != "" {
				// The reconciler finds this through text/template's wrapping to
				// show on the ByoHost.
				var nodeIPErr *NodeIPError
				require.ErrorAs(t, err, &nodeIPErr)
				assert.Equal(t, tc.wantErr, nodeIPErr.Error())
				return
			}
			require.NoError(t, err)
			assert.Equal(t, tc.want, got)
		})
	}
}
