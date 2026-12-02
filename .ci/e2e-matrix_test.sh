#!/usr/bin/env bash
# Copyright 2026 Platform9, Inc. All Rights Reserved.
# SPDX-License-Identifier: Apache-2.0
set -Eeuo pipefail

# e2e-matrix_test.sh - runs e2e-matrix.sh once per event and compares the matrix it prints and the
# line it appends to $GITHUB_OUTPUT against literal expectations. Exits non-zero if any case fails.

SCRIPT_DIR=$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)
readonly SCRIPT_DIR
readonly SCRIPT="${SCRIPT_DIR}/e2e-matrix.sh"

failures=0

pass() { printf 'PASS %s\n' "$1"; }
fail() {
  printf 'FAIL %s: %s\n' "$1" "$2"
  failures=$((failures + 1))
}

# run_case NAME EVENT REF INPUT_UBUNTU INPUT_KUBERNETES EXPECTED_JSON
# An empty EXPECTED_JSON means the script must exit non-zero.
run_case() {
  local name=$1 event=$2 ref=$3 input_ubuntu=$4 input_k8s=$5 expected=$6
  local out_file stdout status=0
  out_file=$(mktemp)

  stdout=$(
    unset GITHUB_REF INPUT_UBUNTU_VERSION INPUT_KUBERNETES_VERSION
    export GITHUB_EVENT_NAME="${event}" GITHUB_OUTPUT="${out_file}"
    [[ -n "${ref}" ]] && export GITHUB_REF="${ref}"
    [[ -n "${input_ubuntu}" ]] && export INPUT_UBUNTU_VERSION="${input_ubuntu}"
    [[ -n "${input_k8s}" ]] && export INPUT_KUBERNETES_VERSION="${input_k8s}"
    bash "${SCRIPT}" 2>/dev/null
  ) || status=$?

  if [[ -z "${expected}" ]]; then
    if [[ ${status} -eq 0 ]]; then
      fail "${name}" "expected a non-zero exit, got 0"
    else
      pass "${name}"
    fi
    rm -f "${out_file}"
    return
  fi

  if [[ ${status} -ne 0 ]]; then
    fail "${name}" "exit status ${status}"
  elif [[ "$(jq -S . <<<"${stdout}")" != "$(jq -S . <<<"${expected}")" ]]; then
    fail "${name}" "stdout ${stdout}, want ${expected}"
  elif [[ "$(cat "${out_file}")" != "matrix=${stdout}" ]]; then
    fail "${name}" "GITHUB_OUTPUT $(cat "${out_file}"), want matrix=${stdout}"
  else
    pass "${name}"
  fi
  rm -f "${out_file}"
}

main() {
  local pr_cell='{"include":[{"ubuntu":"26.04","kubernetes":"v1.36.7"}]}'

  run_case "pull_request" pull_request "" "" "" "${pr_cell}"
  run_case "push main" push refs/heads/main "" "" "${pr_cell}"
  run_case "push ci tag" push refs/tags/ci-1234 "" "" "${pr_cell}"
  run_case "workflow_dispatch" workflow_dispatch "" 22.04 v1.35.11 \
    '{"include":[{"ubuntu":"22.04","kubernetes":"v1.35.11"}]}'
  run_case "push to a feature branch" push refs/heads/feature/x "" "" ""
  run_case "unknown event" schedule "" "" "" ""

  if [[ ${failures} -ne 0 ]]; then
    printf '%s case(s) failed\n' "${failures}" >&2
    return 1
  fi
}

main "$@"
