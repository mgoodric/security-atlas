#!/usr/bin/env bash
#
# release-notes-overflow_test.sh — #3114 self-test for
# scripts/release-notes-overflow.sh.
#
# Exercises truncation on synthetic input and on this tree's own v2.0.0
# CHANGELOG.md section (the 142,349-byte notes GitHub rejected), and the
# `run` path against a fake `gh` that records every call.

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
