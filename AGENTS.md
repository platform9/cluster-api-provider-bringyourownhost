# CLAUDE.md

This file provides guidance to Claude Code (claude.ai/code) when working with code in this repository.

## Skill Routing

These skills live in `.claude/skills/` and are mandatory. Invoke the matching skill with the `Skill` tool
before you write, edit or review code of that kind. This applies to every change, however small, and to
subagents you dispatch.

| When you touch | Invoke first |
|---|---|
| Go source (`*.go`), including generated-code markers and Go reviews | `go-programmer` |
| Go tests (`*_test.go`), test fixtures, envtest, fake clients, mocks | `go-programmer`, then `go-unittest-writer` |
| Bash scripts (`*.sh`, `*.bash`), including those under `hack/` and `scripts/` | `bash-programmer` |

- A task that matches more than one row invokes every matching skill.
- If you dispatch a subagent for code work, tell it which skill to invoke and require its report to state that it did.
- State the skill you invoked and the conventions you applied in your report. A report without that is incomplete.
- Skip a skill only if its guidance conflicts with the surrounding file's established convention. Name the conflict in your report.

## What This Project Does

Cluster API Provider BYOH (BringYourOwnHost) is a Kubernetes infrastructure provider that lets operators declare, provision, and manage Kubernetes clusters on already-provisioned Linux hosts. It decouples node provisioning from host provisioning by running an agent daemon on each BYO host that registers with a management cluster.

This repo (`platform9/cluster-api-provider-bringyourownhost`) is Platform9's fork of the upstream `vmware-tanzu/cluster-api-provider-bringyourownhost`. This is a hard fork: we do not track upstream. The root Go module path is `github.com/platform9/cluster-api-provider-bringyourownhost`. There is one Go module for the whole repo, including `cmd/byohctl`.

## Build & Development Commands

```bash
# Build
make build                    # Build manager binary to bin/manager
make host-agent-binaries      # Build host agent binaries
cd cmd/byohctl && make build  # Build byohctl CLI (built from the root Go module)

# Run tests
make test                     # All unit tests with coverage (includes cmd-test)
make controller-test          # Controller tests only
make agent-test               # Agent tests only
make webhook-test             # Webhook tests only
make cmd-test                 # byohctl tests (go test ./cmd/...)
make test-e2e                 # End-to-end tests (requires a cluster)
make test-e2e-linux-vm        # E2E tests in Linux VM (use on macOS to avoid false negatives)

# Code quality
make lint                     # Run golangci-lint
make fmt                      # go fmt
make vet                      # go vet

# Code generation (run after changing types or markers)
make generate                 # Regenerate DeepCopy methods
make manifests                # Regenerate CRDs and RBAC from markers

# Deploy
make install                  # Install CRDs into cluster ($KUBECONFIG)
make deploy                   # Deploy controller to cluster
make run                      # Run controller locally against $KUBECONFIG cluster
```

### Always use `make` targets — never invoke `go`/`gofmt` directly

Never type `go build`, `go test`, `go vet`, `go run`, or the standalone `gofmt` binary as the
literal command in this repo — including narrow, one-off sanity checks, and even when the flags
would be identical to what a Makefile target already runs internally. Use `make <target>`
(`build`, `vet`, `fmt`, `lint`, `*-test`) instead. Targets pin this repo's `GOTOOLCHAIN`
(`Makefile:8`), set up required env/tooling (`fetch_ext_bins.sh`), pass build tags a raw
invocation easily misses (e.g. `-tags=e2e` for `test/e2e`), and scope `golangci-lint`'s cache
per-worktree to avoid cross-worktree cache poisoning when `make lint` runs concurrently in other
worktrees. Skipping the target produces false-negative failures (or false-positive lint findings
against the wrong files) that look like real regressions rather than faster feedback.

```bash
# Full suites
make controller-test   # ./controllers/infrastructure/
make agent-test        # ./agent/...
make webhook-test      # ./apis/infrastructure/v1beta2
make test-e2e-linux-vm GINKGO_FOCUS="test description"   # e2e, scoped to one spec (macOS-safe)
```

`test-e2e` and `test-e2e-linux-vm` stop at a `[Y/n]` prompt (`take-user-input`, `Makefile:339`).
When running them non-interactively (agent sessions, Herdr panes), pipe `yes` to answer the prompt:

