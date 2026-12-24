#!/usr/bin/env bash
#
# require-full-run.sh — #3380, #3397
#
# Refuse a release unless ci.yml has a green FULL run on the tag's commit.
# release.yml and container-publish.yml (on a tag) run it before publishing.
#
# A full run is a `schedule` or `workflow_dispatch` run of ci.yml: those
# resolve every tier to true. A push or pull request run can be green with
# tiers skipped, so it does not count. The run that started last decides,
# finished or not, so an older green run never beats a newer one that is red or
# still going. docs/ci/NIGHTLY.md.
#
# Env: REPO, TAG, GITHUB_SHA, GH_TOKEN; GITHUB_RUN_ID names the run to re-run.
#   WAIT=1        wait for an unfinished run instead of refusing
#   START=1       with WAIT=1: start a full run if there is none
#                 (needs actions: write)
#   WAIT_SECONDS  give up after this long (default 6000). Keep it under the
#                 job's timeout-minutes, so the instructions get printed.
#   POLL_SECONDS  default 60
# Exit: 0 found; 1 refused (also when GitHub cannot be asked).
# Self-test: bash scripts/require-full-run_test.sh

set -euo pipefail

: "${REPO:?}" "${TAG:?}" "${GITHUB_SHA:?}"
WAIT="${WAIT:-}"
START="${START:-}"
WAIT_SECONDS="${WAIT_SECONDS:-6000}"
POLL_SECONDS="${POLL_SECONDS:-60}"
# Failed calls in a row before a waiting run gives up.
MAX_ERRORS=10

refuse() { # <state>
  local refusal
  refusal="$(
    cat <<REFUSAL
No green full CI run on ${sha:-$GITHUB_SHA}, the commit tagged $TAG. Nothing was published by this job.
$1

release.yml marks a release latest only after it has published, so latest
stays on the previous release and $TAG stays a prerelease.

If the full run has not finished, or never started:
  gh workflow run ci.yml --repo $REPO --ref $TAG    # only if there is none
  gh run watch --repo $REPO <full run id> --exit-status
  gh run rerun ${GITHUB_RUN_ID:-<run id>} --repo $REPO --failed

If the full run is red:
- a flake: re-run its failed jobs, then those of this run, which waits for them.
    gh run rerun <full run id> --repo $REPO --failed
    gh run rerun ${GITHUB_RUN_ID:-<run id>} --repo $REPO --failed
- a real failure: do not move or re-create the tag. Fix it on main and cut the
  next patch release. $TAG stays a prerelease.
REFUSAL
  )"
  echo "::error::release refused: no green full CI run on ${sha:-$GITHUB_SHA} ($TAG)"
  echo "$refusal"
  if [[ -n "${GITHUB_STEP_SUMMARY:-}" ]]; then
    # shellcheck disable=SC2016 # literal code fence
    printf '## Release refused\n\n```\n%s\n```\n' "$refusal" >>"$GITHUB_STEP_SUMMARY"
  fi
  exit 1
}

# Sets sha and runs: one "<started at> <status> <conclusion> <url>" line per
# full run. Returns 1 when GitHub cannot be asked.
ask() {
  # commits/ dereferences an annotated tag to its commit.
  sha="$(gh api "repos/$REPO/commits/refs/tags/$TAG" --jq .sha)" || return 1
  [[ -n "$sha" ]] || return 1
  runs="$(gh api --paginate "repos/$REPO/actions/workflows/ci.yml/runs?head_sha=$sha&per_page=100" \
    --jq ".workflow_runs[] | select(.head_sha == \"$sha\" and (.event == \"schedule\" or .event == \"workflow_dispatch\")) | \"\(.run_started_at) \(.status) \(.conclusion // \"-\") \(.html_url)\"")" || return 1
}

sha=""
runs=""
started=""
errors=0
deadline=$((SECONDS + WAIT_SECONDS))

while :; do
  if ask; then
    errors=0
    # A moved tag: the run on the tag's commit says nothing about what this job
    # builds.
    if [[ "$sha" != "$GITHUB_SHA" ]]; then
      echo "::error::release refused: tag $TAG points at $sha, but this run builds $GITHUB_SHA"
      exit 1
    fi

    status="" conclusion="" url=""
    read -r _ status conclusion url <<<"$(sort <<<"$runs" | tail -n1)"

    if [[ "$status" == "completed" ]]; then
      if [[ "$conclusion" == "success" ]]; then
        echo "green full run on $sha ($TAG): $url"
        exit 0
      fi
      refuse "The newest full run is $conclusion: $url"
    elif [[ -n "$status" ]]; then
      [[ -n "$WAIT" ]] || refuse "The newest full run has not finished: $url"
      state="The newest full run has not finished: $url"
    else
      [[ -n "$WAIT" && -n "$START" ]] || refuse "There is no full run on it."
      if [[ -z "$started" ]]; then
        echo "no full run on $sha; starting one on $TAG"
        gh workflow run ci.yml --repo "$REPO" --ref "$TAG" ||
          refuse "Starting a full run failed."
        started=1
      fi
      state="A full run was started but has not appeared."
    fi
  else
    errors=$((errors + 1))
    state="GitHub could not be asked about the runs."
    if [[ -z "$WAIT" ]] || ((errors >= MAX_ERRORS)); then
      refuse "$state"
    fi
  fi

  ((SECONDS < deadline)) || refuse "Gave up after ${WAIT_SECONDS}s. $state"
  echo "waiting: $state"
  sleep "$POLL_SECONDS"
done
