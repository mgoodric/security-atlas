#!/usr/bin/env bash
#
# require-full-run.sh — #3380
#
# Refuse a release unless ci.yml has a green FULL run on the tag's commit.
# release.yml and container-publish.yml (on a tag) run it before publishing.
#
# A full run is a `schedule` or `workflow_dispatch` run of ci.yml: those
# resolve every tier to true. A push or pull request run can be green with
# tiers skipped, so it does not count. docs/ci/NIGHTLY.md.
#
# Env: REPO, TAG, GH_TOKEN; GITHUB_RUN_ID names the run to re-run.
# Exit: 0 found; 1 refused (also when GitHub cannot be asked).
# Self-test: bash scripts/require-full-run_test.sh

set -euo pipefail

: "${REPO:?}" "${TAG:?}"

# commits/ dereferences an annotated tag to its commit.
sha="$(gh api "repos/$REPO/commits/refs/tags/$TAG" --jq .sha)"
[[ -n "$sha" ]] || {
  echo "::error::release refused: cannot resolve tag $TAG to a commit"
  exit 1
}

found="$(gh api --paginate "repos/$REPO/actions/workflows/ci.yml/runs?head_sha=$sha&per_page=100" \
  --jq ".workflow_runs[] | select(.head_sha == \"$sha\" and .conclusion == \"success\" and (.event == \"schedule\" or .event == \"workflow_dispatch\")) | .html_url")"

if [[ -n "$found" ]]; then
  echo "green full run on $sha ($TAG): $(head -n1 <<<"$found")"
  exit 0
fi

refusal="$(
  cat <<REFUSAL
No green full CI run on $sha, the commit tagged $TAG. Nothing was published by this job.

1. Start the full run for that commit:
     gh workflow run ci.yml --repo $REPO --ref $TAG
2. Wait for it to finish:
     gh run list --repo $REPO --workflow ci.yml --commit $sha --event workflow_dispatch
     gh run watch --repo $REPO <run id> --exit-status
3. When it is green, re-run this refused run:
     gh run rerun ${GITHUB_RUN_ID:-<run id>} --repo $REPO --failed
REFUSAL
)"
echo "::error::release refused: no green full CI run on $sha ($TAG)"
echo "$refusal"
if [[ -n "${GITHUB_STEP_SUMMARY:-}" ]]; then
  # shellcheck disable=SC2016 # literal code fence
  printf '## Release refused\n\n```\n%s\n```\n' "$refusal" >>"$GITHUB_STEP_SUMMARY"
fi
exit 1
