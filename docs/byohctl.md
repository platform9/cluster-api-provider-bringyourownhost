# byohctl

`byohctl` (`cmd/byohctl`) is a CLI that automates a BYOH host's lifecycle: onboarding, rehoming,
deauthorising, and decommissioning. Today, its primary `onboard` flow authenticates against a Platform9
management plane to do that — a coupling that's considered a mistake and is expected to go away
as `byohctl` moves toward being vendor-neutral. Treat that dependency as an implementation detail
of the current `onboard` flow, not as what `byohctl` is for.

## Commands

- `byohctl onboard` - authenticate, install the agent, and register the host.
- `byohctl deauthorise` - deauthorise a host from its byo cluster.
- `byohctl decommission` - decommission a host from the management cluster.
- `byohctl rehome` - point a host at a new management cluster, see
  [Moving to a new management cluster](#moving-to-a-new-management-cluster).
- `byohctl version` - print the version information.

Run `byohctl <command> --help` for the full flag list of each.

## Installation

`byohctl` ships inside the agent deb/rpm package (currently named `pf9-byohost-agent`; expected to
be renamed to drop the `pf9-` prefix), at `/usr/bin/byohctl`. Installing or upgrading that package
is what keeps `byohctl` itself current — there's no separate `byohctl upgrade` step.

### If you already have the agent package installed

`byohctl` is already on your `PATH` at `/usr/bin/byohctl`. Just run `byohctl <command>`.

### If you're bootstrapping a host that doesn't have the package yet

You'll typically obtain a standalone `byohctl` binary to run `byohctl onboard`, which installs the
agent package (and, from that point on, `byohctl` itself) for you. To make sure this initial copy
gets superseded by the package-managed one instead of quietly shadowing it forever, install it to
the canonical path before running it, rather than invoking it from wherever it was downloaded:

```shell
chmod +x ./byohctl
sudo install -m 0755 ./byohctl /usr/bin/byohctl
sudo byohctl onboard ...
```

From then on, always invoke it as `byohctl` (resolved via `PATH`), not by its download path (e.g.
`./byohctl`) or a copy kept elsewhere. `onboard`'s package install will overwrite
`/usr/bin/byohctl` in place on every future upgrade; a copy anywhere else never gets that update
and will silently drift out of date.

If `byohctl` ever detects it isn't running from `/usr/bin/byohctl`, it warns — worth acting on
before relying on that copy further. If nothing is installed at the canonical path yet, the
warning names the exact `install` command to fix it. If something's already there, it never
suggests overwriting it: that copy is package-managed and stays current through agent package
upgrades regardless of which binary happens to carry a newer version string, so the warning
instead tells you to use it. This warning is skipped for
`onboard` itself, since a successful `onboard` run installs the canonical copy for you; it applies
to every other command (`deauthorise`, `decommission`, `rehome`, `version`).

## Moving to a new management cluster

After `clusterctl move`, the ByoHosts are in the new management cluster but the agents still
connect to the old one. Run `byohctl rehome` on each host to switch its agent over. The host keeps
its ByoHost name, and Kubernetes is not reinstalled.

The move takes every ByoHost in the namespace, including hosts that aren't part of a cluster yet.
Those need to be rehomed too.

`rehome` only works for hosts that have their own certificate, which means they were onboarded with
`--cert-auth` or `--bootstrap-kubeconfig`. Hosts onboarded with the default token flow can't be
rehomed. Don't move a namespace that has any.

### Before the move

1. Install the same BYOH provider version in both management clusters, then upgrade
   `pf9-byohost-agent` to that version on every host. If you use `ByoHostAgentUpgrade`, wait until
   it finishes, because it isn't moved.

2. Check the identity and the install annotations:

   ```shell
   kubectl get byohosts -n <namespace> -o custom-columns='NAME:.metadata.name,IDENTITY:.spec.identity,MACHINE:.metadata.labels.byoh\.infrastructure\.cluster\.x-k8s\.io/byomachine-name,INSTALLED:.metadata.annotations.byoh\.infrastructure\.cluster\.x-k8s\.io/k8s-installed-for,BOOTSTRAPPED:.metadata.annotations.byoh\.infrastructure\.cluster\.x-k8s\.io/k8s-bootstrapped-for'
   ```

   Every host needs an `IDENTITY`. If a host has a value under `MACHINE`, it should have the same
   value under `INSTALLED` and `BOOTSTRAPPED`. `INSTALLED` is empty if the agent runs with
   `--skip-installation`.

   Don't start the move while any of these are missing. The ByoHost status is lost in the move, and
   the annotations are how the agent knows that its node is already set up. Older agents don't
   write them, so a missing value usually means the agent on that host hasn't been upgraded.

3. For both clusters, use a kubeconfig whose user is in the `system:masters` group. The ByoHost
   webhook blocks the move for other admin users. A kubeconfig from `clusterctl get kubeconfig`
   works, but `/etc/kubernetes/admin.conf` doesn't if the cluster was created with kubeadm 1.29 or
   later.

### Move and rehome

1. Move the cluster:

   ```shell
   clusterctl move -n <namespace> --to-kubeconfig new.kubeconfig
   ```

2. Create a `BootstrapKubeconfig` for each host in the new management cluster. Set `hostName` to
   the ByoHost name without its random suffix, so `w1` for `w1-b4jtc`. Set `apiserver` to an
   address the host can reach. Set `reissueIdentity` to the `IDENTITY` of the ByoHost, from the
   check before the move. Without it the approver denies the certificate request, because the
   ByoHost already holds that identity.

   ```yaml
   apiVersion: infrastructure.cluster.x-k8s.io/v1beta1
   kind: BootstrapKubeconfig
   metadata:
     name: rehome-w1
     namespace: <namespace>
   spec:
     hostName: w1
     apiserver: https://<new-management-cluster>:6443
     certificate-authority-data: <base64 CA of the new management cluster>
     reissueIdentity: byoh:host:<namespace>:w1-b4jtc
   ```

   Setting `reissueIdentity` needs the `reissue` verb on `bootstrapkubeconfigs` in the namespace.
   Members of `system:masters` already have it. Any other user who creates the BootstrapKubeconfig
   needs the reissuer ClusterRole, bound with a RoleBinding in the namespace. The Helm chart
   installs the role as `byoh-identity-reissuer`, and a Kustomize install names it
   `identity-reissuer`. Use the name your install has:

   ```shell
   kubectl --kubeconfig new.kubeconfig create rolebinding byoh-identity-reissuer \
     --clusterrole=<byoh-identity-reissuer or identity-reissuer> \
     --user=<user> \
     -n <namespace>
   ```

   The field cannot be changed after creation. The tenant part of the identity must equal the
   namespace of the object, or the webhook rejects it. The host name part must equal `hostName`.
   The ByoHost that holds the identity must already exist in the new cluster, which
   `clusterctl move` takes care of. Without exactly one such ByoHost, the approver denies the
   request with "reissue of common name ... needs exactly one ByoHost that holds it, found N".

3. Save the generated kubeconfig and copy it to the host. You have 30 minutes to use it before it
   expires.

   ```shell
   secret=$(kubectl --kubeconfig new.kubeconfig get bootstrapkubeconfig rehome-w1 -n <namespace> -o jsonpath='{.status.credentialSecretRef}')
   kubectl --kubeconfig new.kubeconfig get secret "$secret" -n <namespace> -o jsonpath='{.data.kubeconfig}' | base64 -d > rehome-w1.conf
   ```

4. Run `rehome` on the host:

   ```shell
   sudo byohctl rehome --bootstrap-kubeconfig rehome-w1.conf
   ```

   `rehome` exits with an error if the agent and `byohctl` aren't the same version. An older agent
   would ignore the saved identity and register the host under a new name.

5. Before you delete the old management cluster, check that every Machine in the new one is
   `Running` and that every ByoHost attached to a Machine has `status.machineRef` set.

If `rehome` fails after it has removed the old config, start the agent with
`sudo systemctl start pf9-byohost-agent`. It will still register under its old name. Don't onboard
the host again, because that would give it a new one.

### If a host was moved without the annotations

The controller leaves `status.machineRef` empty for that host and adds a `MachineRefNotRestored`
event to its ByoMachine. The agent won't touch the node while `status.machineRef` is empty. Don't
delete, upgrade or scale down the Machine in this state, because the cleanup would skip
`kubeadm reset`.

To fix it, first make sure the node is running on the host and belongs to that Machine. Then set the
annotations and restart the controller. You need a `system:masters` kubeconfig for the new
management cluster here as well.

```shell
machine=$(kubectl get byohost <name> -n <namespace> -o jsonpath='{.metadata.labels.byoh\.infrastructure\.cluster\.x-k8s\.io/byomachine-name}')
kubectl annotate byohost <name> -n <namespace> \
  byoh.infrastructure.cluster.x-k8s.io/k8s-installed-for="$machine" \
  byoh.infrastructure.cluster.x-k8s.io/k8s-bootstrapped-for="$machine"
kubectl rollout restart deployment byoh-controller-manager -n byoh-system
```

If the agent runs with `--skip-installation`, don't set `k8s-installed-for`.
