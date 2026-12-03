#!/usr/bin/env bash
# Copyright 2026 Platform9, Inc. All Rights Reserved.
# SPDX-License-Identifier: Apache-2.0
set -Eeuo pipefail

# e2e-matrix-summary_test.sh - feeds e2e-matrix-summary.sh literal matrices and job lists, and
# compares the markdown it renders and the count of cells that did not pass against literal
# expectations. Exits non-zero if any check fails.

SCRIPT_DIR=$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)
readonly SCRIPT_DIR

# shellcheck source-path=SCRIPTDIR
# shellcheck source=e2e-matrix-summary.sh
source "${SCRIPT_DIR}/e2e-matrix-summary.sh"

failures=0

pass() { printf 'PASS %s\n' "$1"; }
fail() {
  printf 'FAIL %s: %s\n' "$1" "$2"
  failures=$((failures + 1))
}

# check_equal NAME WANT GOT
check_equal() {
  if [[ "$3" == "$2" ]]; then
    pass "$1"
  else
    fail "$1" "$(printf 'want:\n%s\ngot:\n%s' "$2" "$3")"
  fi
}

# Two Ubuntu releases and two Kubernetes versions. Only v1.36.7 has an upgrade.
readonly MATRIX_FOUR_CELLS='{"include":[
  {"ubuntu":"26.04","kubernetes":"v1.36.7","kubernetes_upgrade_from":"v1.35.11"},
  {"ubuntu":"24.04","kubernetes":"v1.36.7","kubernetes_upgrade_from":"v1.35.11"},
  {"ubuntu":"26.04","kubernetes":"v1.35.11"},
  {"ubuntu":"24.04","kubernetes":"v1.35.11"}]}'

# Three of the four cells, so the grid has a blank cell. The cell (24.04, v1.35.11) is absent.
readonly MATRIX_THREE_CELLS='{"include":[
  {"ubuntu":"26.04","kubernetes":"v1.36.7","kubernetes_upgrade_from":"v1.35.11"},
  {"ubuntu":"24.04","kubernetes":"v1.36.7","kubernetes_upgrade_from":"v1.35.11"},
  {"ubuntu":"26.04","kubernetes":"v1.35.11"}]}'

readonly JOBS_ALL_PASS='[
  {"name":"e2e-cells","conclusion":"success","html_url":"https://github.com/o/r/actions/runs/1/job/10"},
  {"name":"e2e (26.04, v1.36.7)","conclusion":"success","html_url":"https://github.com/o/r/actions/runs/1/job/11"},
  {"name":"e2e (24.04, v1.36.7)","conclusion":"success","html_url":"https://github.com/o/r/actions/runs/1/job/12"},
  {"name":"e2e (26.04, v1.35.11)","conclusion":"success","html_url":"https://github.com/o/r/actions/runs/1/job/13"},
  {"name":"e2e (24.04, v1.35.11)","conclusion":"success","html_url":"https://github.com/o/r/actions/runs/1/job/14"}]'

readonly JOBS_ONE_FAILS='[
  {"name":"e2e (26.04, v1.36.7)","conclusion":"success","html_url":"https://github.com/o/r/actions/runs/1/job/11"},
  {"name":"e2e (24.04, v1.36.7)","conclusion":"failure","html_url":"https://github.com/o/r/actions/runs/1/job/12"},
  {"name":"e2e (26.04, v1.35.11)","conclusion":"cancelled","html_url":"https://github.com/o/r/actions/runs/1/job/13"},
  {"name":"e2e (24.04, v1.35.11)","conclusion":"success","html_url":"https://github.com/o/r/actions/runs/1/job/14"}]'

# run_main MATRIX_JSON JOBS_JSON runs main with fetch_jobs stubbed to return JOBS_JSON, and returns
# main's exit status. The grid goes to stdout, which is discarded.
run_main() {
  local jobs_json=$2
  fetch_jobs() { printf '%s' "${jobs_json}"; }
  (
    unset GITHUB_STEP_SUMMARY
    CELLS_RESULT=${CELLS_RESULT:-success} MATRIX=$1 main
  ) >/dev/null 2>&1
}

# run_main_stderr MATRIX_JSON JOBS_JSON is run_main with stderr kept and stdout discarded.
run_main_stderr() {
  local jobs_json=$2
  fetch_jobs() { printf '%s' "${jobs_json}"; }
  (
    unset GITHUB_STEP_SUMMARY
    { CELLS_RESULT=${CELLS_RESULT:-success} MATRIX=$1 main >/dev/null; } 2>&1
  )
}

