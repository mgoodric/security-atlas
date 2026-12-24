#!/usr/bin/env bash
#
# release-latest.sh — #3397
#
# The steps of release.yml that keep a release out of `latest` until its files
# are there.
#
#   hold     mark the release for the tag a prerelease, before anything runs
#   images   start container-publish.yml on the tag and wait for it
#   promote  after binaries and images are published: normal release, latest
#
# Every step is safe to run again. GoReleaser keeps the prerelease mark
# (`release.prerelease` in .goreleaser.yaml), so only `promote` removes it.
#
# Env: REPO, TAG, GH_TOKEN; `images` also GITHUB_SHA.
#   WAIT_SECONDS  `images` gives up after this long (default 9000)
#   POLL_SECONDS  default 30
# Exit: 0 done; 1 failed. `hold` writes done=true|false to $GITHUB_OUTPUT.
# Self-test: bash scripts/release-latest_test.sh

set -euo pipefail

: "${REPO:?}" "${TAG:?}"
WAIT_SECONDS="${WAIT_SECONDS:-9000}"
POLL_SECONDS="${POLL_SECONDS:-30}"
MAX_ERRORS=10

fail() {
  echo "::error::$1"
  if [[ -n "${GITHUB_STEP_SUMMARY:-}" ]]; then
    printf '## Release %s not finished\n\n%s\n' "$TAG" "$1" >>"$GITHUB_STEP_SUMMARY"
  fi
  exit 1
}

# One "<tag> <draft> <prerelease> <signed checksums attached>" line per release.
releases() {
  gh api --paginate "repos/$REPO/releases?per_page=100" \
    --jq '.[] | "\(.tag_name) \(.draft) \(.prerelease) \([.assets[].name] | any(endswith("_checksums.txt.sigstore.json")))"'
}

# The highest vX.Y.Z full release other than $TAG, from a releases() listing.
highest_other() {
  awk -v tag="$TAG" '$1 != tag && $2 == "false" && $3 == "false" && $1 ~ /^v[0-9]+\.[0-9]+\.[0-9]+$/ { print $1 }' <<<"$1" |
    sort -V | tail -n1
}

# Prints the tag of the latest release.
latest_tag() {
  gh api "repos/$REPO/releases/latest" --jq .tag_name
}

hold() {
  local list draft="" pre="" signed="" prev now
  list="$(releases)" || fail "Cannot list the releases. $TAG may be marked latest with no binaries: gh release edit <previous tag> --latest --repo $REPO"
  read -r _ draft pre signed <<<"$(awk -v tag="$TAG" '$1 == tag' <<<"$list")"

  if [[ -z "$draft" ]]; then
    # A tag pushed by hand. GoReleaser creates the release as a prerelease.
    echo "no release for $TAG yet; nothing to hold"
    echo "done=false" >>"${GITHUB_OUTPUT:-/dev/null}"
    return
  fi
  if [[ "$draft" == "false" && "$pre" == "false" && "$signed" == "true" ]]; then
    # "Re-run all jobs" on a finished release must not take it out of latest.
    echo "::notice::$TAG is already published in full; the other jobs are skipped"
    echo "done=true" >>"${GITHUB_OUTPUT:-/dev/null}"
    return
  fi

  gh release edit "$TAG" --repo "$REPO" --prerelease ||
    fail "Cannot mark $TAG a prerelease. It may be marked latest with no binaries: gh release edit <previous tag> --latest --repo $REPO"

  local unread="Cannot read which release is latest; nothing was published. gh run rerun ${GITHUB_RUN_ID:-<run id>} --repo $REPO --failed"
  now="$(latest_tag)" || fail "$unread"
  if [[ "$now" == "$TAG" ]]; then
    prev="$(highest_other "$list")"
    [[ -n "$prev" ]] || fail "$TAG is still latest and there is no earlier release to point latest at."
    gh release edit "$prev" --repo "$REPO" --latest || fail "Cannot point latest back at $prev."
    now="$(latest_tag)" || fail "$unread"
    [[ "$now" != "$TAG" ]] || fail "$TAG is still latest after pointing latest at $prev."
  fi
  echo "$TAG is a prerelease; latest is $now"
  echo "done=false" >>"${GITHUB_OUTPUT:-/dev/null}"
}

