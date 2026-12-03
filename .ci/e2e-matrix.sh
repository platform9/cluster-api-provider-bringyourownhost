#!/usr/bin/env bash
# Copyright 2026 Platform9, Inc. All Rights Reserved.
# SPDX-License-Identifier: Apache-2.0
set -Eeuo pipefail

# e2e-matrix.sh - prints the e2e matrix as JSON and appends "matrix=<json>" to $GITHUB_OUTPUT (if
# set). Each cell is {"ubuntu","kubernetes","kubernetes_upgrade_from","etcd_upgrade_to",
# "coredns_upgrade_to"}.
#
# The data lives in e2e-matrix.json. Each event runs one set from it, and a set is a cross
# product: every "ubuntu" release against every "kubernetes" version.
#   pull_request and ci-* tags  run the "pull_request" set.
#   push to main                runs the "main" set.
#   workflow_dispatch           runs one cell from the dispatch inputs (INPUT_CELLS=one),
#                               or the "main" set (INPUT_CELLS=main).
# The "kubernetes" table gives each version its upgrade_from version (the previous minor's latest
# patch) and the etcd and CoreDNS image tags that version's kubeadm sets. A version in any set,
# or in a dispatch, needs a row there. The dispatch options in e2e.yml must list the table's
# versions and the "main" Ubuntu releases; e2e-matrix_test.sh checks that.
#
# Optional env: MATRIX_FILE, a path that replaces e2e-matrix.json. Only e2e-matrix_test.sh sets it.
#
# Required env: GITHUB_EVENT_NAME
# Required env for push events: GITHUB_REF
# Required env for workflow_dispatch: INPUT_CELLS, and for "one" also INPUT_UBUNTU_VERSION and
# INPUT_KUBERNETES_VERSION

SCRIPT_DIR=$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)
readonly SCRIPT_DIR
readonly MATRIX_FILE="${MATRIX_FILE:-${SCRIPT_DIR}/e2e-matrix.json}"

main() {
  local event=${GITHUB_EVENT_NAME:?GITHUB_EVENT_NAME is required}
  local ref=${GITHUB_REF:-}
  local matrix_set

  case "${event}" in
  pull_request)
    matrix_set=$(jq -c '.pull_request' "${MATRIX_FILE}")
    ;;
  push)
    case "${ref}" in
    refs/heads/main)
      matrix_set=$(jq -c '.main' "${MATRIX_FILE}")
      ;;
    refs/tags/ci-*)
      matrix_set=$(jq -c '.pull_request' "${MATRIX_FILE}")
      ;;
    *)
      echo "no e2e matrix for push to ${ref}" >&2
      return 1
      ;;
    esac
    ;;
  workflow_dispatch)
    case "${INPUT_CELLS:?INPUT_CELLS is required}" in
    one)
      matrix_set=$(jq -cn \
        --arg ubuntu "${INPUT_UBUNTU_VERSION:?INPUT_UBUNTU_VERSION is required}" \
        --arg kubernetes "${INPUT_KUBERNETES_VERSION:?INPUT_KUBERNETES_VERSION is required}" \
        '{ubuntu: [$ubuntu], kubernetes: [$kubernetes]}')
      ;;
    main)
      matrix_set=$(jq -c '.main' "${MATRIX_FILE}")
      ;;
    *)
      echo "unknown cells ${INPUT_CELLS}, want one or main" >&2
      return 1
      ;;
    esac
    ;;
  *)
    echo "no e2e matrix for event ${event}" >&2
    return 1
    ;;
  esac

  local matrix
  matrix=$(jq -c --argjson set "${matrix_set}" '
    .kubernetes as $details
    | {include: [
      $set.ubuntu[] as $ubuntu
      | $set.kubernetes[] as $kubernetes
      | ($details[$kubernetes]
        // error("unknown Kubernetes version \($kubernetes): add it to \"kubernetes\" in e2e-matrix.json")) as $d
      | (["upgrade_from", "etcd", "coredns"] | map(select($d[.] == null))) as $missing
      | if ($missing | length) > 0 then
        error("Kubernetes version \($kubernetes) has no \($missing[0]) in \"kubernetes\" in e2e-matrix.json")
      else {
        ubuntu: $ubuntu,
        kubernetes: $kubernetes,
        kubernetes_upgrade_from: $d.upgrade_from,
        etcd_upgrade_to: $d.etcd,
        coredns_upgrade_to: $d.coredns
      } end
    ]}' "${MATRIX_FILE}")
  echo "${matrix}"
  if [[ -n "${GITHUB_OUTPUT:-}" ]]; then
    echo "matrix=${matrix}" >>"${GITHUB_OUTPUT}"
  fi
}

main "$@"
