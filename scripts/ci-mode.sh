#!/usr/bin/env bash
#
# ci-mode.sh — #3380
#
# Decide whether a ci.yml run is a `full` run or a `review` run, and set the
# tier outputs that follow from it. Only a full run posts `CI · merge-gate`,
# so only a full run can unblock a merge. docs/ci/FULL_CI.md.
#
# A run is a review run only for an ordinary pull request push that changes
# code. Anything unknown is a full run.
#
# Env: EVENT_NAME, ACTION, HAS_FULL_CI, PR_AUTHOR, HEAD_REF, HEAD_REPO, REPO,
#      ALWAYS_FULL (paths-filter result), CODE, GO, WEB.
# Writes to $GITHUB_OUTPUT: mode, go, web, heavy_code, heavy_go, heavy_web.
# Self-test: bash scripts/ci-mode_test.sh

set -euo pipefail

mode=review
reason="pull request push; add the full-ci label for the full run"
if [[ "${EVENT_NAME:-}" != "pull_request" ]]; then
  mode=full reason="${EVENT_NAME:-unknown} event"
elif [[ "${ACTION:-}" == "labeled" && "${HAS_FULL_CI:-}" == "true" ]]; then
  # Whichever label was added: this run replaces any earlier one on the head.
  # A push ignores the label, so it resets the gate.
  mode=full reason="a label event on a pull request labelled full-ci"
elif [[ "${PR_AUTHOR:-}" == "dependabot[bot]" ]]; then
  mode=full reason="Dependabot pull request"
elif [[ "${HEAD_REF:-}" == release-please--* && "${HEAD_REPO:-}" == "${REPO:-}" ]]; then
  mode=full reason="release-please pull request"
elif [[ "${ALWAYS_FULL:-}" != "false" ]]; then
  mode=full reason="a path in .github/full-ci-paths.yml changed"
elif [[ "${CODE:-}" != "true" ]]; then
  # Docs only: the stubs post the checks, so there is nothing to defer.
  mode=full reason="docs-only change"
fi

code="${CODE:-true}" go="${GO:-true}" web="${WEB:-true}"
# A full run on a pull request that changes code runs both tiers.
if [[ "$mode" == "full" && "${EVENT_NAME:-}" == "pull_request" && "$code" == "true" ]]; then
  go=true web=true
fi

heavy() { if [[ "$mode" == "full" && "$1" == "true" ]]; then echo true; else echo false; fi; }

echo "mode=$mode ($reason)"
{
  echo "mode=$mode"
  echo "go=$go"
  echo "web=$web"
  echo "heavy_code=$(heavy "$code")"
  echo "heavy_go=$(heavy "$go")"
  echo "heavy_web=$(heavy "$web")"
} >>"${GITHUB_OUTPUT:?}"
if [[ -n "${GITHUB_STEP_SUMMARY:-}" ]]; then
  echo "### CI mode: \`$mode\` ($reason)" >>"$GITHUB_STEP_SUMMARY"
fi