# "<id> <status> <conclusion>" of the newest dispatched image run on this tag.
image_run() {
  local runs
  runs="$(gh api --paginate "repos/$REPO/actions/workflows/container-publish.yml/runs?head_sha=$GITHUB_SHA&event=workflow_dispatch&per_page=100" \
    --jq ".workflow_runs[] | select(.head_branch == \"$TAG\") | \"\(.id) \(.status) \(.conclusion // \"-\")\"")" || return 1
  sort -n <<<"$runs" | tail -n1
}

images() {
  : "${GITHUB_SHA:?}"
  local found id="" status="" conclusion="" before=0 errors=0 url
  local deadline=$((SECONDS + WAIT_SECONDS))
  local again="Latest stays on the previous release. Once it is fixed: gh run rerun ${GITHUB_RUN_ID:-<run id>} --repo $REPO --failed"

  found="$(image_run)" || fail "Cannot list the image runs. $again"
  read -r id status conclusion <<<"$found"
  # A run that is going or green is this release's: a second attempt at this
  # job reuses it. Otherwise start one and wait for an id newer than any seen.
  if [[ -z "$id" || ("$status" == "completed" && "$conclusion" != "success") ]]; then
    before="${id:-0}"
    id=""
    gh workflow run container-publish.yml --repo "$REPO" --ref "$TAG" ||
      fail "Cannot start container-publish.yml on $TAG. $again"
  fi

  while :; do
    if found="$(image_run)"; then
      errors=0
      read -r id status conclusion <<<"$found"
      if [[ -n "$id" ]] && ((id > before)); then
        url="https://github.com/$REPO/actions/runs/$id"
        if [[ "$status" == "completed" ]]; then
          [[ "$conclusion" == "success" ]] || fail "The image run is $conclusion: $url. $again"
          echo "images published and signed: $url"
          return
        fi
        echo "waiting for $url"
      else
        echo "waiting for the image run to appear"
      fi
    else
      errors=$((errors + 1))
      ((errors < MAX_ERRORS)) || fail "Cannot ask about the image run. $again"
    fi
    ((SECONDS < deadline)) || fail "No green image run after ${WAIT_SECONDS}s. $again"
    sleep "$POLL_SECONDS"
  done
}

promote() {
  local list other now
  local again="gh run rerun ${GITHUB_RUN_ID:-<run id>} --repo $REPO --failed"
  if [[ "$TAG" == *-* ]]; then
    echo "$TAG has a version suffix; it stays a prerelease"
    return
  fi
  list="$(releases)" || fail "Cannot list the releases; $TAG stays a prerelease. $again"
  other="$(highest_other "$list")"
  # A late re-run of an older tag must not take latest from a newer release.
  if [[ -n "$other" && "$(printf '%s\n%s\n' "$TAG" "$other" | sort -V | tail -n1)" != "$TAG" ]]; then
    gh release edit "$TAG" --repo "$REPO" --prerelease=false --latest=false ||
      fail "Cannot make $TAG a normal release. $again"
    echo "$TAG is a normal release; latest stays on the newer $other"
    return
  fi
  gh release edit "$TAG" --repo "$REPO" --prerelease=false --latest ||
    fail "Cannot make $TAG latest. $again"
  now="$(latest_tag || true)"
  [[ "$now" == "$TAG" ]] || fail "$TAG was marked latest but latest reads '${now}'. Check: gh release list --repo $REPO"
  echo "$TAG is published and latest"
}

case "${1:-}" in
hold) hold ;;
images) images ;;
promote) promote ;;
*)
  echo "usage: $0 hold|images|promote" >&2
  exit 2
  ;;
esac
