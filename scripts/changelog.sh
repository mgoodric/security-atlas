#!/usr/bin/env bash
#
# changelog.sh — per-PR changelog fragments (#2357).
#
# Every PR with a user-visible change adds one file under changelog.d/
# instead of editing the top of CHANGELOG.md, so parallel PRs no longer
# conflict on it. The fragments are assembled into CHANGELOG.md at
# release time.
#
# A fragment is `changelog.d/<name>.<type>.md`:
#   <name>  the PR or issue number by convention (`2357`); any
#           [a-z0-9-] name is accepted (`2357-2`, `slice-279`).
#   <type>  one of the TYPES below; it picks the `### ` section.
#   body    one or more Markdown bullets, the first line starting `- `.
#
# Usage:
#   scripts/changelog.sh check            validate every fragment
#   scripts/changelog.sh render           print the assembled sections
#   scripts/changelog.sh assemble <ver>   write the sections under the
#                                         `## [<ver>]` heading of
#                                         CHANGELOG.md, delete fragments
#   scripts/changelog.sh require          CI gate: read a PR's changed
#                                         files on stdin, fail when a
#                                         user-visible PR adds no fragment
#
# `require` reads PR_LABELS (newline-separated), PR_AUTHOR and
# PR_HEAD_REF from the environment. A PR is exempt when it carries the
# `no-changelog` label, is opened by Dependabot, is a release-please PR,
# or changes only docs (*.md, docs/, docs-site/, Plans/). Each stdin
# line is `<status>\t<path>` with a GitHub PR-files status (added,
# modified, removed, renamed, ...); a bare `<path>` reads as modified.
# Only an added or modified fragment at the top of the directory counts.
#
# Env (for the self-test): CHANGELOG_DIR (default changelog.d),
# CHANGELOG_FILE (default CHANGELOG.md).
#
# Self-test: bash scripts/changelog_test.sh

set -euo pipefail
# A failure inside $(...) must abort too (bash >= 4.4; macOS /bin/bash is
# 3.2, so the explicit status checks below do not rely on it).
shopt -s inherit_errexit 2>/dev/null || true
# Byte order for sort and globbing, so output is the same on every host.
export LC_ALL=C

DIR="${CHANGELOG_DIR:-changelog.d}"
FILE="${CHANGELOG_FILE:-CHANGELOG.md}"

# Section order in the rendered changelog, and each type's heading.
TYPES="added changed deprecated removed fixed security performance documentation quality"
heading() {
  case "$1" in
    added) echo "Added" ;;
    changed) echo "Changed" ;;
    deprecated) echo "Deprecated" ;;
    removed) echo "Removed" ;;
    fixed) echo "Fixed" ;;
    security) echo "Security" ;;
    performance) echo "Performance" ;;
    documentation) echo "Documentation" ;;
    quality) echo "Quality" ;;
  esac
}

NAME_RE='^[a-z0-9][a-z0-9-]*\.(added|changed|deprecated|removed|fixed|security|performance|documentation|quality)\.md$'

# Fragment paths, excluding the directory's README.
fragments() {
  [[ -d "$DIR" ]] || return 0
  find "$DIR" -maxdepth 1 -type f ! -name README.md | sort
}

# Callers take the list with $(fragments), never `< <(fragments)`, which
# would lose a failing `find`.

cmd_check() {
  local bad=0 f base first list
  list="$(fragments)" || return 1
  while IFS= read -r f; do
    [[ -n "$f" ]] || continue
    base="$(basename "$f")"
    if [[ ! "$base" =~ $NAME_RE ]]; then
      echo "changelog: $f: name must be <name>.<type>.md, type one of: $TYPES" >&2
      bad=1
      continue
    fi
    first="$(grep -m1 -v '^[[:space:]]*$' "$f" || true)"
    if [[ "$first" != "- "* ]]; then
      echo "changelog: $f: must start with a Markdown bullet ('- ')" >&2
      bad=1
    fi
    # A `## ` line would end the release section early; a `### ` line would
    # start a section, splitting the entry when release notes are shortened.
    if grep -Eq '^###? ' "$f"; then
      echo "changelog: $f: no line may start with '## ' or '### '" >&2
      bad=1
    fi
  done <<<"$list"
  return "$bad"
}

