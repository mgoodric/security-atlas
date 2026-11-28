#!/usr/bin/env bash
#
# release-notes-overflow.sh — #3114. Publish a release whose notes are too
# long for GitHub before release-please tries to.
#
# GitHub rejects a release body over 125,000 characters. release-please has
# no option to cap the notes it sends (checked against release-please
# v17.11.2: src/github-api.ts createRelease passes `release.notes` verbatim,
# and schemas/config.json has no size key). v2.0.0's notes were 142,349
# bytes; the create call failed, the PR stayed `autorelease: pending`, and
# GoReleaser published the release under GITHUB_TOKEN instead.
#
# release-please.yml runs this BEFORE release-please. For each merged
# release PR still labelled `autorelease: pending` whose CHANGELOG.md section
# is over the limit, it:
#   1. creates the release (tag at the merge commit) with the section cut at
#      a line boundary and a link to the full CHANGELOG.md at the tag, unless
#      a release for the tag already exists;
#   2. moves the PR from `autorelease: pending` to `autorelease: tagged`, the
#      labels release-please itself sets after a release.
# release-please then finds no pending PR and does not call the API. Under
# the limit, this script does nothing and release-please releases as usual.
#
# Usage:
#   release-notes-overflow.sh run                    # needs GH_TOKEN, GITHUB_REPOSITORY
#   release-notes-overflow.sh truncate <limit> <url> # stdin -> stdout
#   release-notes-overflow.sh section <version>      # CHANGELOG on stdin -> section
#
# DRY_RUN=1 prints the writes (release create, label edit, comment) instead
# of making them. RELEASE_NOTES_LIMIT overrides the limit (default 125000).
#
# Lengths are counted in bytes (LC_ALL=C). A byte count is never smaller than
# GitHub's character count, so a body under the byte limit is under the
# character limit too.

set -euo pipefail
export LC_ALL=C

LIMIT="${RELEASE_NOTES_LIMIT:-125000}"
PENDING_LABEL="autorelease: pending"
TAGGED_LABEL="autorelease: tagged"

# section <version>: print CHANGELOG.md's `## [<version>]` section, header
# included, up to the next `## ` heading. This is the text release-please
# writes to CHANGELOG.md and sends as the release body. It reads to the end
# of its input rather than exiting at the next heading, so the writer in
# `gh api ... | section` never dies of SIGPIPE under pipefail.
section() {
  local version="$1"
  awk -v hdr="## [${version}]" '
    done { next }
    index($0, hdr) == 1 { on = 1; print; next }
    on && /^## / { done = 1; next }
    on { print }
  '
}

# truncate <limit> <full_url>: copy stdin to stdout unchanged if it fits in
# <limit> bytes; otherwise keep whole lines while they fit and end with a
# note pointing at <full_url>. The result is always <= <limit> bytes.
truncate_notes() {
  local limit="$1" url="$2" body
  body="$(cat; printf x)"
  body="${body%x}"
  if [ "${#body}" -le "$limit" ]; then
    printf '%s' "$body"
    return 0
  fi
  local note
  note="$(printf '\n\n---\n\nThese notes are cut to fit GitHub'"'"'s %s-character release limit. The full list is in [CHANGELOG.md](%s).\n' "$limit" "$url")"
  local budget=$((limit - ${#note}))
  if [ "$budget" -lt 0 ]; then
    echo "release-notes-overflow: limit $limit is smaller than the truncation note" >&2
    return 2
  fi
  local out="" line
  while IFS= read -r line || [ -n "$line" ]; do
    if [ $(( ${#out} + ${#line} + 1 )) -gt "$budget" ]; then
      break
    fi
    out+="$line"$'\n'
  done <<<"$body"
  printf '%s%s' "$out" "$note"
}

write() {
  if [ "${DRY_RUN:-0}" = "1" ]; then
    printf 'DRY_RUN:'
    printf ' %q' "$@"
    printf '\n'
  else
    "$@"
  fi
}

run() {
  : "${GITHUB_REPOSITORY:?GITHUB_REPOSITORY is required}"
  local repo="$GITHUB_REPOSITORY" prs
  prs="$(gh pr list --repo "$repo" --state merged --base main \
    --label "$PENDING_LABEL" --json number,mergeCommit \
    --jq '.[] | "\(.number) \(.mergeCommit.oid)"')"
  if [ -z "$prs" ]; then
    echo "release-notes-overflow: no merged release PR is pending"
    return 0
  fi

  tmp="$(mktemp -d)"
  trap 'rm -rf "$tmp"' EXIT

  local number sha version tag notes_len
  while read -r number sha; do
    [ -n "$number" ] || continue
    version="$(gh api -H 'Accept: application/vnd.github.raw' \
      "repos/$repo/contents/.release-please-manifest.json?ref=$sha" | jq -r '."."')"
    if [ -z "$version" ] || [ "$version" = "null" ]; then
      echo "release-notes-overflow: #$number: no version in .release-please-manifest.json at $sha" >&2
      return 1
    fi
    tag="v$version"
    gh api -H 'Accept: application/vnd.github.raw' \
      "repos/$repo/contents/CHANGELOG.md?ref=$sha" | section "$version" >"$tmp/notes.md"
    if [ ! -s "$tmp/notes.md" ]; then
      echo "release-notes-overflow: #$number: CHANGELOG.md at $sha has no [$version] section" >&2
      return 1
    fi
    notes_len="$(wc -c <"$tmp/notes.md" | tr -d ' ')"
    if [ "$notes_len" -le "$LIMIT" ]; then
      echo "release-notes-overflow: #$number $tag: notes are $notes_len bytes, within $LIMIT; release-please releases it"
      continue
    fi

    echo "::warning::release-notes-overflow: #$number $tag notes are $notes_len bytes, over GitHub's $LIMIT limit; publishing them cut, with a link to CHANGELOG.md"
    if gh release view "$tag" --repo "$repo" >/dev/null 2>&1; then
      echo "release-notes-overflow: release $tag already exists; leaving it as is"
    else
      truncate_notes "$LIMIT" "https://github.com/$repo/blob/$tag/CHANGELOG.md" \
        <"$tmp/notes.md" >"$tmp/body.md"
      write gh release create "$tag" --repo "$repo" --target "$sha" \
        --title "$tag" --notes-file "$tmp/body.md"
    fi
    write gh pr edit "$number" --repo "$repo" \
      --remove-label "$PENDING_LABEL" --add-label "$TAGGED_LABEL"
    write gh pr comment "$number" --repo "$repo" --body \
      "Released [$tag](https://github.com/$repo/releases/tag/$tag). Its notes were $notes_len bytes, over GitHub's $LIMIT-character limit, so the release carries them cut, with a link to the full CHANGELOG.md (#3114)."
  done <<<"$prs"
}

case "${1:-}" in
  run) run ;;
  truncate) truncate_notes "${2:?limit}" "${3:?url}" ;;
  section) section "${2:?version}" ;;
  *)
    echo "usage: $0 run | truncate <limit> <url> | section <version>" >&2
    exit 2
    ;;
esac