```bash
yes | make test-e2e GINKGO_FOCUS="test description"
```

**Known gap:** `controller-test`/`agent-test`/`webhook-test` don't expose a focus/skip variable the
way `test-e2e` does via `GINKGO_FOCUS`. If you genuinely need to scope one of those down to a
single spec while iterating, it's fine to drop to `ginkgo -focus "description" <pkg>` or
`go test -run "TestName" <pkg>` for that one iteration — but re-run the full `make <target>`
before treating the change as verified. The raw command is a speed shortcut for iteration, not a
substitute for the make-driven signal.

On macOS, always use the `-linux-vm` variant for anything that spins up docker/systemd containers
(`agent-test-linux-vm`, `test-e2e-linux-vm`) — plain targets give false-negative failures in the
macOS sandbox (no real dockerd, no `/etc/os-release`), not real regressions.

## Architecture

### Three-Binary Design

The project produces three binaries from one Go module:
- **Manager** (`main.go`) — runs in the management cluster; reconciles `ByoCluster`, `ByoMachine`, `ByoHost`, and related CRs.
- **Host Agent** (`agent/main.go`) — runs as a daemon on each BYO host; registers the host with the management cluster and drives Kubernetes installation.
- **byohctl** (`cmd/byohctl/`) — operator-facing CLI for onboarding, deauthorizing, and decommissioning a host (`cmd/byohctl/cmd/{onboard,deauthorise,decommission}.go`). Has its own `cmd/byohctl/Makefile`; tests run via `make cmd-test`.

### Custom Resources (`apis/infrastructure/v1beta2/`)

| Resource | Purpose |
|---|---|
| `ByoHost` | Represents a registered Linux host; the agent creates/owns this |
| `ByoMachine` | Represents a Kubernetes node backed by a BYO host |
| `ByoCluster` | Represents the cluster-level infrastructure |
| `K8sInstallerConfig` | Installer-specific configuration for a host |
| `BootstrapKubeconfig` | Manages the kubeconfig secret used by the agent to bootstrap |
| `ByoMachineTemplate` / `ByoClusterTemplate` | Reusable templates for the above |

All types are served and stored only as `v1beta2`, use `[]metav1.Condition`, and follow the Cluster API v1beta2 provider contract (CRD label `cluster.x-k8s.io/v1beta2: v1beta2`; `metadata.yaml` maps series 2027.4 to v1beta2). `ByoMachine`/`ByoCluster` report `status.initialization.provisioned` plus `Ready` and `Paused` conditions, with no `status.ready`. The CRDs keep an unserved `v1beta1` stub, which ships in the 2027.4 series and is removed in the next series; `controllers/migration` (leader-elected) rewrites old objects and sets `storedVersions` to `[v1beta2]`. Types use finalizers for cleanup.

### Controllers (`controllers/infrastructure/`)

Each controller file maps 1:1 to a resource. Key reconciliation flows:

- `byomachine_controller.go` — the most complex; matches a `ByoMachine` to an available `ByoHost`, injects bootstrap data, and tracks node registration status. Uses `byomachine_scope.go` as a context helper. The only controller that uses CAPI's `clustercache.ClusterCache` (wired in `main.go` as `ClusterCache: clusterCache`) to reach workload-cluster objects from the management cluster; all other controllers use only the local management cluster client.
- `byohost_controller.go` — manages host lifecycle; cleans up when hosts are released.
- `byoadmission_controller.go` — auto-approves CSRs from registered hosts.
- `bootstrapkubeconfig_controller.go` — creates the short-lived kubeconfig the agent uses to register itself.
- `k8sinstallerconfig_controller.go` — resolves OCI bundle references and renders installer scripts onto `ByoHost` objects; drives the k8s install/uninstall lifecycle from the management-cluster side.
- `byomachinetemplate_controller.go` — validates immutability of `ByoMachineTemplate` fields.

### Host Agent (`agent/`)

Sub-packages:
- `registration/` — registers the host as a `ByoHost` CR using the bootstrap kubeconfig
- `reconciler/` — reconciliation loop that drives k8s installation/removal based on `ByoHost` spec
- `cloudinit/` — generates and executes cloud-init scripts for bootstrap data

### Installer Framework (`installer/`)

