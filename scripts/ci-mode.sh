#!/usr/bin/env bash
#
# ci-mode.sh — #3380
#
# Decide whether a ci.yml run is a `full` run or a `review` run, and set the
# tier outputs that follow from it. Only a full run posts `CI · merge-gate`,
# so only a full run can unblock a merge. docs/ci/FULL_CI.md.
#
# A run is a review run only for an ordinary pull request push that changes
# code. Anything unknown is a full run. On a pull request, a match in
# .github/full-ci-paths.yml or an unclear case also sets code, go and web to
# true, so that every job runs whatever the path filter said.
#
# Env: EVENT_NAME, ACTION, HAS_FULL_CI, PR_AUTHOR, HEAD_REF, HEAD_REPO, REPO,
#      CHANGED_FILES, BASE_REF, ALWAYS_FULL (paths-filter result), CODE, GO, WEB.
# Writes to $GITHUB_OUTPUT: mode, code, go, web, heavy_code, heavy_go, heavy_web.
# Self-test: bash scripts/ci-mode_test.sh

set -euo pipefail

# Why everything must run, or empty.
everything=""
if [[ "${EVENT_NAME:-}" == "pull_request" ]]; then
  # Cases where the path filters cannot be relied on.
  if [[ ! "${CHANGED_FILES:-}" =~ ^[0-9]+$ ]] || ((CHANGED_FILES >= 3000)); then
    everything="the changed files cannot all be listed"
  elif [[ "${BASE_REF:-}" != "main" && "${BASE_REF:-}" != "worktree-atlas-3380-m-base" ]]; then
    everything="the base branch is not main"
  elif [[ "${ALWAYS_FULL:-}" != "false" ]]; then
    everything="a path in .github/full-ci-paths.yml changed"
  fi
fi

mode=review
reason="pull request push; add the full-ci label for the full run"
if [[ "${EVENT_NAME:-}" != "pull_request" ]]; then
  mode=full reason="${EVENT_NAME:-unknown} event"
elif [[ -n "$everything" ]]; then
  mode=full reason="$everything"
elif [[ "${ACTION:-}" == "labeled" && "${HAS_FULL_CI:-}" == "true" ]]; then
  # Whichever label was added: this run replaces any earlier one on the head.
  # A push ignores the label, so it resets the gate.
  mode=full reason="a label event on a pull request labelled full-ci"
elif [[ "${PR_AUTHOR:-}" == "dependabot[bot]" ]]; then
  mode=full reason="Dependabot pull request"
elif [[ "${HEAD_REF:-}" == release-please--* && "${HEAD_REPO:-}" == "${REPO:-}" ]]; then
  mode=full reason="release-please pull request"
elif [[ "${CODE:-}" != "true" ]]; then
  # Docs only: the stubs post the checks, so there is nothing to defer.
  mode=full reason="docs-only change"
fi

code="${CODE:-true}" go="${GO:-true}" web="${WEB:-true}"
if [[ -n "$everything" ]]; then
  code=true go=true web=true
fi
# Playwright drives the Go binary, so a full run that tests Go tests web too.
if [[ "$mode" == "full" && "$go" == "true" ]]; then
  web=true
fi

heavy() { if [[ "$mode" == "full" && "$1" == "true" ]]; then echo true; else echo false; fi; }

if [[ -n "$everything" ]]; then
  reason="$reason; every job runs"
fi
echo "mode=$mode ($reason)"
{
  echo "mode=$mode"
  echo "code=$code"
  echo "go=$go"
  echo "web=$web"
  echo "heavy_code=$(heavy "$code")"
  echo "heavy_go=$(heavy "$go")"
  echo "heavy_web=$(heavy "$web")"
} >>"${GITHUB_OUTPUT:?}"
if [[ -n "${GITHUB_STEP_SUMMARY:-}" ]]; then
  echo "### CI mode: \`$mode\` ($reason)" >>"$GITHUB_STEP_SUMMARY"
fi
