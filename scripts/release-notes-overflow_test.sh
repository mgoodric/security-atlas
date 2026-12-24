#!/usr/bin/env bash
#
# release-notes-overflow_test.sh — #3114 self-test for
# scripts/release-notes-overflow.sh.
#
# Exercises truncation on synthetic input and on this tree's own v2.0.0
# CHANGELOG.md section (the 142,349-byte notes GitHub rejected), the 3.0.0
# section of release PR #3120 (#3468), and the `run` path against a fake `gh`
# that records every call.

set -euo pipefail
export LC_ALL=C

SCRIPT_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
SCRIPT="$SCRIPT_DIR/release-notes-overflow.sh"
REPO_ROOT="$(cd "$SCRIPT_DIR/.." && pwd)"

pass=0
fail=0
fail_messages=()

ok() {
  pass=$((pass + 1))
}
bad() {
  fail=$((fail + 1))
  fail_messages+=("FAIL: $1")
}
assert_eq() {
  if [[ "$1" == "$2" ]]; then ok; else bad "$3 (got '$1', want '$2')"; fi
}
assert_le() {
  if [ "$1" -le "$2" ]; then ok; else bad "$3 ($1 > $2)"; fi
}
assert_contains() {
  if [[ "$1" == *"$2"* ]]; then ok; else bad "$3 (missing '$2')"; fi
}
assert_not_contains() {
  if [[ "$1" != *"$2"* ]]; then ok; else bad "$3 (unexpected '$2')"; fi
}

tmp="$(mktemp -d)"
trap 'rm -rf "$tmp"' EXIT

# --- truncate: under the limit is byte-identical ---------------------------
printf '## [1.0.0]\n\n* a\n* b\n' >"$tmp/small.md"
bash "$SCRIPT" truncate 1000 https://x/CHANGELOG.md <"$tmp/small.md" >"$tmp/small.out"
if cmp -s "$tmp/small.md" "$tmp/small.out"; then ok; else bad "under-limit notes changed"; fi

# --- truncate: over the limit fits, ends on a whole line, links the file ----
for i in $(seq 1 400); do
  printf '* entry %04d with some text to take up room ([#%d](https://example/%d))\n' "$i" "$i" "$i"
done >"$tmp/big.md"
big_len="$(wc -c <"$tmp/big.md" | tr -d ' ')"
bash "$SCRIPT" truncate 5000 https://x/blob/v9.9.9/CHANGELOG.md <"$tmp/big.md" >"$tmp/big.out"
out_len="$(wc -c <"$tmp/big.out" | tr -d ' ')"
assert_le "$out_len" 5000 "truncated synthetic notes fit the limit"
assert_le 4000 "$out_len" "truncation keeps most of the budget"
assert_contains "$(cat "$tmp/big.out")" "[CHANGELOG.md](https://x/blob/v9.9.9/CHANGELOG.md)" "truncated notes link the full changelog"
# Every kept entry line is a whole line from the input.
kept="$(grep -c '^\* entry ' "$tmp/big.out")"
whole="$(grep '^\* entry ' "$tmp/big.out" | grep -cxF -f "$tmp/big.md")"
assert_eq "$whole" "$kept" "no entry line is cut mid-line"
assert_le 1 "$kept" "some entries are kept"
if [ "$big_len" -gt 5000 ]; then ok; else bad "fixture is not over the limit"; fi

# --- truncate: multibyte text is never split -------------------------------
for i in $(seq 1 200); do printf '* caf\xc3\xa9 \xe2\x80\x94 entry %d\n' "$i"; done >"$tmp/utf8.md"
bash "$SCRIPT" truncate 2000 https://x/CHANGELOG.md <"$tmp/utf8.md" >"$tmp/utf8.out"
if iconv -f UTF-8 -t UTF-8 <"$tmp/utf8.out" >/dev/null 2>&1; then ok; else bad "truncated UTF-8 notes are not valid UTF-8"; fi

