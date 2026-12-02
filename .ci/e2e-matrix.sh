#!/usr/bin/env bash
# Copyright 2026 Platform9, Inc. All Rights Reserved.
# SPDX-License-Identifier: Apache-2.0
set -Eeuo pipefail

# e2e-matrix.sh - prints the e2e matrix as JSON: {"include":[{"ubuntu":...,"kubernetes":...}]}
# and appends "matrix=<json>" to $GITHUB_OUTPUT (if set).
#
# The data lives in e2e-matrix.json. Each event runs one set from it, and a set is a cross
# product: every "ubuntu" release against every "kubernetes" version.
#   pull_request and ci-* tags  run the "pull_request" set.
#   push to main                runs the "main" set.
#   workflow_dispatch           runs one cell, from the dispatch inputs.
#
# Required env: GITHUB_EVENT_NAME
# Required env for push events: GITHUB_REF
# Required env for workflow_dispatch: INPUT_UBUNTU_VERSION, INPUT_KUBERNETES_VERSION

SCRIPT_DIR=$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)
readonly SCRIPT_DIR
readonly MATRIX_FILE="${SCRIPT_DIR}/e2e-matrix.json"

main() {
  local event=${GITHUB_EVENT_NAME:?GITHUB_EVENT_NAME is required}
  local ref=${GITHUB_REF:-}
  local set

  case "${event}" in
  pull_request)
    set=$(jq -c '.pull_request' "${MATRIX_FILE}")
    ;;
  push)
    case "${ref}" in
    refs/heads/main)
      set=$(jq -c '.main' "${MATRIX_FILE}")
      ;;
    refs/tags/ci-*)
      set=$(jq -c '.pull_request' "${MATRIX_FILE}")
      ;;
    *)
      echo "no e2e matrix for push to ${ref}" >&2
      return 1
      ;;
    esac
    ;;
  workflow_dispatch)
    set=$(jq -cn \
      --arg ubuntu "${INPUT_UBUNTU_VERSION:?INPUT_UBUNTU_VERSION is required}" \
      --arg kubernetes "${INPUT_KUBERNETES_VERSION:?INPUT_KUBERNETES_VERSION is required}" \
      '{ubuntu: [$ubuntu], kubernetes: [$kubernetes]}')
    ;;
  *)
    echo "no e2e matrix for event ${event}" >&2
    return 1
    ;;
  esac

  local matrix
  matrix=$(jq -cn --argjson set "${set}" '
    {include: [
      $set.ubuntu[] as $ubuntu
      | $set.kubernetes[] as $kubernetes
      | {ubuntu: $ubuntu, kubernetes: $kubernetes}
    ]}')
  echo "${matrix}"
  if [[ -n "${GITHUB_OUTPUT:-}" ]]; then
    echo "matrix=${matrix}" >>"${GITHUB_OUTPUT}"
  fi
}

main "$@"
