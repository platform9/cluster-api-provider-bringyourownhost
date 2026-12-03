#!/usr/bin/env bash
# Copyright 2026 Platform9, Inc. All Rights Reserved.
# SPDX-License-Identifier: Apache-2.0
set -Eeuo pipefail

# e2e-matrix-summary.sh - turns the e2e matrix jobs of this workflow run into a markdown grid and
# a single pass/fail exit status.
#
#   rows     Kubernetes versions, shown as "v1.36.7 (from v1.35.11)" when the cell has an upgrade
#   columns  Ubuntu releases
#   cells    a link to the cell's job, or blank if that pair is not in the matrix
#
# The grid goes to $GITHUB_STEP_SUMMARY (stdout if unset). The exit status is non-zero when any
# matrix cell's job did not succeed, when e2e-cells did not succeed, or when MATRIX is empty.
#
# Required env: CELLS_RESULT (the result of the e2e-cells job), MATRIX (the matrix JSON that
# e2e-matrix.sh printed), GITHUB_REPOSITORY, GITHUB_RUN_ID, GH_TOKEN
#
# The functions take JSON as arguments, which is how e2e-matrix-summary_test.sh calls them:
#   MATRIX_JSON  {"include":[{"ubuntu":"26.04","kubernetes":"v1.36.7","kubernetes_upgrade_from":"v1.35.11"}]}
#                (kubernetes_upgrade_from is optional)
#   JOBS_JSON    [{"name":"e2e (26.04, v1.36.7)","conclusion":"success","html_url":"https://..."}]

# fetch_jobs prints this run's jobs as one JSON array. gh api --paginate prints one object per
# page, each with a "jobs" array.
fetch_jobs() {
  gh api "repos/${GITHUB_REPOSITORY}/actions/runs/${GITHUB_RUN_ID}/jobs?filter=latest" --paginate |
    jq -s '[.[].jobs[]]'
}

# cell_results MATRIX_JSON JOBS_JSON prints one entry per matrix cell: the cell, plus the
# conclusion and URL of its job. A cell with no job gets the conclusion "missing".
cell_results() {
  local matrix_json=$1 jobs_json=$2
  jq -c --argjson jobs "${jobs_json}" '
    [.include[] | . as $cell
      | ($jobs | map(select(.name == "e2e (\($cell.ubuntu), \($cell.kubernetes))")) | first) as $job
      | {
        ubuntu: $cell.ubuntu,
        kubernetes: $cell.kubernetes,
        upgrade_from: $cell.kubernetes_upgrade_from,
        conclusion: ($job.conclusion // (if $job == null then "missing" else "unknown" end)),
        url: $job.html_url
      }]' <<<"${matrix_json}"
}

# count_missing MATRIX_JSON JOBS_JSON prints how many matrix cells have no job in this run.
count_missing() {
  cell_results "$1" "$2" | jq 'map(select(.conclusion == "missing")) | length'
}

# count_unpassed MATRIX_JSON JOBS_JSON prints how many matrix cells did not succeed.
count_unpassed() {
  cell_results "$1" "$2" | jq 'map(select(.conclusion != "success")) | length'
}

# render_summary MATRIX_JSON JOBS_JSON prints the markdown grid.
render_summary() {
  cell_results "$1" "$2" | jq -r '
    def unique_in_order: reduce .[] as $x ([]; if any(.[]; . == $x) then . else . + [$x] end);
    def icon: {success: "✅", failure: "❌"}[.conclusion] // "⚪";
    def word: {success: "passed", failure: "failed"}[.conclusion] // .conclusion;
    def cell_text: "\(icon) " + (if .url == null then word else "[\(word)](\(.url))" end);

    . as $cells
    | ($cells | map(.ubuntu) | unique_in_order) as $ubuntus
    | ($cells | map(.kubernetes) | unique_in_order) as $versions
    | "## e2e matrix",
      "",
      "| Kubernetes | \($ubuntus | join(" | ")) |",
      "|---|\($ubuntus | map("---|") | join(""))",
      ($versions[] as $version
        | [$cells[] | select(.kubernetes == $version)] as $row
        | ($row[0].upgrade_from | if . then "\($version) (from \(.))" else $version end) as $row_name
        | ($ubuntus | map(. as $ubuntu
            | [$row[] | select(.ubuntu == $ubuntu)] | first | if . then cell_text else "" end)
          | join(" | ")) as $texts
        | "| \($row_name) | \($texts) |")'
}

main() {
  local cells_result=${CELLS_RESULT:?CELLS_RESULT is required}
  local summary_file=${GITHUB_STEP_SUMMARY:-/dev/stdout}
  local message
  if [[ "${cells_result}" != "success" ]]; then
    message="e2e-cells ended with result '${cells_result}', so no e2e matrix ran"
    echo "${message}" >&2
    echo "${message}" >>"${summary_file}"
    return 1
  fi
  local matrix=${MATRIX:-}
  if [[ -z "${matrix}" ]]; then
    message="the e2e matrix is empty, so no e2e cell ran"
    echo "${message}" >&2
    echo "${message}" >>"${summary_file}"
    return 1
  fi

  local cells
  cells=$(jq '.include | length' <<<"${matrix}")
  if [[ "${cells}" -eq 0 ]]; then
    message="the e2e matrix is empty; check the selected set in .ci/e2e-matrix.json"
    echo "${message}" >&2
    echo "${message}" >>"${summary_file}"
    return 1
  fi

  local jobs
  jobs=$(fetch_jobs)
  render_summary "${matrix}" "${jobs}" >>"${summary_file}"

  local missing
  missing=$(count_missing "${matrix}" "${jobs}")
  if [[ "${missing}" -eq "${cells}" ]]; then
    echo "no e2e job matched any matrix cell; check that the e2e job name in e2e.yml is still 'e2e (<ubuntu>, <kubernetes>)'" >&2
    return 1
  fi

  local unpassed
  unpassed=$(count_unpassed "${matrix}" "${jobs}")
  if [[ "${unpassed}" -ne 0 ]]; then
    echo "${unpassed} matrix cell(s) did not pass" >&2
    return 1
  fi
}

if [[ "${BASH_SOURCE[0]}" == "$0" ]]; then
  main "$@"
fi
