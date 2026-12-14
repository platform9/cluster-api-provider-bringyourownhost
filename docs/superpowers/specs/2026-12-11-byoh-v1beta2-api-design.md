# BYOH `v1beta2` API and the CAPI v1beta2 provider contract (KAAP-2543)

## Intent

BYOH builds against CAPI v1.12.11 but still declares the **v1beta1** provider
contract. CAPI reads `ByoCluster`/`ByoMachine` through its v1beta1-compatibility
path, which is planned to be removed around April 2027 (CAPI v1.15.0 contract docs).
After that, CAPI stops seeing BYOH infrastructure as provisioned.

KAAP-2449 shipped only the additive step (`status.initialization.provisioned`).
The rest was deferred because it changes existing fields. There are now no BYOH
clusters in production, so breaking changes are allowed: no conversion webhook,
no storage-version migration.

## Goals

- Every BYOH kind is served and stored only as `infrastructure.cluster.x-k8s.io/v1beta2`.
  `v1beta1` is removed.
- BYOH declares the CAPI **v1beta2** contract: CRD label and `metadata.yaml`.
- Every BYOH kind uses `[]metav1.Condition` and CAPI's v1beta2 condition utilities
  (`sigs.k8s.io/cluster-api/util/conditions`). Nothing imports
  `util/conditions/deprecated/v1beta1` any more.
- `ByoCluster`/`ByoMachine` satisfy the v1beta2 InfraCluster/InfraMachine contract:
  `status.initialization.provisioned`, `status.conditions` with a `Ready`
  condition, and `ByoCluster.status.failureDomains` as a list.

## Non-goals