# --- section + truncate on the real v2.0.0 notes ---------------------------
bash "$SCRIPT" section 2.0.0 <"$REPO_ROOT/CHANGELOG.md" >"$tmp/v2.md"
v2_len="$(wc -c <"$tmp/v2.md" | tr -d ' ')"
assert_le 125001 "$v2_len" "v2.0.0 section is over GitHub's limit (the #3114 failure)"
assert_eq "$(head -1 "$tmp/v2.md" | cut -c1-10)" "## [2.0.0]" "section starts at its header"
assert_not_contains "$(cat "$tmp/v2.md")" "## [1.21.0]" "section stops before the next release"
bash "$SCRIPT" truncate 125000 https://github.com/mgoodric/security-atlas/blob/v2.0.0/CHANGELOG.md \
  <"$tmp/v2.md" >"$tmp/v2.out"
v2_out_len="$(wc -c <"$tmp/v2.out" | tr -d ' ')"
assert_le "$v2_out_len" 125000 "truncated v2.0.0 notes fit GitHub's limit"
echo "v2.0.0 notes: $v2_len bytes -> $v2_out_len bytes"

# --- the short form (#3468) ------------------------------------------------
# The 3.0.0 section as release PR #3120 carried it, a fixed copy.
REAL="$SCRIPT_DIR/testdata/release-notes-3.0.0.txt"
URL=https://x/blob/v3.0.0/CHANGELOG.md

shorten() { # <limit> <in> <out>: exit code in $rc, stderr in $tmp/err
  rc=0
  bash "$SCRIPT" truncate "$1" "$URL" <"$2" >"$3" 2>"$tmp/err" || rc=$?
}
chars() { LC_ALL=C tr -d '\200-\277' <"$1" | wc -c | tr -d ' '; }
# One line per entry: `<heading>\t<entry, newlines and blank lines dropped>`.
entries() {
  awk '
    function flush() { if (e != "") print h "\t" e; e = "" }
    /^---$/ { exit }
    /^## / { flush(); next }
    /^### / { flush(); h = substr($0, 5); next }
    /^[ \t]*$/ { next }
    /^[-*] / { flush() }
    { e = e $0 "|" }
    END { flush() }
  ' "$1"
}
breaking_section() {
  awk '/^### / { on = /BREAKING CHANGES/ } on' "$1" | sed -e :a -e '/^\n*$/{$d;N;ba' -e '}'
}
# Every kept entry is a whole input entry, and kept + left out = input, per
# heading.
assert_whole_and_counted() { # <in> <out> <label>
  entries "$1" >"$tmp/in.entries"
  entries "$2" >"$tmp/out.entries"
  assert_eq "$(grep -cvxF -f "$tmp/in.entries" "$tmp/out.entries" || true)" "0" \
    "$3: every entry in the output is a whole input entry"
  local h total kept left
  while IFS= read -r h; do
    total="$(grep -c "^$h"$'\t' "$tmp/in.entries" || true)"
    kept="$(grep -c "^$h"$'\t' "$tmp/out.entries" || true)"
    left="$(sed -n '/^Left out of these notes:/,$p' "$2" | sed -n "s|^- $h: ||p")"
    assert_eq "$((kept + ${left:-0}))" "$total" "$3: $h: kept + left out = all"
  done < <(cut -f1 "$tmp/in.entries" | sort -u)
}

assert_contains "$(cat "$REAL")" "### ⚠ BREAKING CHANGES" "the real section has breaking changes"
shorten 124000 "$REAL" "$tmp/real.out"
if cmp -s "$REAL" "$tmp/real.out"; then ok; else bad "real 3.0.0 section under the limit changed"; fi

