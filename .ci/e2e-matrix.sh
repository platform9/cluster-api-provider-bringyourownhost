#!/usr/bin/env bash
# Copyright 2026 Platform9, Inc. All Rights Reserved.
# SPDX-License-Identifier: Apache-2.0
set -Eeuo pipefail

# e2e-matrix.sh - prints the e2e matrix as JSON: {"include":[{"ubuntu":...,"kubernetes":...,"kubernetes_upgrade_from":...}]}
# and appends "matrix=<json>" to $GITHUB_OUTPUT (if set).
#
# Required env: GITHUB_EVENT_NAME
# Required env for push events: GITHUB_REF
# Required env for workflow_dispatch: INPUT_UBUNTU_VERSION, INPUT_KUBERNETES_VERSION

readonly DEFAULT_UBUNTU=26.04
readonly DEFAULT_KUBERNETES=v1.36.7

cells=()

# upgrade_from prints the version the upgrade specs start on for a cell's Kubernetes version: the
# previous minor's latest patch, so the specs exercise a one-minor upgrade.
upgrade_from() {
  case "$1" in
  v1.34.13) echo v1.33.13 ;;
  v1.35.11) echo v1.34.13 ;;
  v1.36.7) echo v1.35.11 ;;
  *)
    echo "no upgrade-from version for Kubernetes $1" >&2
    return 1
    ;;
  esac
}

# add_cell appends one matrix entry, as a JSON object, to the global cells array. It fails for a
# Kubernetes version without an upgrade-from version.
add_cell() {
  local from entry
  from=$(upgrade_from "$2") || return 1
  entry=$(jq -cn --arg ubuntu "$1" --arg kubernetes "$2" --arg from "${from}" \
    '{ubuntu: $ubuntu, kubernetes: $kubernetes, kubernetes_upgrade_from: $from}')
  cells+=("${entry}")
}

main() {
  local event=${GITHUB_EVENT_NAME:?GITHUB_EVENT_NAME is required}
  local ref=${GITHUB_REF:-}

  case "${event}" in
  pull_request)
    add_cell "${DEFAULT_UBUNTU}" "${DEFAULT_KUBERNETES}" || return 1
    ;;
  push)
    case "${ref}" in
    refs/heads/main | refs/tags/ci-*)
      local ubuntu kubernetes
      for ubuntu in 26.04 24.04; do
        for kubernetes in v1.36.7 v1.35.11 v1.34.13; do
          add_cell "${ubuntu}" "${kubernetes}" || return 1
        done
      done
      ;;
    refs/tags/ci-*)
      add_cell "${DEFAULT_UBUNTU}" "${DEFAULT_KUBERNETES}" || return 1
      ;;
    *)
      echo "no e2e matrix for push to ${ref}" >&2
      return 1
      ;;
    esac
    ;;
  workflow_dispatch)
    add_cell "${INPUT_UBUNTU_VERSION:?INPUT_UBUNTU_VERSION is required}" \
      "${INPUT_KUBERNETES_VERSION:?INPUT_KUBERNETES_VERSION is required}" || return 1
    ;;
  *)
    echo "no e2e matrix for event ${event}" >&2
    return 1
    ;;
  esac

  local matrix
  matrix=$(printf '%s\n' "${cells[@]}" | jq -cs '{include: .}')
  echo "${matrix}"
  if [[ -n "${GITHUB_OUTPUT:-}" ]]; then
    echo "matrix=${matrix}" >>"${GITHUB_OUTPUT}"
  fi
}

main "$@"
