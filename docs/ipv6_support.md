# IPv6 and dual-stack support

BYOH does not have a separate "IPv6 mode" — there's no flag or CRD field to turn on. Addressing is
plain strings throughout (`CONTROL_PLANE_ENDPOINT_IP`, the `ByoCluster` control-plane endpoint, the
agent's own network status), so an IPv6 or dual-stack setup follows the exact same workflow as
[Getting Started](getting_started.md), with an IPv6 literal wherever the docs there say to use an
IP.

This page covers what to expect, what to check before you rely on it, and where to look if
failover doesn't behave the way you expect. It does not introduce a new feature — it documents
behavior that already exists in the current code, verified while auditing IPv6 support.

## What works today

- **Host registration and network status.** The agent enumerates every interface and address on
  the host (`net.Interfaces()`/`iface.Addrs()`), and independently checks for a default route on
  both IPv4 and IPv6. A host with only an IPv6 default route (no IPv4 gateway at all) still
  registers correctly and gets its default interface detected. When the IPv4 and IPv6 default
  routes are on different NICs, both NICs are marked `isDefault`, and the default interface
  (kube-vip's `vip_interface`, and where a reset removes the VIP) is the IPv4 one.
- **Control-plane VIP failover.** The kube-vip static pod every BYOH control-plane template ships
  is configured with `vip_arp: "true"`. kube-vip inspects the VIP address itself and automatically
  sends IPv4 gratuitous ARP or IPv6 neighbor advertisements (NDP) accordingly — there is no separate
  flag to set for NDP. This was confirmed by tracing the actual code path kube-vip runs in this
  configuration, and by a live test: bringing up the same kube-vip logic against a real IPv6
  address on an isolated network and confirming (via `tcpdump` and a peer's `ip -6 neigh` table)
  that it sends a real NDP advertisement and that the VIP resolves and responds correctly.

## Setting up an IPv6 or dual-stack control-plane endpoint

Follow [Getting Started](getting_started.md) as normal, with one change: set
`CONTROL_PLANE_ENDPOINT_IP` to an IPv6 literal instead of an IPv4 one.

```shell
CONTROL_PLANE_ENDPOINT_IP=2001:db8::10 clusterctl generate cluster byoh-cluster \
  --infrastructure byoh \
  --kubernetes-version v1.26.6 \
  --control-plane-machine-count 1 \
  --worker-machine-count 1 > cluster.yaml
```

The same constraint that applies to an IPv4 `CONTROL_PLANE_ENDPOINT_IP` applies here: it must be an
address on the same subnet as your control-plane hosts, and not one already in use.

For a multi-node control plane, the hosts also need real IPv6 (or dual-stack) connectivity to each
other on that subnet — same requirement as IPv4, just for the other address family.

## Node IPs on dual-stack hosts

BYOH has no cloud provider to set a node's addresses, so a dual-stack node needs kubelet's
`--node-ip=<IPv4>,<IPv6>`. The value is different on every host, and the bootstrap data is rendered
before a host is picked, so the agent fills it in. Templates read two values:

| Template value | What the agent picks |
|---|---|
| `{{ .NodeIPv4 }}` | The first IPv4 address on the IPv4 default-route interface |
| `{{ .NodeIPv6 }}` | The one global IPv6 address, ULA included, on the IPv6 default-route interface. On a host without an IPv6 default route, on the IPv4 default-route interface instead |

For example, in a v1beta1 `KubeadmConfigTemplate`'s `spec.template.spec`:

```yaml
joinConfiguration:
  nodeRegistration:
    kubeletExtraArgs:
      node-ip: "{{ .NodeIPv4 }},{{ .NodeIPv6 }}"
```

The agent picks both addresses when it registers, from the same data it reports in
`status.network`. So you can check a host before using it: the interface in
`ip -6 route show default` needs exactly one global IPv6 address. Addresses on other interfaces are
never used. This includes an IPv6 address on the IPv4 NIC of a two-NIC host, and `cilium_host`,
which keeps a pod-range address after a reset. `status.network` marks both default-route interfaces
`isDefault` without saying which family, so it doesn't tell you which interface the agent reads.

If the host has no such address, or more than one, the bootstrap fails instead of guessing. The
`BootstrapK8sNodeFailed` event and the `K8sNodeBootstrapSucceeded` condition on the ByoHost say why,
with the file that asked for the address, for example:

```text
/run/kubeadm/kubeadm-join-config.yaml: 2 global IPv6 addresses (2001:db8::5, 2001:db8::abcd) on IPv6 default-route interface ens3; leave one, then restart the agent
```

Other template errors, such as a typo in a `{{ }}` action, are only in the agent log
(`/var/log/pf9/byoh/byoh-agent.log`). Their text can quote the file, so the agent doesn't put it on
the ByoHost.

To fix the host:

- Put its IPv6 address on the interface that has the IPv6 default route. A host without an IPv6
  default route can have it on the IPv4 default-route interface instead.
- Leave one global IPv6 address on that interface. Turn off temporary addresses
  (`net.ipv6.conf.<interface>.use_tempaddr=0`).
- Restart the agent with `systemctl restart pf9-byohost-agent`. It picks the addresses again, and
  the bootstrap retries on its own.

The addresses stay fixed until the agent restarts. If a host's addresses change after the agent
started, restart the agent before the host is used.

Templates that don't use `.NodeIPv4` or `.NodeIPv6` are unaffected. A host running an older agent
fails a template that does use them, with `can't evaluate field NodeIPv6`. IPv6-only hosts and
IPv6-first ordering are not covered.

## Things to check if the control-plane VIP doesn't fail over

- **The host actually has IPv6 connectivity on the interface kube-vip is using.** kube-vip sends
  its NDP advertisement out the interface named in `vip_interface`
  (the agent's detected default network interface) — confirm the host has a live IPv6 address and
  a working default route on that interface, e.g. `ip -6 addr show <iface>` and
  `ip -6 route show`.
- **NDP is reaching your peers.** Unlike a normal ping response, an *unsolicited* NDP advertisement
  (the kind kube-vip broadcasts on failover) only updates neighbors that already have an entry for
  that address cached — it doesn't necessarily populate a peer's neighbor table from nothing. If a
  fresh client can't reach the VIP right after a failover, that's expected until it actively
  resolves the address (e.g. its own outgoing traffic to the VIP triggers a normal neighbor
  solicitation/advertisement exchange). Check `ip -6 neigh` on a peer after some traffic to the VIP
  has actually flowed, not immediately after failover with no traffic.
- **Firewalls/security groups aren't dropping ICMPv6.** NDP is carried over ICMPv6
  (`Neighbor Solicitation`/`Neighbor Advertisement`); if anything in your network path filters
  ICMPv6, VIP resolution breaks the same way it would break IPv4 ARP if ARP were filtered.

## Known limitations

- **No automated end-to-end test coverage of IPv6/dual-stack clusters in this repo yet.** The
  behavior above is verified at the mechanism level (host network status, kube-vip's ARP/NDP
  dispatch), but there is no CI job that stands up a full IPv6 or dual-stack workload cluster.
  Treat this as "should work, mechanism confirmed correct" rather than "continuously tested."
- **No dual-stack CRD modeling.** `ByoHost`/`ByoMachine`/`ByoCluster` don't track address family as
  a separate field — a cluster is configured with one endpoint address, of whichever family you
  choose. There's no way to expose a control-plane endpoint over both IPv4 and IPv6
  simultaneously through independently-tracked addresses; kubeadm/kubelet own dual-stack cluster
  networking, outside this repo's CRDs. See
  [`docs/proposals/crd-address-family-adr.md`](proposals/crd-address-family-adr.md) for the
  reasoning behind that design choice.