# The same section once fragments are assembled above it, well over the limit.
filler="$(printf '%0900d' 0 | tr 0 x)"
{
  head -n 1 "$REAL"
  printf '\n### Added\n\n'
  for i in $(seq 1 150); do
    printf -- '- added %s %s\nunindented second line of %s\n\n- added %s, part two %s\n\n' "$i" "$filler" "$i" "$i" "$filler"
  done
  printf '### Changed\n\n'
  for i in $(seq 1 20); do printf -- '- changed %s %s\n\n' "$i" "$filler"; done
  printf -- '- **Breaking: marked at the start.** %s\n\n' "$filler"
  printf -- '- **fix(x)!: marked in the title.** %s\n\n' "$filler"
  printf -- '- **marked in the text.** %s\n\n  **BREAKING.** In a second paragraph.\n\n' "$filler"
  printf '### Security\n\n'
  for i in $(seq 1 5); do printf -- '- security %s %s\n\n' "$i" "$filler"; done
  tail -n +2 "$REAL"
} >"$tmp/full.md"
shorten 124000 "$tmp/full.md" "$tmp/full.out"
assert_eq "$rc" "0" "assembled section is shortened"
out="$(cat "$tmp/full.out")"
assert_le "$(chars "$tmp/full.out")" 124000 "short form fits"
assert_le 122000 "$(chars "$tmp/full.out")" "short form uses the room"
assert_eq "$(head -n 1 "$tmp/full.out")" "### ⚠ BREAKING CHANGES" "short form starts with breaking changes"
assert_eq "$(breaking_section "$tmp/full.out")" "$(breaking_section "$REAL")" \
  "the BREAKING CHANGES section is complete and unchanged"
assert_eq "$(grep '^### ' "$tmp/full.out" | sed -n 2p)" "### Security" "Security comes before the others"
assert_eq "$(grep -c '^- security ' "$tmp/full.out")" "5" "every Security entry is kept"
assert_contains "$out" "marked at the start" "an entry marked Breaking is kept"
assert_contains "$out" "marked in the title" "an entry with !: in its title is kept"
assert_contains "$out" "**BREAKING.** In a second paragraph." "an entry marked in its text is kept whole"
assert_contains "$out" "Left out of these notes:" "short form says what was left out"
assert_contains "$out" "- Added: " "left out count for Added"
assert_contains "$out" "[CHANGELOG.md]($URL)" "short form links the full changelog"
assert_whole_and_counted "$tmp/full.md" "$tmp/full.out" "assembled"

# A made-up section with no BREAKING CHANGES and a heading that appears twice.
{
  printf '## [9.0.0]\n\n### Performance\n\n- p1 %s\n\n- p2 %s\n\n' "$filler" "$filler"
  printf '### Security\n\n- s1\n\n### Performance\n\n* p3 %s\n* p4\n' "$filler"
} >"$tmp/made.md"
shorten 2400 "$tmp/made.md" "$tmp/made.out"
assert_eq "$rc" "0" "made-up section is shortened"
assert_eq "$(head -n 1 "$tmp/made.out")" "### Security" "no BREAKING CHANGES: Security is first"
assert_eq "$(grep -c '^### Performance' "$tmp/made.out")" "1" "a repeated heading is merged"
assert_contains "$(cat "$tmp/made.out")" "* p4" "a later entry that fits is still added"
assert_whole_and_counted "$tmp/made.md" "$tmp/made.out" "made-up"

# Upgrade notes come before Security and the rest, without ever failing.
{
  printf '### Security\n\n- security %s\n\n' "$filler"
  printf '### Changed\n\n- plain %s\n\n' "$filler"
  printf -- '- noted one %s **Upgrade note:** a.\n\n' "$filler"
  printf -- '- noted two %s Upgrade notes (Helm): b.\n\n' "$filler"
  printf -- '- noted three %s\n\n  Upgrade note for operators, c.\n' "$filler"
} >"$tmp/notes-in.md"
shorten 2300 "$tmp/notes-in.md" "$tmp/notes.out"
out="$(cat "$tmp/notes.out")"
assert_eq "$rc" "0" "upgrade notes over the limit do not fail"
assert_contains "$out" "noted one" "an upgrade note is kept before Security"
assert_contains "$out" "noted two" "Upgrade notes (…) counts too"
assert_not_contains "$out" "- security " "Security gives way to upgrade notes"
assert_contains "$out" "Entries with an upgrade note among those left out: 1" "left-out upgrade notes are counted"
assert_whole_and_counted "$tmp/notes-in.md" "$tmp/notes.out" "upgrade notes"
assert_le "$(chars "$tmp/notes.out")" 2300 "upgrade notes: short form fits"
printf -- '### Changed\n\n- **Breaking: a.**\n\n- noted Upgrade note: b.\n\n- plain %s\n' "$filler" >"$tmp/allnotes.md"
shorten 600 "$tmp/allnotes.md" "$tmp/allnotes.out"
assert_not_contains "$(cat "$tmp/allnotes.out")" "upgrade note among" "no count when every upgrade note is kept"

