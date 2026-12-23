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
# Env: REPO, TAG, GITHUB_SHA, GH_TOKEN; GITHUB_RUN_ID names the run to re-run.
# Exit: 0 found; 1 refused (also when GitHub cannot be asked).
# Self-test: bash scripts/require-full-run_test.sh

set -euo pipefail

: "${REPO:?}" "${TAG:?}" "${GITHUB_SHA:?}"

# commits/ dereferences an annotated tag to its commit.
sha="$(gh api "repos/$REPO/commits/refs/tags/$TAG" --jq .sha)"
[[ -n "$sha" ]] || {
  echo "::error::release refused: cannot resolve tag $TAG to a commit"
  exit 1
}

# A moved tag: the run on the tag's commit says nothing about what this job
# builds.
if [[ "$sha" != "$GITHUB_SHA" ]]; then
  echo "::error::release refused: tag $TAG points at $sha, but this run builds $GITHUB_SHA"
  exit 1
fi

# One "<finished at> <conclusion> <url>" line per finished full run. The newest
# one decides, so a later red run overrides an earlier green one.
runs="$(gh api --paginate "repos/$REPO/actions/workflows/ci.yml/runs?head_sha=$sha&per_page=100" \
  --jq ".workflow_runs[] | select(.head_sha == \"$sha\" and .status == \"completed\" and (.event == \"schedule\" or .event == \"workflow_dispatch\")) | \"\(.updated_at) \(.conclusion) \(.html_url)\"")"
read -r _ conclusion url <<<"$(sort <<<"$runs" | tail -n1)"

if [[ "$conclusion" == "success" ]]; then
  echo "green full run on $sha ($TAG): $url"
  exit 0
fi

if [[ -n "$conclusion" ]]; then
  state="The newest finished full run is $conclusion: $url"
else
  state="No full run has finished on it."
fi

refusal="$(
  cat <<REFUSAL
No green full CI run on $sha, the commit tagged $TAG. Nothing was published by this job.
$state

1. The release $TAG has no binaries yet and may be marked latest, which breaks
   the install script. Point latest back at the previous release:
     gh release list --repo $REPO --limit 5
     gh release edit <previous tag> --latest --repo $REPO
2. Start the full run for that commit:
     gh workflow run ci.yml --repo $REPO --ref $TAG
3. Wait for it to finish:
     gh run list --repo $REPO --workflow ci.yml --commit $sha --event workflow_dispatch
     gh run watch --repo $REPO <run id> --exit-status
4. When it is green, re-run this refused run, and once that succeeds mark $TAG latest:
     gh run rerun ${GITHUB_RUN_ID:-<run id>} --repo $REPO --failed
     gh release edit $TAG --latest --repo $REPO

If the full run is red:
- a flake: re-run its failed jobs (gh run rerun <full run id> --repo $REPO --failed).
- a real failure: do not move or re-create the tag. Fix it on main and cut the
  next patch release. Leave latest on the previous release meanwhile.
REFUSAL
)"
echo "::error::release refused: no green full CI run on $sha ($TAG)"
echo "$refusal"
if [[ -n "${GITHUB_STEP_SUMMARY:-}" ]]; then
  # shellcheck disable=SC2016 # literal code fence
  printf '## Release refused\n\n```\n%s\n```\n' "$refusal" >>"$GITHUB_STEP_SUMMARY"
fi
exit 1
