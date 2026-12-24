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
#   1. creates the release (tag at the merge commit) with the short form
#      below, unless a release for the tag already exists;
#   2. moves the PR from `autorelease: pending` to `autorelease: tagged`, the
#      labels release-please itself sets after a release.
# release-please then finds no pending PR and does not call the API. Under
# the limit, this script does nothing and release-please releases as usual.
#
# The short form (#3468), made of whole entries only:
#   - the complete `BREAKING CHANGES` section;
#   - every other entry marked breaking: `Breaking` or `BREAKING` in it, or
#     `!:` in its bold title;
#   - as many entries with an upgrade note (`Upgrade note:`) as fit;
#   - as many more entries as fit, `Security` first, then document order;
#   - how many were left out per heading, and how many of those had an
#     upgrade note;
#   - a link to the full CHANGELOG.md at the tag.
# An entry starts with `- ` or `* ` at the start of a line and runs to the
# next one or the next `### ` heading. If the first two of these do not fit, the script
# fails before it writes anything: no release and no tag are created, and the
# job stops before release-please, so the PR stays `autorelease: pending`.
#
# Usage:
#   release-notes-overflow.sh run                    # needs GH_TOKEN, GITHUB_REPOSITORY
#   release-notes-overflow.sh truncate <limit> <url> # stdin -> stdout
#   release-notes-overflow.sh section <version>      # CHANGELOG on stdin -> section
#
# DRY_RUN=1 prints the writes (release create, label edit, comment) instead
# of making them. RELEASE_NOTES_LIMIT overrides the limit (default 124000).
#
# Length is counted in characters, with one outside the Basic Multilingual
# Plane (most emoji) counted twice, so the count is never below either the
# code points or the UTF-16 units. GitHub's error says "maximum is 125000
# characters" (#3114); how it counts them is NOT verified, hence the default
# limit 1,000 under it. That margin does not cover GitHub counting bytes,
# which this script did before #3468: a section with much non-ASCII text could
# then be rejected.

set -euo pipefail
export LC_ALL=C

LIMIT="${RELEASE_NOTES_LIMIT:-124000}"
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

# count: the length of stdin in the characters described above. LC_ALL=C
# makes every tool work on bytes: drop UTF-8 continuation bytes, and count
# each four-byte lead byte a second time.
count() {
  local body chars wide
  body="$(cat; printf x)"
  body="${body%x}"
  chars="$(printf '%s' "$body" | tr -d '\200-\277' | wc -c)"
  wide="$(printf '%s' "$body" | tr -cd '\360-\367' | wc -c)"
  echo $((chars + wide))
}