# Nothing on stdin (a wrong version given to `section`) is a failure.
: >"$tmp/empty.md"
shorten 124000 "$tmp/empty.md" "$tmp/no.out"
assert_eq "$rc" "1" "empty input fails"

# What may not be left out does not fit: fail, and write nothing.
shorten 1500 "$REAL" "$tmp/no.out"
assert_eq "$rc" "1" "BREAKING CHANGES over the limit fails"
assert_eq "$(wc -c <"$tmp/no.out" | tr -d ' ')" "0" "BREAKING CHANGES over the limit writes nothing"
assert_contains "$(cat "$tmp/err")" "never cut" "the failure says why"
printf -- '### Changed\n\n- **Breaking: a.** %s\n\n- **Breaking: b.** %s\n' "$filler" "$filler" >"$tmp/marked.md"
shorten 1500 "$tmp/marked.md" "$tmp/no.out"
assert_eq "$rc" "1" "marked entries over the limit fail"
assert_eq "$(wc -c <"$tmp/no.out" | tr -d ' ')" "0" "marked entries over the limit write nothing"

# The limit counts characters, not bytes; beyond the BMP counts twice.
e_acute="$(printf '\xc3\xa9%.0s' $(seq 1 600))"
printf -- '- %s\n' "$e_acute" >"$tmp/chars.md" # 603 characters, 1203 bytes
shorten 603 "$tmp/chars.md" "$tmp/chars.out"
if cmp -s "$tmp/chars.md" "$tmp/chars.out"; then ok; else bad "600 two-byte characters were counted as bytes"; fi
emoji="$(printf '\xf0\x9f\x98\x80%.0s' $(seq 1 600))"
printf -- '- %s\n' "$emoji" >"$tmp/emoji.md" # 603 code points, 1203 UTF-16 units
shorten 1202 "$tmp/emoji.md" "$tmp/emoji.out"
if cmp -s "$tmp/emoji.md" "$tmp/emoji.out"; then bad "a four-byte character was counted once"; else ok; fi

# --- run: fake gh ----------------------------------------------------------
fakebin="$tmp/bin"
mkdir -p "$fakebin"
cat >"$fakebin/gh" <<'FAKE'
#!/usr/bin/env bash
printf '%s\n' "$*" >>"$FAKE_GH_LOG"
case "$1 $2" in
  "pr list") cat "$FAKE_GH_DIR/prs.txt" ;;
  "api -H")
    case "$4" in
      *release-please-manifest.json*) printf '{".": "%s"}\n' "$FAKE_VERSION" ;;
      *CHANGELOG.md*) cat "$FAKE_GH_DIR/CHANGELOG.md" ;;
    esac
    ;;
  "release view") [ -f "$FAKE_GH_DIR/release-exists" ] ;;
  "release create")
    while [ $# -gt 0 ]; do
      if [ "$1" = "--notes-file" ]; then cp "$2" "$FAKE_GH_DIR/created-body.md"; fi
      shift
    done
    ;;
  *) : ;;
esac
FAKE
chmod +x "$fakebin/gh"

run_case() { # <dir>; runs `run` with the fake gh
  FAKE_GH_DIR="$1" FAKE_GH_LOG="$1/log" FAKE_VERSION=2.0.0 \
    GITHUB_REPOSITORY=mgoodric/security-atlas PATH="$fakebin:$PATH" \
    bash "$SCRIPT" run >"$1/stdout" 2>&1
}

