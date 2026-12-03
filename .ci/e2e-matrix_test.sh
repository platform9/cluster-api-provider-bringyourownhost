#!/usr/bin/env bash
# Copyright 2026 Platform9, Inc. All Rights Reserved.
# SPDX-License-Identifier: Apache-2.0
set -Eeuo pipefail

# e2e-matrix_test.sh - runs e2e-matrix.sh once per event and compares the matrix it prints and the
# line it appends to $GITHUB_OUTPUT against literal expectations. It also checks that the manual
# dispatch choices in e2e.yml match e2e-matrix.json, that the e2e job name is the one
# e2e-matrix-summary.sh matches on, and that the Makefile's and BYOHDockerFile's default Ubuntu
# release and provider.yaml's KUBERNETES_VERSION are the pull_request ones. Exits non-zero if any
# check fails.

SCRIPT_DIR=$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)
readonly SCRIPT_DIR
readonly SCRIPT="${SCRIPT_DIR}/e2e-matrix.sh"
readonly MATRIX_FILE="${SCRIPT_DIR}/e2e-matrix.json"
readonly WORKFLOW="${SCRIPT_DIR}/../.github/workflows/e2e.yml"
readonly PROVIDER_CONFIG="${SCRIPT_DIR}/../test/e2e/config/provider.yaml"
readonly MAKEFILE="${SCRIPT_DIR}/../Makefile"
readonly DOCKERFILE="${SCRIPT_DIR}/../test/e2e/BYOHDockerFile"

failures=0

pass() { printf 'PASS %s\n' "$1"; }
fail() {
  printf 'FAIL %s: %s\n' "$1" "$2"
  failures=$((failures + 1))
}