# Fragments of one type, newest first: a leading number sorts
# descending, names without one sort after, alphabetically.
of_type() {
  local type="$1" f base name num list
  list="$(fragments)" || return 1
  while IFS= read -r f; do
    [[ -n "$f" ]] || continue
    base="$(basename "$f")"
    [[ "$base" == *".$type.md" ]] || continue
    name="${base%".$type.md"}"
    num="$(sed -n 's/^\([0-9][0-9]*\).*/\1/p' <<<"$name")"
    printf '%s\t%s\t%s\n' "${num:-0}" "$name" "$f"
  done <<<"$list" | sort -t "$(printf '\t')" -k1,1nr -k2,2 | cut -f3
}

# Every fragment render would print, in render order.
rendered_files() {
  local type
  for type in $TYPES; do
    of_type "$type" || return 1
  done
}

# Strip trailing blank lines so entries are separated by exactly one.
entry() {
  sed -e :a -e '/^\n*$/{$d;N;ba' -e '}' "$1"
}

# Print the sections for the fragment paths in $1, which are in render order,
# leaving out the newline-terminated paths in SKIP. errexit is off in here
# when the caller tests the status, so every write is checked: a fragment
# that failed to render must not be deleted.
render_files() {
  local list="$1" type f first=1 titled
  for type in $TYPES; do
    titled=0
    while IFS= read -r f; do
      [[ "$f" == *".$type.md" ]] || continue
      [[ $'\n'"${SKIP:-}" != *$'\n'"$f"$'\n'* ]] || continue
      if [[ $titled -eq 0 ]]; then
        [[ $first -eq 1 ]] || echo || return 1
        printf '### %s\n' "$(heading "$type")" || return 1
        first=0
        titled=1
      fi
      echo || return 1
      entry "$f" || return 1
    done <<<"$list"
  done
}

cmd_render() {
  cmd_check || return 1
  local files
  files="$(rendered_files)" || return 1
  render_files "$files"
}

# The text under the first heading line that starts with $1, up to the next
# `## ` heading.
section() {
  TARGET="$1" awk '
    on && /^## / { exit }
    on { print }
    !on && index($0, ENVIRON["TARGET"]) == 1 { on = 1 }
  ' "$FILE"
}