- CAPI bump to v1.15 or in-place updates (#366). Separate work.
- A conversion webhook, or serving `v1beta1` to clients. Existing objects are migrated
  once instead (see "Upgrading existing management clusters").
- Behaviour changes to host matching, bootstrap, installer or agent upgrade logic.
- kaapi changes. Those land in the kaapi repo after a BYOH release with this change
  (see "Follow-up in kaapi").

## Anti-goals

- A half-migrated tree: any BYOH kind left on legacy conditions, or any
  `infrastructure.cluster.x-k8s.io/v1beta1` reference left in code, templates, chart,
  samples or docs.

Scope note (my call): this covers **BYOH's own group only**. References to CAPI's
own `v1beta1` APIs (`cluster.x-k8s.io`, `controlplane`, `bootstrap`, `addons` in e2e
templates, samples and docs, and byohctl's `capiv1beta1` Machine/MachineDeployment
client in `cmd/byohctl/client/k8s.go`) stay as they are. CAPI v1.12 still serves them,
and moving them means rewriting ClusterClass/KCP templates for schema changes that
have nothing to do with this contract.
- Declaring the v1beta2 contract while CAPI still depends on `status.ready` or
  legacy conditions to make progress.

## Constraints

- **Existing dev/test management clusters must upgrade in place** (Mridul's decision).
  See "Upgrading existing management clusters".
- **Manager, agent and byohctl move together.** Old agents talk `v1beta1`, which is no
  longer served, so they stop working against the new manager. Agent self-upgrade
  (`ByoHostAgentUpgrade`) can't cross this boundary. Hosts on dev/test setups have to
  be re-onboarded with the new agent. This is acceptable because nothing runs in prod.
- Repo rules (CLAUDE.md): use `make` targets only; regenerate (`make generate manifests
  cluster-templates-* helm`) and run `make verify-generated` before push; keep
  VMware copyright headers and add the Platform9 line on edited files; new unit tests
  are vanilla `testing` + testify in `<file>_test.go`.
- Must keep building against CAPI v1.12.11 (current `go.mod`).

## Approaches considered

1. **Every kind to `v1beta2`, drop `v1beta1`** (chosen by Mridul). One served
   version, named like CAPI/CAPO. All kinds move to `metav1.Condition` together, which
   removes the deprecated-conditions dependency. It's the largest diff, and agent and
   manager have to upgrade together.
2. **Only the contract kinds** (`ByoCluster`, `ByoMachine` and their templates) to
   `v1beta2`. Smaller diff, agent API untouched. But the group would have mixed versions,
   and `ByoHost`/`ByoHostAgentUpgrade` would need a second breaking pass before the
   deprecated conditions package goes away.
3. **Change `v1beta1` in place**, with label `cluster.x-k8s.io/v1beta2: v1beta1`.
   Smallest diff, but an API named `v1beta1` speaking the v1beta2 contract would mislead
   readers.

Approach 1 was picked: one breaking change that leaves no legacy behind, affordable now
because nothing runs in prod.

## Design

### API package

- `git mv apis/infrastructure/v1beta1 apis/infrastructure/v1beta2` (keeps history and
  headers), then rename the package and `GroupVersion` to `v1beta2`. All nine kinds move:
  `ByoCluster`, `ByoClusterTemplate`, `ByoMachine`, `ByoMachineTemplate`, `ByoHost`,
  `ByoHostAgentUpgrade`, `K8sInstallerConfig`, `K8sInstallerConfigTemplate`,
  `BootstrapKubeconfig`.
- Mark `v1beta2` as `+kubebuilder:storageversion` on every kind. Update `PROJECT`.
- Every importer (about 67 Go files: controllers, agent, byohctl, main.go, test
  builders, e2e) switches to the new package path. Import alias conventions follow
  whatever each file uses today.

### Status shape: ByoCluster

```go
type ByoClusterStatus struct {
    // +optional
    Initialization *ByoClusterInitialization `json:"initialization,omitempty"`
    // +optional
    // +listType=map
    // +listMapKey=type
    // +kubebuilder:validation:MaxItems=32
    Conditions []metav1.Condition `json:"conditions,omitempty"`
    // +optional
    // +listType=map
    // +listMapKey=name
    // +kubebuilder:validation:MaxItems=100
    FailureDomains []clusterv1.FailureDomain `json:"failureDomains,omitempty"` // core/v1beta2
}
```

- `status.ready` is removed. No `status.deprecated.v1beta1` block: there's nothing to
  stay compatible with.
- `ByoClusterTemplate` resource metadata switches from core `v1beta1.ObjectMeta` to
  core `v1beta2.ObjectMeta`.

### Status shape: ByoMachine

- Same pattern: `status.ready` and the legacy conditions field are removed;
  `status.initialization.provisioned` stays; `status.conditions` becomes
  `[]metav1.Condition` with the same list markers. Other status fields are unchanged.

### Status shape: other kinds

- `ByoHost` and `ByoHostAgentUpgrade`: the `Conditions` field becomes
  `[]metav1.Condition` with the same list markers. No other field changes.
- Kinds without conditions only change version.

### Conditions

- Each kind with conditions implements `GetConditions() []metav1.Condition` and
  `SetConditions([]metav1.Condition)` (CAPI's v1beta2 `conditions.Getter`/`Setter`).
  The `Get/SetV1Beta1Conditions` methods are removed.
- `condition_consts.go`: condition types become plain `string` constants (they're no
  longer `clusterv1.ConditionType`). Reason constants are unchanged.
- Every condition write sets a non-empty `Reason`, which v1beta2 requires. Where code
  today calls `MarkTrue` with no reason, use a per-condition "…Succeeded"/"Ready"-style
  reason constant. Severity goes away; where code branches on severity, it branches on
  reason instead.
- **New `Ready` condition on `ByoCluster` and `ByoMachine`** (contract requirement:
  CAPI mirrors InfraMachine `Ready` into the Machine's `InfrastructureReady`). It's a
  summary of the kind's own conditions (`BYOHostReady` for `ByoMachine`), built with the
  v1beta2 `conditions.SetSummaryCondition`. `ByoCluster` has no component conditions
  today, so its `Ready` mirrors `initialization.provisioned`.
- **Paused:** use CAPI's `util/paused.EnsurePausedCondition` on `ByoCluster` and
  `ByoMachine` (v1beta2 contract recommendation). Pause is reported **only** through
  the `Paused` condition (my call, following the v1beta2 convention). Today the
  ByoMachine controller also marks `BYOHostReady=False/ClusterOrResourcePaused` when
  paused (`byomachine_controller.go:201`). That write is removed, because with the new
  `Ready` summary it would make the Machine's `InfrastructureReady` go False on healthy
  machines during every pause (for example `clusterctl move`). Setting the paused
  annotation on the attached `ByoHost` stays.
  `ClusterOrResourcePausedReason` is removed if nothing else uses it.
- `patch.WithOwnedV1Beta1Conditions` becomes `patch.WithOwnedConditions` with the same
  owned condition types plus `Ready` and `Paused`.
- **Paused tests:** the existing assertions that `BYOHostReady` is False with
  `ClusterOrResourcePaused` become assertions on the `Paused` condition, and that
  `BYOHostReady` is left alone.

### Contract declaration

- `config/crd/kustomization.yaml`: `commonLabels` becomes
  `cluster.x-k8s.io/v1beta2: v1beta2`. The `v1beta1` label is removed.
- `metadata.yaml` and `test/e2e/data/shared/metadata.yaml`: add a `major: 2027, minor: 4,
  contract: v1beta2` release series (my call: releases are dated and roughly every four
  months, `v2026.8` then `v2026.12`, and KAAP-2543's fix version is PCD-KAAPI-2027-APR).
  Existing series stay as history. `test/e2e/config/provider.yaml` moves the BYOH
  provider version from `v0.5.0` to `v2027.4.99` (a dev version inside the new series),
  so clusterctl reads the new contract in e2e.

### Upgrading existing management clusters

**Problem.** Any cluster that has stored a BYOH object lists `v1beta1` in each CRD's
`status.storedVersions`. The API server rejects a CRD update that drops a version still
listed there, so a plain `helm upgrade` (or `kubectl apply`) of the new CRDs fails.
Objects in etcd also still carry the old shapes: legacy conditions (empty `reason`, no
`message`, a `severity` field), `status.ready`, and the map form of `failureDomains`.

**Approach (my call): a migration step in the manager, plus one release that keeps an
unserved `v1beta1` entry.**

1. **CRDs in this release** list two versions: `v1beta2` (served, storage, full schema)
   and `v1beta1` with `served: false`, `storage: false` and an open schema
   (`type: object`, `x-kubernetes-preserve-unknown-fields: true`). It's added by a
   kustomize patch per CRD under `config/crd/patches/`, not by a Go package, so no
   `v1beta1` types come back. The API server accepts this update because every entry in
   `storedVersions` is still in `spec.versions`. Nothing can read or write `v1beta1`.
2. **Conversion strategy `None` on every CRD.** The existing `webhook_in_byoclusters`,
   `webhook_in_byohosts` and `webhook_in_byoclustertemplates` patches set
   `strategy: Webhook`. With two versions the API server would start calling
   `/convert`, which the manager doesn't implement. Those patches (and their
   `cainjection_in_*` partners, if they only exist for conversion) are removed. With
   `None`, objects stored as `v1beta1` are served as `v1beta2` with the apiVersion
   rewritten, and unknown fields are pruned on read (`status.ready`,
   `conditions[].severity`).
3. **A migrator runs inside the manager as a leader-elected `Runnable`.** A new
   package, `controllers/migration`, reads through the manager's uncached API reader
   and writes through its client. It can't run before `mgr.Start`: writes to `ByoHost`
   (and `BootstrapKubeconfig`) go through BYOH's own validating webhook, which this
   same manager serves (`failurePolicy: Fail`). Started as a runnable, it runs after the
   webhook server is up. For each BYOH CRD whose `status.storedVersions` is not exactly
   `[v1beta2]` (a CRD that isn't installed is skipped):
   - For every object of that kind, in every namespace, it sends one status write (or
     a plain `Update` for kinds without a status subresource). The write drops
     conditions with an empty `reason` (only legacy conditions lack one; new-format
     conditions written meanwhile by a controller are kept), drops `/status/ready`,
     and drops `/status/failureDomains` when it's a map. Even an otherwise unchanged
     write re-encodes the object to etcd as `v1beta2`. Objects that disappear between
     list and write are skipped. (`ByoCluster.status.failureDomains` is never written
     today, so nothing of value is lost.)
   - **Changed after review:** conditions with an empty `reason` are kept, not dropped.
     They get `reason: MigratedFromV1beta1`, plus `message: ""` and, if missing, a
     `lastTransitionTime` of the epoch. Live ByoHosts can lack the
     `k8s-installed-for`/`k8s-bootstrapped-for` annotations, so dropping
     `K8sComponentsInstallationSucceeded`/`K8sNodeBootstrapSucceeded` could make a
     re-onboarded agent re-run install or bootstrap on a live node.
   - **Added after review:** owner references to BYOH kinds at `v1beta1` are moved to
     `v1beta2`, on BYOH objects in the same write (a separate metadata `Update` for kinds
     with a status subresource) and on Secrets in a pass after the CRD loop. The garbage
     collector can't resolve an owner at an unserved version.
   - Once every object of the kind has been written, it patches the CRD's
     `status.storedVersions` to `["v1beta2"]`.
   - It's idempotent, so a restart halfway through just finishes the job. An error
     returned from the runnable stops the manager, so the pod restarts and retries.
   - **Accepted transient:** controllers start alongside it. Until an object is migrated,
     a controller's status write to it can be rejected (legacy conditions with no
     `reason` fail v1beta2 validation). The controller retries with backoff. The
     migrator's own write triggers a reconcile, which repopulates conditions in the new
     format.
   - It runs for every install method (helm in kaapi, kustomize and clusterctl in e2e),
     which a helm hook wouldn't.
4. **RBAC:** the manager gets `get` on `customresourcedefinitions` and `patch` on
   `customresourcedefinitions/status`, limited by `resourceNames` to the nine BYOH CRDs
   (kubebuilder RBAC markers on the migrator). It also gets `list` and `update` on
   all nine BYOH kinds, plus `update` on `/status` where the kind has one; the builder
   adds only what `config/rbac/role.yaml` doesn't already grant. The `ByoHost`
   validating webhook already allows the manager's service account.
5. **A later release** removes the unserved `v1beta1` entry from the CRDs (a follow-up
   ticket, after every dev/test cluster has run this release once). That removal
   isn't part of this work.

**Not covered:** old host agents keep talking `v1beta1`, which is no longer served, so
hosts still have to be re-onboarded with the new agent (see Constraints). Workload
clusters keep running throughout, because nothing on the hosts is touched.

### Webhooks, CRD config, chart

- Webhook markers and paths regenerate with `v1beta2`. CRD conversion patches: see
  "Upgrading existing management clusters", step 2.
- Regenerate CRDs, RBAC, webhook manifests and the helm chart (`make manifests helm`).

### Templates, samples, e2e

- Rename `test/e2e/data/infrastructure-provider-byoh/v1beta1` to `.../v1beta2`, update
  apiVersions in it, and rename the Makefile target `cluster-templates-v1beta1` to
  `cluster-templates-v1beta2`, including its callers (`generate-all`/`verify-generated`,
  release artifacts).
- `test/e2e/config/provider.yaml`: template paths point at `v1beta2`.
- Rename `config/samples/infrastructure_v1beta1_*.yaml` to `..._v1beta2_*` and update
  apiVersions.
- Docs (`docs/*.md`, README): update apiVersions and the contract statement.

### Agent and byohctl

- Agent (`agent/registration`, `agent/reconciler`) switches to the new types and the
  v1beta2 condition utilities. Behaviour is unchanged.
- byohctl switches to the new `BootstrapKubeconfig` type and apiVersion.

### Tests

- Existing Ginkgo/envtest tests are updated mechanically: package path, condition
  helpers, removed `status.ready` assertions become `initialization.provisioned` and
  `Ready` assertions.
- New logic (the `Ready` summary and `Paused` conditions) gets vanilla testify unit
  tests in `<file>_test.go`.
- **Migrator test (envtest):** install a fixture of the previous release's
  `v1beta1`-only CRDs, create objects with legacy status (empty-reason conditions,
  `status.ready`, map `failureDomains`), apply the new CRDs, run the migrator, then assert:
  objects read and update cleanly as `v1beta2`, legacy fields are gone, and
  `storedVersions == [v1beta2]`. A second run is a no-op.
- **Manual upgrade check on the mg-ce test DU** (`KUBECONFIG=~/.kube/ce/mg-ce.yaml`). It
  runs kaapi with BYOH `v2026.12.0` and a live BYOH workload cluster
  (`pcd-default-service/test-byoh` on ByoHost `mg-byoh-1`). On 2026-12-14 it had exactly
  the legacy data the migrator has to handle: `status.ready: true`, and `True`
  conditions with no `reason` on the ByoMachine (`BYOHostReady`) and the ByoHost
  (`AgentConnected`, `K8sComponentsInstallationSucceeded`, `K8sNodeBootstrapSucceeded`).
  The three CRDs with the conversion patch (`byoclusters`, `byohosts`,
  `byoclustertemplates`) show `strategy: Webhook` there. Procedure:
  1. Back up the BYOH objects (`kubectl get … -o yaml`).
  2. Upgrade BYOH to a branch build. BYOH is installed through kaapi's
     `kaapi-management-plane` release, so either upgrade that release with its
     `byoh-chart` dependency pointed at the branch chart, or apply the branch's CRDs and
     set the `byoh-controller-manager` image directly. The second needs no kaapi change.
  3. Check that the manager migrates (`storedVersions == [v1beta2]` on all nine CRDs,
     legacy fields gone), that the Cluster and Machine stay healthy, and that
     `ByoMachine`/`ByoCluster` report `Ready` in the new format.
  4. Re-onboard `mg-byoh-1` with the new agent. Check it reconnects (`AgentConnected`)
     and that a scale-up or new cluster works end to end.
- Full `make test`, `make lint`, `make verify-generated`, and an e2e run (`yes | make
  test-e2e`) on the Linux e2e host.

## Follow-up in kaapi (not this PR)

After the BYOH release: bump `byoh-chart`, change `infrastructure.cluster.x-k8s.io/v1beta1`
to `v1beta2` for BYOH kinds in `barista/pkg/utils/byoh/byoh.go`,
`barista/internal/controller/upgrade_*.go`, `clusteraddon_metallb.go`, and the
`charts/templates/capi-*` ClusterClass and template configmaps, plus their tests.
kaapi doesn't read `ByoMachine.status.ready`, so only apiVersions change.

## Left to the builder

- Commit breakdown, which should follow the sections above so each one is reviewable on
  its own. Generated files go in the same commit as the change that produces them.
- Exact reason constant names for conditions that today get marked true without one.
- Whether to use `SetSummaryCondition` or a hand-written `Ready` for `ByoMachine`, as
  long as it mirrors `BYOHostReady`.
