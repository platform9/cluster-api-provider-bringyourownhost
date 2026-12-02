#!/usr/bin/env bash
# Copyright 2026 Platform9, Inc. All Rights Reserved.
# SPDX-License-Identifier: Apache-2.0
set -Eeuo pipefail

# e2e-matrix.sh - prints the e2e matrix as JSON: {"include":[{"ubuntu":...,"kubernetes":...}]}
# and appends "matrix=<json>" to $GITHUB_OUTPUT (if set).
#
# Required env: GITHUB_EVENT_NAME
# Required env for push events: GITHUB_REF
# Required env for workflow_dispatch: INPUT_UBUNTU_VERSION, INPUT_KUBERNETES_VERSION

readonly DEFAULT_UBUNTU=26.04
readonly DEFAULT_KUBERNETES=v1.36.7

# cell prints one matrix entry as a JSON object.
cell() {
  jq -cn --arg ubuntu "$1" --arg kubernetes "$2" '{ubuntu: $ubuntu, kubernetes: $kubernetes}'
}

main() {
  local event=${GITHUB_EVENT_NAME:?GITHUB_EVENT_NAME is required}
  local ref=${GITHUB_REF:-}
  local cells=()

  case "${event}" in
  pull_request)
    cells+=("$(cell "${DEFAULT_UBUNTU}" "${DEFAULT_KUBERNETES}")")
    ;;
  push)
    case "${ref}" in
    refs/heads/main)
      cells+=("$(cell "${DEFAULT_UBUNTU}" "${DEFAULT_KUBERNETES}")")
      cells+=("$(cell 24.04 "${DEFAULT_KUBERNETES}")")
      ;;
    refs/tags/ci-*)
      cells+=("$(cell "${DEFAULT_UBUNTU}" "${DEFAULT_KUBERNETES}")")
      ;;
    *)
      echo "no e2e matrix for push to ${ref}" >&2
      return 1
      ;;
    esac
    ;;
  workflow_dispatch)
    cells+=("$(cell "${INPUT_UBUNTU_VERSION:?INPUT_UBUNTU_VERSION is required}" \
      "${INPUT_KUBERNETES_VERSION:?INPUT_KUBERNETES_VERSION is required}")")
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