# The short form of a section, on stdin. Needs -v limit and -v url. Exits 3,
# printing the length, if what may not be left out does not fit.
# shellcheck disable=SC2016 # awk's variables, not the shell's
SHORTEN_AWK='
function units(s,    t, wide) {
  t = s
  gsub(/[\200-\277]/, "", t)
  wide = gsub(/[\360-\367]/, "&", s)
  return length(t) + wide
}
function close_entry(    t, title) {
  if (!open) return
  open = 0
  t = text[n]
  title = ""
  if (match(t, /^[-*] \*\*[^*]*/)) title = substr(t, RSTART, RLENGTH)
  must[n] = (t ~ /BREAKING|Breaking/ || index(title, "!:") > 0)
  note[n] = (t ~ /[Uu]pgrade [Nn]otes?(\*\*)?(:| for | \()/)
}
function group(h) {
  if (!(h in seen)) { seen[h] = 1; order[++groups] = h }
}
function label(h) { return h == "" ? "Other" : substr(h, 5) }
function footer(counts, notes,    out, i, h, listed) {
  out = "\n---\n\nThese notes are cut to fit GitHub" q "s release limit."
  out = out " The full list is in [CHANGELOG.md](" url ").\n"
  for (i = 1; i <= groups; i++) {
    h = order[i]
    if (counts[h] > 0) {
      if (!listed++) out = out "\nLeft out of these notes:\n\n"
      out = out "- " label(h) ": " counts[h] "\n"
    }
  }
  if (notes > 0) out = out "\nEntries with an upgrade note among those left out: " notes "\n"
  return out
}
# What entry i adds to the length, with the heading its group still needs.
function cost(i,    h, c) {
  h = of[i]
  c = units(text[i]) + 2
  if (!(h in opened) && h != "") c += units(h) + 3
  return c
}
function take(i) {
  used += cost(i)
  opened[of[i]] = 1
  keep[i] = 1
}
BEGIN { q = sprintf("%c", 39) }
/^## / { close_entry(); in_breaking = 0; next }
/^### / {
  close_entry()
  head = $0
  blank = 0
  in_breaking = (head ~ /BREAKING CHANGES/)
  if (in_breaking) {
    breaking = breaking (breaking == "" ? "" : "\n") head "\n\n"
    gap = 0
  }
  next
}
/^[ \t\r]*$/ { blank++; next }
in_breaking {
  # Copied as it is, so that nothing in the section can be left out.
  if (gap) while (blank-- > 0) breaking = breaking "\n"
  breaking = breaking $0 "\n"
  gap = 1
  blank = 0
  next
}
{
  if (!open || /^[-*] /) {
    close_entry()
    open = 1
    of[++n] = head
    group(head)
    text[n] = $0
  } else {
    while (blank-- > 0) text[n] = text[n] "\n"
    text[n] = text[n] "\n" $0
  }
  blank = 0
}
END {
  close_entry()
  # Security first, the rest in the order they appear.
  m = 0
  for (i = 1; i <= groups; i++) if (order[i] == "### Security") sorted[++m] = order[i]
  for (i = 1; i <= groups; i++) if (order[i] != "### Security") sorted[++m] = order[i]
  for (i = 1; i <= groups; i++) order[i] = sorted[i]

  # Room for the closing note is set aside as if every optional entry were
  # left out.
  for (i = 1; i <= n; i++) if (!must[i]) { total[of[i]]++; notes += note[i] }
  used = units(breaking) + units(footer(total, notes))
  for (i = 1; i <= n; i++) if (must[i]) take(i)
  if (used > limit) { print used; exit 3 }
  # Entries with an upgrade note next, then the rest.
  for (g = 1; g <= groups; g++)
    for (i = 1; i <= n; i++)
      if (of[i] == order[g] && note[i] && !keep[i] && used + cost(i) <= limit) take(i)
  for (g = 1; g <= groups; g++)
    for (i = 1; i <= n; i++)
      if (of[i] == order[g] && !keep[i] && used + cost(i) <= limit) take(i)

  printf "%s", breaking
  sep = breaking == "" ? "" : "\n"
  for (g = 1; g <= groups; g++) {
    h = order[g]
    first = 1
    for (i = 1; i <= n; i++) {
      if (of[i] != h) continue
      if (!keep[i]) { left[h]++; left_notes += note[i]; continue }
      printf "%s", sep
      if (first && h != "") printf "%s\n\n", h
      first = 0
      printf "%s\n", text[i]
      sep = "\n"
    }
  }
  printf "%s", footer(left, left_notes)
}
'

# truncate <limit> <full_url>: copy stdin to stdout unchanged if it fits in
# <limit> characters; otherwise write the short form. Returns non-zero, with
# nothing on stdout, if it cannot be made to fit.
truncate_notes() {
  local limit="$1" url="$2" body out rc=0 len
  body="$(cat; printf x)"
  body="${body%x}"
  if [ -z "$body" ]; then
    echo "release-notes-overflow: no notes on stdin; is the version right?" >&2
    return 1
  fi
  len="$(printf '%s' "$body" | count)"
  if [ "$len" -le "$limit" ]; then
    printf '%s' "$body"
    return 0
  fi
  out="$(printf '%s' "$body" | awk -v limit="$limit" -v url="$url" "$SHORTEN_AWK")" || rc=$?
  if [ "$rc" -eq 3 ]; then
    echo "::error::release-notes-overflow: the BREAKING CHANGES section, the entries marked breaking and the closing note are $out characters, over the limit of $limit. They are never cut, so no release was created. See changelog.d/README.md." >&2
    return 1
  fi
  if [ "$rc" -ne 0 ]; then
    echo "release-notes-overflow: awk failed ($rc); nothing written" >&2
    return 1
  fi
  len="$(printf '%s\n' "$out" | count)"
  if [ -z "$out" ] || [ "$len" -gt "$limit" ]; then
    echo "release-notes-overflow: the short form is $len characters, limit $limit; nothing written" >&2
    return 1
  fi
  printf '%s\n' "$out"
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
    notes_len="$(count <"$tmp/notes.md")"
    if [ "$notes_len" -le "$LIMIT" ]; then
      echo "release-notes-overflow: #$number $tag: notes are $notes_len characters, within $LIMIT; release-please releases it"
      continue
    fi

    echo "::warning::release-notes-overflow: #$number $tag notes are $notes_len characters, over the limit of $LIMIT; publishing the short form, with a link to CHANGELOG.md"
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
      "Released [$tag](https://github.com/$repo/releases/tag/$tag). Its notes were $notes_len characters, over the limit of $LIMIT, so the release carries the breaking changes and as many whole entries as fit, with a link to the full CHANGELOG.md (#3114, #3468)."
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