# run_case NAME EVENT REF INPUT_CELLS INPUT_UBUNTU INPUT_KUBERNETES EXPECTED_JSON
# An empty EXPECTED_JSON means the script must exit non-zero.
run_case() {
  local name=$1 event=$2 ref=$3 input_cells=$4 input_ubuntu=$5 input_k8s=$6 expected=$7
  local out_file stdout status=0
  out_file=$(mktemp)

  stdout=$(
    unset GITHUB_REF INPUT_CELLS INPUT_UBUNTU_VERSION INPUT_KUBERNETES_VERSION
    export GITHUB_EVENT_NAME="${event}" GITHUB_OUTPUT="${out_file}"
    [[ -n "${ref}" ]] && export GITHUB_REF="${ref}"
    [[ -n "${input_cells}" ]] && export INPUT_CELLS="${input_cells}"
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

# check_same_list NAME WORKFLOW_PATH MATRIX_PATH compares a list in e2e.yml (read with yq, as JSON) with
# a list in e2e-matrix.json. Order does not matter.
check_same_list() {
  local name=$1 workflow_path=$2 matrix_path=$3
  local in_workflow in_matrix
  in_workflow=$(yq -o=json -I0 "${workflow_path} | sort" "${WORKFLOW}")
  in_matrix=$(jq -c "${matrix_path} | sort" "${MATRIX_FILE}")
  if [[ "${in_workflow}" == "${in_matrix}" ]]; then
    pass "${name}"
  else
    fail "${name}" "e2e.yml has ${in_workflow}, e2e-matrix.json has ${in_matrix}"
  fi
}

check_equal() {
  local name=$1 actual=$2 expected=$3
  if [[ "${actual}" == "${expected}" ]]; then
    pass "${name}"
  else
    fail "${name}" "got ${actual}, want ${expected}"
  fi
}

# check_every_version_has_details fails for a Kubernetes version in any set that has no row in the
# kubernetes table.
check_every_version_has_details() {
  local missing
  missing=$(jq -c '[.pull_request, .main | .kubernetes[]] - (.kubernetes | keys)' \
    "${MATRIX_FILE}")
  if [[ "${missing}" == "[]" ]]; then
    pass "every version in a set has a kubernetes row"
  else
    fail "every version in a set has a kubernetes row" "no row for ${missing}"
  fi
}

# check_incomplete_row_fails FIELD removes FIELD from the v1.36.7 row of a copy of e2e-matrix.json and
# checks that e2e-matrix.sh fails with a message naming the version and the field.
check_incomplete_row_fails() {
  local field=$1 tmp_matrix stderr status=0
  tmp_matrix=$(mktemp)
  jq --arg field "${field}" 'del(.kubernetes["v1.36.7"][$field])' "${MATRIX_FILE}" >"${tmp_matrix}"
  stderr=$(env -u GITHUB_OUTPUT GITHUB_EVENT_NAME=pull_request MATRIX_FILE="${tmp_matrix}" \
    bash "${SCRIPT}" 2>&1 >/dev/null) || status=$?
  rm -f "${tmp_matrix}"

  if [[ ${status} -eq 0 ]]; then
    fail "row without ${field}" "expected a non-zero exit, got 0"
    return
  fi
  check_equal "row without ${field}: error message" \
    "$(grep -o 'Kubernetes version.*' <<<"${stderr}")" \
    "Kubernetes version v1.36.7 has no ${field} in \"kubernetes\" in e2e-matrix.json"
}

main() {
  local c36_26='{"ubuntu":"26.04","kubernetes":"v1.36.7","kubernetes_upgrade_from":"v1.35.11","etcd_upgrade_to":"3.6.8-0","coredns_upgrade_to":"v1.14.2"}'
  local c35_26='{"ubuntu":"26.04","kubernetes":"v1.35.11","kubernetes_upgrade_from":"v1.34.13","etcd_upgrade_to":"3.6.6-0","coredns_upgrade_to":"v1.13.1"}'
  local c34_26='{"ubuntu":"26.04","kubernetes":"v1.34.13","kubernetes_upgrade_from":"v1.33.13","etcd_upgrade_to":"3.6.5-0","coredns_upgrade_to":"v1.12.1"}'
  local c36_24='{"ubuntu":"24.04","kubernetes":"v1.36.7","kubernetes_upgrade_from":"v1.35.11","etcd_upgrade_to":"3.6.8-0","coredns_upgrade_to":"v1.14.2"}'
  local c35_24='{"ubuntu":"24.04","kubernetes":"v1.35.11","kubernetes_upgrade_from":"v1.34.13","etcd_upgrade_to":"3.6.6-0","coredns_upgrade_to":"v1.13.1"}'
  local c34_24='{"ubuntu":"24.04","kubernetes":"v1.34.13","kubernetes_upgrade_from":"v1.33.13","etcd_upgrade_to":"3.6.5-0","coredns_upgrade_to":"v1.12.1"}'
  local pr_cell="{\"include\":[${c36_26}]}"
  local main_cells="{\"include\":[${c36_26},${c35_26},${c34_26},${c36_24},${c35_24},${c34_24}]}"

  run_case "pull_request" pull_request "" "" "" "" "${pr_cell}"
  run_case "push main" push refs/heads/main "" "" "" "${main_cells}"
  run_case "push ci tag" push refs/tags/ci-1234 "" "" "" "${pr_cell}"
  run_case "dispatch one cell, v1.36.7" workflow_dispatch "" one 24.04 v1.36.7 "{\"include\":[${c36_24}]}"
  run_case "dispatch one cell, v1.35.11" workflow_dispatch "" one 26.04 v1.35.11 "{\"include\":[${c35_26}]}"
  run_case "dispatch one cell, v1.34.13" workflow_dispatch "" one 24.04 v1.34.13 "{\"include\":[${c34_24}]}"
  run_case "dispatch one cell, unknown version" workflow_dispatch "" one 24.04 v1.30.0 ""
  run_case "dispatch main set" workflow_dispatch "" main "" "" "${main_cells}"
  run_case "dispatch with unknown cells" workflow_dispatch "" all "" "" ""
  run_case "push to a feature branch" push refs/heads/feature/x "" "" "" ""
  run_case "unknown event" schedule "" "" "" "" ""

  check_same_list "dispatch ubuntu options match main.ubuntu" \
    '.on.workflow_dispatch.inputs.ubuntu_version.options' '.main.ubuntu'
  # shellcheck disable=SC2016 # the ${{ }} expressions are literal text, not shell expansions
  check_equal "e2e job name matches what e2e-matrix-summary.sh looks up" \
    "$(yq '.jobs.e2e.name' "${WORKFLOW}")" 'e2e (${{ matrix.ubuntu }}, ${{ matrix.kubernetes }})'
  check_equal "provider.yaml KUBERNETES_VERSION is the pull_request Kubernetes version" \
    "$(yq '.variables.KUBERNETES_VERSION' "${PROVIDER_CONFIG}")" \
    "$(jq -r '.pull_request.kubernetes[0]' "${MATRIX_FILE}")"
  check_equal "Makefile E2E_UBUNTU_VERSION default is the pull_request Ubuntu release" \
    "$(sed -n 's/^E2E_UBUNTU_VERSION ?= *//p' "${MAKEFILE}")" \
    "$(jq -r '.pull_request.ubuntu[0]' "${MATRIX_FILE}")"
  check_equal "BYOHDockerFile BASE_IMAGE default is ubuntu: plus the pull_request Ubuntu release" \
    "$(sed -n 's/^ARG BASE_IMAGE=//p' "${DOCKERFILE}")" \
    "ubuntu:$(jq -r '.pull_request.ubuntu[0]' "${MATRIX_FILE}")"
  check_same_list "dispatch kubernetes options match the kubernetes table" \
    '.on.workflow_dispatch.inputs.kubernetes_version.options' '.kubernetes | keys'
  check_every_version_has_details
  check_incomplete_row_fails upgrade_from
  check_incomplete_row_fails etcd
  check_incomplete_row_fails coredns

  if [[ ${failures} -ne 0 ]]; then
    printf '%s case(s) failed\n' "${failures}" >&2
    return 1
  fi
}

main "$@"