Pluggable installer interface. Kubernetes components are distributed as OCI bundle images. `bundle_builder/` creates these images; `bundle_downloader.go` fetches them at install time; `registry.go` resolves bundle references.

## Testing Patterns

Existing tests use **Ginkgo v2** + **Gomega** and **Counterfeiter** for mocks (generated fakes live in `**/fakes/` directories). Controller tests use `envtest` (real API server + etcd) rather than mocking the client. E2E tests live in `test/e2e/` and require a real cluster.

When adding a new controller or type, run `make generate && make manifests` before writing tests.

### New unit tests

- Unit tests go in a regular `<file>_test.go` named after the file they test (e.g. tests for `state.go` go in `state_test.go`).
- Do not create new `_internal_test.go` files. That naming is an anti-pattern here.
- New unit tests are vanilla Go `testing` + testify, not Ginkgo.
- Existing Ginkgo tests will either be removed, or their files renamed to `<file>_external_test.go` so that `<file>_test.go` holds the vanilla unit tests.

A throwaway local registry is available if future e2e work needs to serve a real built artifact without touching quay.io: `test/e2e/e2e_agent_bundle_registry.go`'s `ensureLocalAgentBundleRegistry` builds and serves an agent `.deb` bundle this way for the `byohctl` e2e spec (`test/e2e/e2e_byohctl_test.go`), since quay.io's published bundle is only tagged for commits already on `main`/`ci-*`. Be aware it only kicks in if `build/pf9-byohost/debsrc/` already exists (from `make build-host-agent-deb`, run separately in `.github/workflows/e2e.yml` — not part of `make test-e2e`'s own dependency chain, since it needs `fpm`/ruby installed); without that prerequisite, the spec skips locally but **fails** (not skips) when `CI` is set, so a broken prerequisite can't silently drop coverage.

## Code Generation

After editing type files in `apis/`, always regenerate:
```bash
make generate   # updates zz_generated.deepcopy.go
make manifests  # updates config/crd/bases/ and config/rbac/
```

Markers in type files (e.g. `// +kubebuilder:object:root=true`) drive controller-gen; don't edit generated files by hand.

The CRDs and deepcopy files are not the only generated files. The e2e cluster templates (`make cluster-templates-v1beta2 cluster-templates-e2e`) and the helm chart templates (`make helm`) are generated too, and CI fails a PR whose generated files differ from the commit.

After changing anything under `apis/`, `config/`, `charts/` or `test/e2e/data/`, regenerate with the targets above and commit the result. Before every push, run:
```bash
make verify-generated   # runs every generator CI checks, fails if a generated file changes
```

It needs a tree with no tracked changes, so commit or stash first. Run `make install-git-hooks` once per clone to have a `pre-push` hook run it in the current worktree whenever you push the checked-out branch (`git push --no-verify` skips it).

## Linting

Config is in `.golangci.yml` (v2 schema, timeout 10 min). Key enabled linters include `gosec`, `staticcheck`, `errcheck`, `gocyclo`, and `depguard`. Run `make lint` before submitting; CI enforces this via `golangci-lint-action@v9`, which reads its version from the Makefile's `GOLANGCI_LINT_VERSION` through `make golangci-lint-version`.

Gotcha: `make lint` installs `bin/golangci-lint-<version>-go<GO_VERSION>` if that file is missing, so bumping the pinned linter version or the Go version in `.tool-versions` triggers a fresh install on its own. Old `bin/golangci-lint-*` binaries are left behind and can be deleted.

## Licensing

Most existing files carry a VMware copyright header, e.g.:
```go
// Copyright 2021 VMware, Inc. All Rights Reserved.
// SPDX-License-Identifier: Apache-2.0
```

- Never remove or replace an existing copyright header, including VMware's.
- Never edit `LICENSE` or `NOTICE`. Bulk rewrites, such as a module path rename, must match the full string being replaced and must not touch copyright text. A blanket replace of `vmware-tanzu` or `VMware` is not allowed.
- When editing a file going forward, add a Platform9 copyright line above the `SPDX-License-Identifier` line (don't replace the existing one) using the current year:
```go
// Copyright 2021 VMware, Inc. All Rights Reserved.
// Copyright 2026 Platform9, Inc. All Rights Reserved.
// SPDX-License-Identifier: Apache-2.0
```
- New files that have no prior header get a Platform9-only header.