# Over the limit, no release yet: create cut release, relabel, comment.
c1="$tmp/c1"
mkdir -p "$c1"
printf '1563 abc123\n' >"$c1/prs.txt"
cp "$REPO_ROOT/CHANGELOG.md" "$c1/CHANGELOG.md"
run_case "$c1"
log1="$(cat "$c1/log")"
assert_contains "$log1" "release create v2.0.0 --repo mgoodric/security-atlas --target abc123 --title v2.0.0" "over limit: release is created at the merge commit"
assert_contains "$log1" "pr edit 1563 --repo mgoodric/security-atlas --remove-label autorelease: pending --add-label autorelease: tagged" "over limit: PR is relabelled tagged"
assert_contains "$log1" "pr comment 1563" "over limit: PR gets a comment"
body_len="$(wc -c <"$c1/created-body.md" | tr -d ' ')"
assert_le "$body_len" 125000 "over limit: created body fits GitHub's limit"
assert_contains "$(cat "$c1/created-body.md")" "blob/v2.0.0/CHANGELOG.md" "over limit: created body links CHANGELOG.md at the tag"

# Over the limit, release already exists (GoReleaser beat us): relabel only.
c2="$tmp/c2"
mkdir -p "$c2"
cp "$c1/prs.txt" "$c1/CHANGELOG.md" "$c2/"
touch "$c2/release-exists"
run_case "$c2"
log2="$(cat "$c2/log")"
assert_not_contains "$log2" "release create" "existing release: not re-created"
assert_contains "$log2" "--add-label autorelease: tagged" "existing release: PR is still relabelled"

# Under the limit: no writes; release-please does the release.
c3="$tmp/c3"
mkdir -p "$c3"
cp "$c1/prs.txt" "$c3/"
printf '# Changelog\n\n## [2.0.0](x) (2026-11-28)\n\n* small\n\n## [1.0.0](y)\n\n* old\n' >"$c3/CHANGELOG.md"
run_case "$c3"
log3="$(cat "$c3/log")"
assert_not_contains "$log3" "release create" "under limit: no release created"
assert_not_contains "$log3" "pr edit" "under limit: no relabel"
assert_contains "$(cat "$c3/stdout")" "release-please releases it" "under limit: says release-please handles it"

# No pending PR: nothing but the list call.
c4="$tmp/c4"
mkdir -p "$c4"
: >"$c4/prs.txt"
run_case "$c4"
assert_eq "$(wc -l <"$c4/log" | tr -d ' ')" "1" "no pending PR: one gh call (the list)"

# DRY_RUN prints the writes and makes none.
c5="$tmp/c5"
mkdir -p "$c5"
cp "$c1/prs.txt" "$c1/CHANGELOG.md" "$c5/"
DRY_RUN=1 run_case "$c5"
assert_not_contains "$(cat "$c5/log")" "release create" "dry run: gh release create not called"
assert_contains "$(cat "$c5/stdout")" "DRY_RUN: gh release create v2.0.0" "dry run: release create is printed"

# What may not be cut is too long: no release, no relabel, no comment.
c7="$tmp/c7"
mkdir -p "$c7"
cp "$c1/prs.txt" "$c1/CHANGELOG.md" "$c7/"
if RELEASE_NOTES_LIMIT=500 run_case "$c7"; then bad "too long to cut: run should fail"; else ok; fi
log7="$(cat "$c7/log")"
assert_not_contains "$log7" "release create" "too long to cut: no release"
assert_not_contains "$log7" "pr edit" "too long to cut: PR stays pending"
assert_not_contains "$log7" "pr comment" "too long to cut: no comment"
assert_contains "$(cat "$c7/stdout")" "They are never cut" "too long to cut: says why"

# Missing section fails loudly.
c6="$tmp/c6"
mkdir -p "$c6"
cp "$c1/prs.txt" "$c6/"
printf '# Changelog\n\n## [1.0.0](y)\n' >"$c6/CHANGELOG.md"
if run_case "$c6"; then bad "missing section: run should fail"; else ok; fi

echo "release-notes-overflow_test: $pass passed, $fail failed"
if [ "$fail" -gt 0 ]; then
  printf '%s\n' "${fail_messages[@]}" >&2
  exit 1
fi
