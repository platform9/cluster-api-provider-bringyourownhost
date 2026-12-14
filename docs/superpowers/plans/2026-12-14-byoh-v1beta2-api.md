# BYOH v1beta2 API and CAPI v1beta2 Contract Implementation Plan

> **For agentic workers:** REQUIRED SUB-SKILL: Use superpowers:subagent-driven-development (recommended) or superpowers:executing-plans to implement this plan task-by-task. Steps use checkbox (`- [ ]`) syntax for tracking.

**Goal:** Serve and store every BYOH kind only as `infrastructure.cluster.x-k8s.io/v1beta2`, using `[]metav1.Condition`, and declare the CAPI v1beta2 provider contract. Existing dev/test management clusters upgrade in place through a migrator that runs in the manager.

**Architecture:** First a mechanical package rename from `v1beta1` to `v1beta2` that changes no behaviour. Then condition and status reshaping, kind by kind. Each commit compiles and passes tests: during the transition a file may import both condition packages under different aliases. The contract label flips only once `ByoCluster`/`ByoMachine` meet the contract. Upgrading existing clusters uses an unserved `v1beta1` stub in each CRD (kustomize patch) and a leader-elected migrator `Runnable` in `controllers/migration`.

**Tech Stack:** Go, controller-runtime v0.22.5, CAPI v1.12.11 (`util/conditions`, `util/paused`, `util/patch`), controller-gen, kustomize, Ginkgo (existing tests), testify (new tests), envtest.

**Spec:** `docs/superpowers/specs/2026-12-11-byoh-v1beta2-api-design.md`

## Global Constraints