# Not named main: that would replace the main of e2e-matrix-summary.sh, which run_main calls.
run_tests() {
  local want status

  want='## e2e matrix

| Kubernetes | 26.04 | 24.04 |
|---|---|---|
| v1.36.7 (from v1.35.11) | ✅ [passed](https://github.com/o/r/actions/runs/1/job/11) | ✅ [passed](https://github.com/o/r/actions/runs/1/job/12) |
| v1.35.11 | ✅ [passed](https://github.com/o/r/actions/runs/1/job/13) | ✅ [passed](https://github.com/o/r/actions/runs/1/job/14) |'
  check_equal "all pass: grid" "${want}" "$(render_summary "${MATRIX_FOUR_CELLS}" "${JOBS_ALL_PASS}")"
  check_equal "all pass: no unpassed cells" "0" "$(count_unpassed "${MATRIX_FOUR_CELLS}" "${JOBS_ALL_PASS}")"

  want='## e2e matrix

| Kubernetes | 26.04 | 24.04 |
|---|---|---|
| v1.36.7 (from v1.35.11) | ✅ [passed](https://github.com/o/r/actions/runs/1/job/11) | ❌ [failed](https://github.com/o/r/actions/runs/1/job/12) |
| v1.35.11 | ⚪ [cancelled](https://github.com/o/r/actions/runs/1/job/13) | ✅ [passed](https://github.com/o/r/actions/runs/1/job/14) |'
  check_equal "one fails: grid" "${want}" "$(render_summary "${MATRIX_FOUR_CELLS}" "${JOBS_ONE_FAILS}")"
  check_equal "one fails: two unpassed cells" "2" "$(count_unpassed "${MATRIX_FOUR_CELLS}" "${JOBS_ONE_FAILS}")"

  want='## e2e matrix

| Kubernetes | 26.04 | 24.04 |
|---|---|---|
| v1.36.7 (from v1.35.11) | ✅ [passed](https://github.com/o/r/actions/runs/1/job/11) | ✅ [passed](https://github.com/o/r/actions/runs/1/job/12) |
| v1.35.11 | ✅ [passed](https://github.com/o/r/actions/runs/1/job/13) |  |'
  check_equal "cell not in the matrix is blank" "${want}" "$(render_summary "${MATRIX_THREE_CELLS}" "${JOBS_ALL_PASS}")"
  check_equal "cell not in the matrix is not counted" "0" "$(count_unpassed "${MATRIX_THREE_CELLS}" "${JOBS_ALL_PASS}")"

  want='## e2e matrix

| Kubernetes | 26.04 |
|---|---|
| v1.36.7 | ⚪ missing |'
  check_equal "cell without a job shows as missing" "${want}" \
    "$(render_summary '{"include":[{"ubuntu":"26.04","kubernetes":"v1.36.7"}]}' '[]')"
  check_equal "cell without a job is unpassed" "1" \
    "$(count_unpassed '{"include":[{"ubuntu":"26.04","kubernetes":"v1.36.7"}]}' '[]')"

  check_equal "no job matches any cell: error message" \
    "no e2e job matched any matrix cell; check that the e2e job name in e2e.yml is still 'e2e (<ubuntu>, <kubernetes>)'" \
    "$(run_main_stderr "${MATRIX_FOUR_CELLS}" '[{"name":"e2e-cells","conclusion":"success","html_url":"https://github.com/o/r/actions/runs/1/job/10"}]' || true)"
  run_main "${MATRIX_FOUR_CELLS}" '[]' && status=0 || status=$?
  check_equal "no job matches any cell: exit status" "1" "${status}"

  run_main "${MATRIX_FOUR_CELLS}" "${JOBS_ALL_PASS}" && status=0 || status=$?
  check_equal "all pass: exit status" "0" "${status}"
  run_main "${MATRIX_FOUR_CELLS}" "${JOBS_ONE_FAILS}" && status=0 || status=$?
  check_equal "one fails: exit status" "1" "${status}"

  check_equal "e2e-cells failed: error message" \
    "e2e-cells ended with result 'failure', so no e2e matrix ran" \
    "$(CELLS_RESULT=failure run_main_stderr "${MATRIX_FOUR_CELLS}" "${JOBS_ALL_PASS}" || true)"
  CELLS_RESULT=failure run_main "${MATRIX_FOUR_CELLS}" "${JOBS_ALL_PASS}" && status=0 || status=$?
  check_equal "e2e-cells failed: exit status" "1" "${status}"

  check_equal "empty matrix: error message" \
    "the e2e matrix is empty, so no e2e cell ran" \
    "$(run_main_stderr '' "${JOBS_ALL_PASS}" || true)"
  run_main '' "${JOBS_ALL_PASS}" && status=0 || status=$?
  check_equal "empty matrix: exit status" "1" "${status}"

  check_equal "zero-cell matrix: error message" \
    "the e2e matrix is empty; check the selected set in .ci/e2e-matrix.json" \
    "$(run_main_stderr '{"include":[]}' '[]' || true)"
  run_main '{"include":[]}' '[]' && status=0 || status=$?
  check_equal "zero-cell matrix: exit status" "1" "${status}"

  if [[ ${failures} -ne 0 ]]; then
    printf '%s case(s) failed\n' "${failures}" >&2
    return 1
  fi
}

run_tests