# True when the lines of file $1 stand in file $2 as a whole entry.
has_entry() {
  awk '
    NR == FNR { want[++n] = $0; next }
    { have[++m] = $0 }
    END {
      for (i = 1; n > 0 && i + n - 1 <= m; i++) {
        for (j = 1; j <= n && have[i + j - 1] == want[j]; j++) {}
        next_line = have[i + n]
        if (j > n && (next_line == "" || next_line ~ /^(- |#)/)) exit 0
      }
      exit 1
    }
  ' "$1" "$2"
}

# Scratch files of assemble, removed on any exit.
WORK=""
OUT=""
cleanup() {
  [[ -z "$WORK" ]] || rm -rf "$WORK"
  [[ -z "$OUT" ]] || rm -f "$OUT"
}

cmd_assemble() {
  local version="${1:-}"
  if [[ -z "$version" ]]; then
    echo "usage: changelog.sh assemble <version>" >&2
    return 2
  fi
  local target="## [$version]"
  if ! grep -qF "$target" "$FILE"; then
    echo "changelog: no '$target' heading in $FILE; run this on the release PR branch" >&2
    return 1
  fi
  # Fail closed: an invalid fragment stops assemble before CHANGELOG.md
  # is touched or anything is deleted.
  cmd_check || return 1
  local files f rc SKIP="" body
  files="$(rendered_files)" || return 1
  if [[ -z "$files" ]]; then
    echo "changelog: no fragments to assemble" >&2
    return 0
  fi

  trap cleanup EXIT
  WORK="$(mktemp -d)" || return 1

  # A run that stopped while deleting leaves fragments whose text is already
  # in the section. Delete those without entering them a second time.
  section "$target" >"$WORK/section" || return 1
  while IFS= read -r f; do
    entry "$f" >"$WORK/entry" || return 1
    rc=0
    has_entry "$WORK/entry" "$WORK/section" || rc=$?
    [[ $rc -le 1 ]] || return 1
    [[ $rc -eq 0 ]] || continue
    echo "changelog: $f is already in the section; not entering it again" >&2
    SKIP+="$f"$'\n'
  done <<<"$files"

  # Rendered from the list that is deleted below, not from a second scan.
  body="$(render_files "$files")" || return 1
  if [[ -n "$body" ]]; then
    # The body can be larger than one argument or environment string may be,
    # so awk reads it from a file.
    printf '%s\n' "$body" >"$WORK/body" || return 1
    # Write beside CHANGELOG.md, so the rename is atomic; cp -p keeps its mode.
    OUT="$(mktemp "$FILE.XXXXXX")" || return 1
    cp -p "$FILE" "$OUT" || return 1
    # Insert after the heading line, with a blank line between.
    if ! TARGET="$target" BODY_FILE="$WORK/body" awk '
      !done && index($0, ENVIRON["TARGET"]) == 1 {
        print
        print ""
        while ((r = (getline line < ENVIRON["BODY_FILE"])) > 0) print line
        if (r < 0) { failed = 1; exit 1 }
        done = 1
        next
      }
      { print }
      END { if (failed || !done) exit 1 }
    ' "$FILE" >"$OUT"; then
      echo "changelog: could not insert under a line starting '$target'; nothing changed" >&2
      return 1
    fi
    # The result must hold every byte of both files, plus the blank line
    # (and the newline awk adds to a last line that has none).
    local want got
    want=$(($(wc -c <"$FILE") + $(wc -c <"$WORK/body") + 1))
    [[ -z "$(tail -c 1 "$FILE")" ]] || want=$((want + 1))
    got=$(($(wc -c <"$OUT")))
    if [[ $got -ne $want ]]; then
      echo "changelog: wrote $got bytes, expected $want; nothing changed" >&2
      return 1
    fi
    mv "$OUT" "$FILE" || return 1
    OUT=""
  fi

  # Delete exactly the files that are now in CHANGELOG.md, nothing else.
  while IFS= read -r f; do
    if ! rm -- "$f"; then
      echo "changelog: could not delete $f; run assemble again to finish" >&2
      return 1
    fi
  done <<<"$files"
  echo "changelog: assembled into $target"
}

is_docs() {
  case "$1" in
    *.md | docs/* | docs-site/* | Plans/*) return 0 ;;
    *) return 1 ;;
  esac
}

cmd_require() {
  local label
  while IFS= read -r label; do
    if [[ "$label" == "no-changelog" ]]; then
      echo "changelog: exempt (label no-changelog)"
      return 0
    fi
  done <<<"${PR_LABELS:-}"
  if [[ "${PR_AUTHOR:-}" == "dependabot[bot]" ]]; then
    echo "changelog: exempt (Dependabot PR)"
    return 0
  fi
  if [[ "${PR_HEAD_REF:-}" == release-please--* ]]; then
    echo "changelog: exempt (release-please PR)"
    return 0
  fi
  local line status f rest code=0 fragment=0
  while IFS= read -r line; do
    [[ -n "$line" ]] || continue
    if [[ "$line" == *$'\t'* ]]; then
      status="${line%%$'\t'*}"
      f="${line#*$'\t'}"
    else
      status=modified
      f="$line"
    fi
    rest="${f#"$DIR/"}"
    if [[ "$f" == "$DIR/"* ]]; then
      # A fragment counts only when added or modified, directly in the
      # directory, with a valid name. Deletions and subdirectory files
      # do not, and neither does the README.
      if [[ "$status" == added || "$status" == modified ]] &&
        [[ "$rest" != */* && "$rest" =~ $NAME_RE ]]; then
        fragment=1
      fi
    elif ! is_docs "$f"; then
      code=1
    fi
  done
  if [[ $fragment -eq 1 ]]; then
    echo "changelog: fragment present"
    return 0
  fi
  if [[ $code -eq 0 ]]; then
    echo "changelog: exempt (docs-only change)"
    return 0
  fi
  cat >&2 <<EOF
changelog: this PR changes code but adds no fragment under $DIR/.
Add $DIR/<pr-or-issue>.<type>.md (see $DIR/README.md), or, if nothing
in it is user-visible, add the 'no-changelog' label and re-run this job.
EOF
  return 1
}

case "${1:-}" in
  check) cmd_check ;;
  render) cmd_render ;;
  assemble) cmd_assemble "${2:-}" ;;
  require) cmd_require ;;
  *)
    echo "usage: changelog.sh check|render|assemble <version>|require" >&2
    exit 2
    ;;
esac