- Before editing Go, invoke the `go-programmer` skill. Before editing tests, also invoke `go-unittest-writer`. Each task report names the skills invoked (CLAUDE.md).
- Use `make` targets only for builds and tests. A raw `go test -run` / `ginkgo -focus` is allowed while iterating, but every task ends on the full `make` target (CLAUDE.md).
- Keep VMware copyright headers. Every edited file gets `// Copyright 2026 Platform9, Inc. All Rights Reserved.` above `SPDX-License-Identifier`, unless it already has it. New files get a Platform9-only header.
- New unit tests are vanilla `testing` + testify in `<file>_test.go`. No new `_internal_test.go`.
- Regenerate in the same commit as the change that causes it: `make generate manifests cluster-templates-v1beta2 cluster-templates-e2e helm`.
- Branch is `mg/kaap-2543-v1beta2-api`. Once a task is committed, later corrections to it use `git commit --fixup=<that task's commit>` (user autosquashes).
- Scope is BYOH's group only. CAPI's own `v1beta1` refs (`cluster.x-k8s.io`, `controlplane`, `bootstrap`, `addons`, byohctl's `capiv1beta1` client) stay.
- Contract release series: `major: 2027, minor: 4, contract: v1beta2`. e2e BYOH provider version is `v2027.4.99`.
- Must still build against CAPI v1.12.11.

## Review Focus

1. **Manager restarted halfway through migration**: some objects rewritten, `storedVersions` not yet patched. The next run must finish and patch. Test: `TestRun_ResumesAfterPartialMigration` (Task 5).
2. **A BYOH CRD isn't installed** (for example an older chart without `byohostagentupgrades`). The migrator skips it and doesn't fail startup. Test: `TestRun_SkipsMissingCRD` (Task 5).
3. **An object is deleted between list and write.** It's skipped, not treated as an error. Test: `TestMigrateObject_NotFoundIsSkipped` (Task 5).
4. **A controller wrote a new-format condition before the migrator reached the object.** That condition survives; only empty-reason conditions are dropped. Test: `TestCleanStatus_KeepsConditionsWithReason` (Task 5).
5. **A paused cluster during `clusterctl move`.** `BYOHostReady` and `Ready` are untouched, and only `Paused` goes True. Test: the paused spec in Task 4.

---

### Task 1: Rename the API package to `v1beta2` (no behaviour change)

**Files:**
- Move: `apis/infrastructure/v1beta1/` → `apis/infrastructure/v1beta2/` (`git mv`), `package v1beta2`; `groupversion_info.go` `Version: "v1beta2"`; add `// +kubebuilder:storageversion` to every root type.
- Modify: every Go importer of `.../apis/infrastructure/v1beta1` (about 67 files: `main.go`, `controllers/`, `agent/`, `cmd/byohctl/`, `test/`). Keep each file's import alias.
- Modify: `PROJECT` (all `version: v1beta1` and `path` entries for BYOH kinds).
- Modify: `config/crd/kustomization.yaml` `commonLabels` → `cluster.x-k8s.io/v1beta1: v1beta2`. The contract stays v1beta1 for now; only the served version changes.
- Move: `test/e2e/data/infrastructure-provider-byoh/v1beta1` → `.../v1beta2`; `config/samples/infrastructure_v1beta1_*.yaml` → `infrastructure_v1beta2_*.yaml`. Change `infrastructure.cluster.x-k8s.io/v1beta1` → `/v1beta2` inside them, and in `docs/*.md`, `README.md`, `agent/registration/host_registrar.go`, `cmd/byohctl/client/bootstrapkubeconfig.go`.
- Modify: `Makefile` target `cluster-templates-v1beta1` → `cluster-templates-v1beta2`, plus every path and caller (lines ~133, 277-279, 300, 316-319, 449-454); `webhook-test` path → `apis/infrastructure/v1beta2`.
- Modify: `test/e2e/config/provider.yaml` template `sourcePath`s → `v1beta2`.
- Regenerated: `zz_generated.deepcopy.go`, `config/crd/bases/*`, `config/webhook/manifests.yaml` (paths `...-v1beta2-...`), `config/rbac/*`, `charts/`, cluster templates.

**Interfaces:**
- Produces: Go package `github.com/platform9/cluster-api-provider-bringyourownhost/apis/infrastructure/v1beta2` with all nine kinds, identical in shape to today's `v1beta1`.

- [ ] **Step 1:** `git mv` the package, samples and e2e data dir. Rewrite imports and apiVersion strings with a scripted replace that matches the full strings `apis/infrastructure/v1beta1` and `infrastructure.cluster.x-k8s.io/v1beta1` only. Never touch copyright text or CAPI's own groups.
- [ ] **Step 2:** Check nothing is left: `grep -rn 'infrastructure.cluster.x-k8s.io/v1beta1\|apis/infrastructure/v1beta1' --exclude-dir=.git --exclude-dir=docs/superpowers .`. Expected: no output.
- [ ] **Step 3:** Regenerate: `make generate manifests cluster-templates-v1beta2 cluster-templates-e2e helm`.
- [ ] **Step 4:** Verify: `make build && make vet && make test && make lint`. Expected: all pass, with the same test counts as `main`.
- [ ] **Step 5:** Commit `refactor(api): serve BYOH kinds as infrastructure.cluster.x-k8s.io/v1beta2`.

### Task 2: `ByoHost` and `ByoHostAgentUpgrade` conditions to `[]metav1.Condition`

**Files:**
- Modify: `apis/infrastructure/v1beta2/byohost_types.go`, `byohostagentupgrade_types.go`, `condition_consts.go`
- Modify: `agent/reconciler/host_reconciler.go`, `agent/registration/csr.go`, `controllers/infrastructure/byohost_controller.go`, `controllers/infrastructure/byohostagentupgrade_controller.go`, plus any other file that reads or writes these two kinds' conditions (find with `grep -rn 'ByoHost\b.*conditions\|conditions\.[A-Za-z]*(.*[Hh]ost'`, then check by compiling).
- Test: the existing tests in `agent/`, `controllers/infrastructure/byohost_controller_test.go`, `byohostagentupgrade_controller_test.go`, `test/e2e/agent_upgrade_test.go`, `test/e2e/e2e_conditions_helper_test.go`. New: `apis/infrastructure/v1beta2/byohost_types_test.go` (exists, add to it).

**Interfaces:**
- Produces:
  - `func (h *ByoHost) GetConditions() []metav1.Condition` / `SetConditions([]metav1.Condition)`
  - the same pair on `*ByoHostAgentUpgrade`
  - removes `Get/SetV1Beta1Conditions` from both
  - condition-type constants become untyped `string`
  - new reason constants: `K8sNodeBootstrapSucceededReason = "K8sNodeBootstrapSucceeded"`, `K8sComponentsInstallationSucceededReason = "K8sComponentsInstallationSucceeded"`, `AgentUpgradeSucceededReason = "AgentUpgradeSucceeded"`, `AgentConnectedReason = "AgentConnected"`
- Field: `Conditions []metav1.Condition` with markers `+optional +listType=map +listMapKey=type +kubebuilder:validation:MaxItems=32`.
- Transition rule: files that still touch `ByoMachine`/`ByoCluster` conditions keep the legacy package as `v1beta1conditions "sigs.k8s.io/cluster-api/util/conditions/deprecated/v1beta1"` and use `conditions "sigs.k8s.io/cluster-api/util/conditions"` for the host kinds.

- [ ] **Step 1: Write a failing test** in `byohost_types_test.go`:

```go
func TestByoHost_ConditionsRoundTrip(t *testing.T) {
	h := &ByoHost{}
	conditions.Set(h, metav1.Condition{Type: AgentConnected, Status: metav1.ConditionTrue, Reason: AgentConnectedReason})
	require.Len(t, h.GetConditions(), 1)
	assert.Equal(t, AgentConnectedReason, conditions.GetReason(h, AgentConnected))
}
```

- [ ] **Step 2:** Run `go test ./apis/infrastructure/v1beta2/ -run TestByoHost_ConditionsRoundTrip`. Expected: compile FAIL (`*ByoHost` doesn't implement `conditions.Setter`).
- [ ] **Step 3:** Change the types and constants, then port every call site. Mapping:
  - `MarkTrue(obj, T)` → `conditions.Set(obj, metav1.Condition{Type: T, Status: True, Reason: <T>Reason})`.
  - `MarkFalse(obj, T, reason, severity, msg, args...)` → `conditions.Set(obj, metav1.Condition{Type: T, Status: False, Reason: reason, Message: fmt.Sprintf(msg, args...)})`. Drop severity. Where code branched on severity, branch on reason.
  - `Get/IsTrue/IsFalse/Has/GetReason` keep the same names in the new package.
  - The heartbeat static-message rule on `HeartbeatTimeoutReason` (`condition_consts.go`) still holds.
- [ ] **Step 4:** Update existing test assertions: legacy `conditions.Get` + `MatchCondition` becomes the new-package `conditions.Get` with matches on `Type`/`Status`/`Reason`. Remove severity expectations.
- [ ] **Step 5:** Regenerate (`make generate manifests helm`). Verify: `make test && make lint`. Expected: pass. Run the agent suites on `ssh mgain-hyp-2` with `make agent-test` (the Mac can't run them).
- [ ] **Step 6:** Commit `feat(api): use metav1 conditions on ByoHost and ByoHostAgentUpgrade`.

### Task 3: `ByoCluster`/`ByoMachine` status to the v1beta2 shape

**Files:**
- Modify: `apis/infrastructure/v1beta2/byocluster_types.go`, `byomachine_types.go`, `byoclustertemplate.go`, `condition_consts.go`
- Modify: `controllers/infrastructure/byocluster_controller.go`, `byomachine_controller.go`, `k8sinstallerconfig_controller.go`, and anything else that still imports `v1beta1conditions`.
- Test: `controllers/infrastructure/byocluster_controller_test.go`, `byomachine_controller_test.go`, `byomachine_controller_external_test.go`, `k8sinstallerconfig_controller_test.go`, `test/builder/builders.go`.

**Interfaces:**
- Produces:
  - `ByoClusterStatus{Initialization *ByoClusterInitialization; Conditions []metav1.Condition; FailureDomains []clusterv1.FailureDomain}`. `clusterv1` = `sigs.k8s.io/cluster-api/api/core/v1beta2`; `failureDomains` markers `+listType=map +listMapKey=name +kubebuilder:validation:MaxItems=100`.
  - `ByoMachineStatus` loses `Ready` and the legacy `Conditions`, and gains `Conditions []metav1.Condition`.
  - `ByoClusterTemplateResource.ObjectMeta` becomes core `v1beta2.ObjectMeta`.
  - `Get/SetConditions` on `*ByoCluster` and `*ByoMachine`.
  - New reason `BYOHostReadyReason = "BYOHostReady"`.
- After this task no file imports `util/conditions/deprecated/v1beta1`.

- [ ] **Step 1: Write a failing test** `TestByoMachine_StatusHasNoReadyField` in `apis/infrastructure/v1beta2/byomachine_types_test.go`. It marshals a `ByoMachine` with `Initialization.Provisioned=true` and asserts the JSON has `status.initialization.provisioned` and no `status.ready` key.
- [ ] **Step 2:** Run it. Expected: FAIL (`ready` is present).
- [ ] **Step 3:** Reshape the types. Remove every write of `Status.Ready`; `Initialization.Provisioned` stays the readiness signal. Port the remaining condition call sites with the Task 2 mapping. `patch.WithOwnedV1Beta1Conditions` → `patch.WithOwnedConditions{Conditions: []string{...same types...}}`. Remove the dual-import aliases.
- [ ] **Step 4:** Update tests: `Status.Ready` assertions become `Status.Initialization.Provisioned`. Builders set no `Ready`.
- [ ] **Step 5:** Check `grep -rn 'conditions/deprecated/v1beta1' --include=*.go .`. Expected: no output.
- [ ] **Step 6:** Regenerate, then `make test && make lint`. Expected: pass.
- [ ] **Step 7:** Commit `feat(api)!: v1beta2 status shape for ByoCluster and ByoMachine`.

### Task 4: `Ready` and `Paused` conditions, then declare the v1beta2 contract

**Files:**
- Create: `controllers/infrastructure/conditions.go`
- Test: `controllers/infrastructure/conditions_test.go`
- Modify: `byomachine_controller.go` (the pause branch at ~L194-202; set `Ready` before every patch), `byocluster_controller.go`, `condition_consts.go` (remove `ClusterOrResourcePausedReason` if unused)
- Modify: `config/crd/kustomization.yaml` `commonLabels` → `cluster.x-k8s.io/v1beta2: v1beta2`; `metadata.yaml` and `test/e2e/data/shared/metadata.yaml` get a new series `{major: 2027, minor: 4, contract: v1beta2}`; `test/e2e/config/provider.yaml` BYOH version `v0.5.0` → `v2027.4.99`.

**Interfaces:**
- Consumes: `Get/SetConditions` from Task 3.
- Produces:
  - `func setByoMachineReady(m *infrav1.ByoMachine) error`: a `conditions.SetSummaryCondition(m, m, clusterv1.ReadyCondition, conditions.ForConditionTypes{infrav1.BYOHostReady})`.
  - `func setByoClusterReady(c *infrav1.ByoCluster)`: `Ready` True with reason `"Provisioned"` when `Initialization != nil && Provisioned`, else False with reason `"NotProvisioned"`.
  - Constants `ByoClusterProvisionedReason = "Provisioned"` and `ByoClusterNotProvisionedReason = "NotProvisioned"` in `condition_consts.go`.

- [ ] **Step 1: Write failing tests** in `conditions_test.go` (table-driven):
  - `TestSetByoMachineReady`: `BYOHostReady` True → `Ready` True; `BYOHostReady` False with reason `BYOHostsUnavailable` → `Ready` False; `BYOHostReady` missing → `Ready` Unknown.
  - `TestSetByoClusterReady`: provisioned → True/`Provisioned`; nil or false → False/`NotProvisioned`.
- [ ] **Step 2:** Run them. Expected: compile FAIL (undefined).
- [ ] **Step 3:** Implement both helpers. Call them before each status patch in the two controllers. Add `clusterv1.ReadyCondition` and `clusterv1.PausedCondition` to each controller's `WithOwnedConditions`.
- [ ] **Step 4: Pause.** In both controllers, replace the `annotations.IsPaused` early return with `isPaused, requeue, err := paused.EnsurePausedCondition(ctx, r.Client, cluster, obj)`; return when `isPaused || requeue`. In `ByoMachine`, keep `setPausedConditionForByoHost` and delete the `BYOHostReady=False/ClusterOrResourcePaused` write.
- [ ] **Step 5:** Update the existing paused specs in `byomachine_controller_test.go`/`_external_test.go`:
  - assert `Paused` True;
  - assert `BYOHostReady` and `Ready` are unchanged from their pre-pause values;
  - assert the attached ByoHost carries `clusterv1.PausedAnnotation`;
  - add a matching unpause assertion (`Paused` False).
- [ ] **Step 6:** Flip the contract label and add the metadata series and the e2e provider version. Regenerate. Verify that `kubectl kustomize config/crd | grep 'cluster.x-k8s.io/v1beta2: v1beta2' | wc -l` prints `9`.
- [ ] **Step 7:** Run `make test && make lint`. Expected: pass.
- [ ] **Step 8:** Commit `feat!: declare the CAPI v1beta2 provider contract`.

### Task 5: Upgrade path (CRD stub, conversion `None`, migrator)

**Files:**
- Create: `config/crd/patches/unserved_v1beta1.yaml` (a JSON6902 patch that appends `{name: v1beta1, served: false, storage: false, schema: {openAPIV3Schema: {type: object, x-kubernetes-preserve-unknown-fields: true}}}` to `/spec/versions`). Wire it to all nine CRDs in `config/crd/kustomization.yaml` (`patches:` with a target per CRD), and add a header comment pointing at the follow-up removal.
- Modify: `config/crd/kustomization.yaml`: remove `patches/webhook_in_byohosts.yaml`, `webhook_in_byoclusters.yaml`, `webhook_in_byoclustertemplates.yaml` and their three `cainjection_in_*` entries. Delete those six files if nothing else references them.
- Create: `controllers/migration/migration.go`, `controllers/migration/migration_test.go`, `controllers/migration/testdata/v1beta1/*.yaml`
- Modify: `main.go` (register the runnable; add `apiextensionsv1` to the scheme)

**Interfaces:**
- Produces, in package `migration`:
  - `type CRD struct { Name, Kind string; HasStatus bool }` and `var BYOHCRDs = []CRD{...}` (all nine; `HasStatus` false only for `ByoClusterTemplate`).
  - `type Migrator struct { Reader client.Reader; Client client.Client; CRDs []CRD }`
  - `func (m *Migrator) Start(ctx context.Context) error`, so it's a `manager.Runnable`; it needs leader election by default.
  - `func cleanStatus(obj *unstructured.Unstructured) (changed bool)`: drops conditions with empty `reason`, `status.ready`, and `status.failureDomains` when it's a map.
  - `func (m *Migrator) migrateObject(ctx context.Context, crd CRD, obj *unstructured.Unstructured) error`: `cleanStatus`, then `Client.Status().Update` (or `Client.Update` when `!HasStatus`); NotFound → nil.
- RBAC markers on `migration.go`:
  - `+kubebuilder:rbac:groups=apiextensions.k8s.io,resources=customresourcedefinitions,verbs=get,resourceNames=<nine names>`
  - `+kubebuilder:rbac:groups=apiextensions.k8s.io,resources=customresourcedefinitions/status,verbs=patch,resourceNames=<nine names>`
  - `list;update` on the nine BYOH resources, and `update` on their `/status`, where `config/rbac/role.yaml` doesn't grant it already.

- [ ] **Step 1: Fixtures.** For each of the nine CRDs: `git show main:config/crd/bases/<file> > controllers/migration/testdata/v1beta1/<file>`.
- [ ] **Step 2: Write failing tests** in `migration_test.go`.

  Unit tests (fake client):
  - `TestCleanStatus_DropsLegacyFields`: conditions `[{type:A,status:True}]` plus `ready: true` plus `failureDomains: {az1: {controlPlane: true}}` → all removed, `changed == true`.
  - `TestCleanStatus_KeepsConditionsWithReason`: `[{type:A,reason:""},{type:B,reason:"R"}]` → only B is left.
  - `TestCleanStatus_NoopOnCleanObject` → `changed == false`.
  - `TestMigrateObject_NotFoundIsSkipped`: fake client whose interceptor returns NotFound on Update → nil.

  envtest tests (`envtest.Environment{CRDDirectoryPaths: testdata/v1beta1}`). Each one creates legacy objects through `v1beta1` unstructured, then replaces the CRDs with `../../config/crd/bases` plus the stub version (helper `withUnservedV1beta1(*apiextensionsv1.CustomResourceDefinition)`, which mirrors the kustomize patch), then runs `Start`:
  - `TestRun_MigratesLegacyObjects`: ByoHost and ByoMachine in two namespaces with empty-reason conditions and `ready: true`, plus a ByoCluster with map `failureDomains`. After the run: all nine CRDs have `storedVersions == ["v1beta2"]`, objects read through the typed `v1beta2` client, legacy fields are gone, and a typed status update succeeds.
  - `TestRun_IsIdempotent`: a second `Start` makes no writes (count them with an interceptor) and returns nil.
  - `TestRun_ResumesAfterPartialMigration`: migrate one ByoHost by hand first, then `Start`. The end state is the same as in `TestRun_MigratesLegacyObjects`.
  - `TestRun_SkipsMissingCRD`: drop `byohostagentupgrades` from the env → `Start` returns nil and the other CRDs are migrated.
  - `TestRun_MigratesTerminatingObject`: a ByoMachine with a finalizer and a deletionTimestamp is migrated and still terminating.
- [ ] **Step 3:** Run `go test ./controllers/migration/` (with `setup_envs` from `scripts/fetch_ext_bins.sh` sourced). Expected: compile FAIL.
- [ ] **Step 4:** Implement `migration.go`. `Start` loops over `CRDs`:
  - get the CRD (NotFound → skip);
  - if `storedVersions` is exactly `[v1beta2]`, skip;
  - otherwise list objects through `Reader` as `UnstructuredList` at `infrastructure.cluster.x-k8s.io/v1beta2` (paged with `Limit: 100`/`Continue`), call `migrateObject` for each, then `Status().Patch` the CRD with `storedVersions: ["v1beta2"]`.
  - Errors are wrapped with the CRD name and returned.
- [ ] **Step 5:** Wire it in `main.go`: `mgr.Add(&migration.Migrator{Reader: mgr.GetAPIReader(), Client: mgr.GetClient(), CRDs: migration.BYOHCRDs})` before `mgr.Start`, and `utilruntime.Must(apiextensionsv1.AddToScheme(scheme))`.
- [ ] **Step 6:** Add the CRD stub patch and remove the conversion patches. Verify with `kubectl kustomize config/default`: for all nine BYOH CRDs, `spec.versions[*].name` is `v1beta2 v1beta1` with v1beta1 `served: false`, and `spec.conversion` is absent or `None`. Regenerate `helm` and check the same in `charts/`.
- [ ] **Step 7:** Run `make manifests helm && make test && make lint`. Expected: pass, with the migration tests run through `make test`'s `ginkgo -r` sweep.
- [ ] **Step 8:** Commit `feat(migration): move existing v1beta1 BYOH objects to v1beta2 storage`.

### Task 6: Docs, full verification, e2e

**Files:**
- Modify: `README.md` (contract statement → v1beta2; upgrade note: existing management clusters are migrated by the manager, and hosts must be re-onboarded with the new agent), `CLAUDE.md` (the `apis/infrastructure/v1beta1/` path in the CRD table), `docs/*.md` if Task 1 missed any.

- [ ] **Step 1:** Update the docs.
- [ ] **Step 2:** Commit, then run `make verify-generated` on the clean tree. Expected: exit 0.
- [ ] **Step 3:** On `ssh mgain-hyp-2` (checkout of this branch; check `pgrep -af "make test-e2e|ginkgo"` first), run `make agent-test`, then `yes | make test-e2e` detached as in memory. Expected: all specs pass, or skip only for the existing reasons.
- [ ] **Step 4:** Commit `docs: BYOH v1beta2 API and upgrade notes`.

### Task 7: Manual upgrade on the mg-ce test DU (ask Mridul before Step 2)

Uses `KUBECONFIG=~/.kube/ce/mg-ce.yaml`, `ssh mgain-hyp-1` (DU) and `ssh mg-byoh-1` (BYO host). These are live objects, so get an explicit go-ahead first.

- [ ] **Step 1:** Back up: `kubectl get <each of the 9 kinds> -A -o yaml > <scratchpad>/mg-ce-byoh-backup.yaml`, plus the nine CRDs.
- [ ] **Step 2:** Build and push the branch image (`retag-platform9-image` skill or `make docker-build docker-push` with a dev tag). Apply the CRDs from `kubectl kustomize config/crd`. Set the `kaapi/byoh-controller-manager` image to the dev tag, and apply the role from Task 5 (`config/rbac`) to the manager's ClusterRole.
- [ ] **Step 3:** Verify:
  - manager logs show the migration finished;
  - all nine CRDs have `storedVersions == [v1beta2]`;
  - `test-byoh` Cluster and Machine stay `Available`;
  - `ByoMachine`/`ByoCluster` have `Ready` True with a reason;
  - no `status.ready` is left.
- [ ] **Step 4:** On `mg-byoh-1`, install the branch agent `.deb` (`make build-host-agent-deb`) and restart `pf9-byohost-agent`. Expect `AgentConnected` True with a reason. Then scale `test-byoh` workers 1→0→1 (or create a fresh cluster) and expect the Node to join.
- [ ] **Step 5:** Record the results as a comment on KAAP-2543.
