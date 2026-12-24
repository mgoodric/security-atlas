#!/usr/bin/env bash
#
# changelog_test.sh — #2357 self-test for scripts/changelog.sh.
#
# Synthetic fixtures plus a real-tree `check`.

set -euo pipefail
export LC_ALL=C

SCRIPT_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
SCRIPT="$SCRIPT_DIR/changelog.sh"
REPO_ROOT="$(cd "$SCRIPT_DIR/.." && pwd)"

pass=0
fail=0
fail_messages=()

assert_eq() {
  local got="$1" want="$2" msg="$3"
  if [[ "$got" == "$want" ]]; then
    pass=$((pass + 1))
  else
    fail=$((fail + 1))
    fail_messages+=("FAIL: $msg (got '$got', want '$want')")
  fi
}

assert_contains() {
  local haystack="$1" needle="$2" msg="$3"
  if [[ "$haystack" == *"$needle"* ]]; then
    pass=$((pass + 1))
  else
    fail=$((fail + 1))
    fail_messages+=("FAIL: $msg (output did not contain '$needle')")
  fi
}

tmp="$(mktemp -d)"
trap 'rm -rf "$tmp"' EXIT

run() {
  # run <dir> <args...>: exit code and combined output in $rc / $out.
  local dir="$1"
  shift
  set +e
  out="$(CHANGELOG_DIR="$dir" CHANGELOG_FILE="$tmp/CHANGELOG.md" bash "$SCRIPT" "$@" 2>&1)"
  rc=$?
  set -e
}

# --- check ---------------------------------------------------------------

good="$tmp/good"
mkdir -p "$good"
printf '%s\n' '- older fix (#90).' >"$good/90.fixed.md"
printf '%s\n' '- newer fix (#1200).' '' '' >"$good/1200.fixed.md"
printf '%s\n' '- second fix from 1200.' >"$good/1200-2.fixed.md"
printf '%s\n' '- slice fix.' >"$good/slice-7.fixed.md"
printf '%s\n' '- a feature (#5).' '  continued line.' >"$good/5.added.md"
printf '%s\n' '# not a fragment' >"$good/README.md"

run "$good" check
assert_eq "$rc" "0" "check passes on valid fragments (README ignored)"

bad="$tmp/bad"
mkdir -p "$bad"
printf '%s\n' '- x' >"$bad/12.feature.md"
run "$bad" check
assert_eq "$rc" "1" "check fails on an unknown type"
assert_contains "$out" "12.feature.md" "check names the bad file"

rm "$bad/12.feature.md"
printf '%s\n' 'prose, not a bullet' >"$bad/12.fixed.md"
run "$bad" check
assert_eq "$rc" "1" "check fails on a body that is not a bullet"

rm "$bad/12.fixed.md"
printf '%s\n' '- x' >"$bad/Upper.fixed.md"
run "$bad" check
assert_eq "$rc" "1" "check fails on an uppercase name"

rm "$bad/Upper.fixed.md"
printf '%s\n' '- x' '' '## [1.0.0]' >"$bad/12.fixed.md"
run "$bad" check
assert_eq "$rc" "1" "check fails on a line starting '## '"
assert_contains "$out" "12.fixed.md" "check names the file with the '## ' line"
printf '%s\n' '- x' '' '### Sub' >"$bad/12.fixed.md"
run "$bad" check
assert_eq "$rc" "1" "check fails on a line starting '### '"
assert_contains "$out" "12.fixed.md" "check names the file with the '### ' line"
printf '%s\n' '- x, see ## this' '  ## indented' '  ### indented' '#### sub' >"$bad/12.fixed.md"
run "$bad" check
assert_eq "$rc" "0" "check allows '## ' and '### ' that do not start a line, and '#### '"

# --- render ----------------------------------------------------------------

run "$good" render
want='### Added

- a feature (#5).
  continued line.

### Fixed

- newer fix (#1200).

- second fix from 1200.

- older fix (#90).

- slice fix.'
assert_eq "$rc" "0" "render exits 0"
assert_eq "$out" "$want" "render orders sections by type and entries newest first"

run "$tmp/empty" render
assert_eq "$rc" "0" "render with no directory exits 0"
assert_eq "$out" "" "render with no directory prints nothing"

# --- assemble --------------------------------------------------------------

asm="$tmp/asm"
cp -R "$good" "$asm"
cat >"$tmp/CHANGELOG.md" <<'EOF'
# Changelog

## [1.2.0](https://example.test) (2026-11-15)

### Features

* existing release-please entry

## [1.1.0](https://example.test) (2026-10-01)
EOF

run "$asm" assemble 9.9.9
assert_eq "$rc" "1" "assemble refuses a version with no heading"

run "$asm" assemble
assert_eq "$rc" "2" "assemble requires a version"

run "$asm" assemble 1.2.0
assert_eq "$rc" "0" "assemble exits 0"
got="$(cat "$tmp/CHANGELOG.md")"
want='# Changelog

## [1.2.0](https://example.test) (2026-11-15)

### Added

- a feature (#5).
  continued line.

### Fixed

- newer fix (#1200).

- second fix from 1200.

- older fix (#90).

- slice fix.

### Features

* existing release-please entry

## [1.1.0](https://example.test) (2026-10-01)'
assert_eq "$got" "$want" "assemble writes the sections under the release heading"
assert_eq "$(find "$asm" -type f | sed 's|.*/||' | sort | tr '\n' ' ')" "README.md " \
  "assemble deletes the fragments and keeps the README"

# An invalid fragment stops assemble: CHANGELOG.md is untouched and no
# file is deleted (#2366).
inv="$tmp/inv"
cp -R "$good" "$inv"
printf '%s\n' 'prose, not a bullet' >"$inv/77.fixed.md"
cp "$tmp/CHANGELOG.md" "$tmp/before.md"
inv_before="$(cd "$inv" && find . -type f | sort | tr '\n' ' ')"
run "$inv" assemble 1.2.0
assert_eq "$rc" "1" "assemble fails on an invalid fragment"
assert_contains "$out" "77.fixed.md" "the assemble failure names the bad file"
assert_eq "$(cd "$inv" && find . -type f | sort | tr '\n' ' ')" "$inv_before" \
  "a failed assemble deletes nothing"
assert_eq "$(cat "$tmp/CHANGELOG.md")" "$(cat "$tmp/before.md")" \
  "a failed assemble leaves CHANGELOG.md untouched"

# A valid run deletes exactly the rendered files; a file in a
# subdirectory is not a fragment and survives.
exact="$tmp/exact"
cp -R "$good" "$exact"
mkdir -p "$exact/notes"
printf '%s\n' '- not at depth 1' >"$exact/notes/9.fixed.md"
run "$exact" assemble 1.2.0
assert_eq "$rc" "0" "assemble with a subdirectory file exits 0"
assert_eq "$(cd "$exact" && find . -type f | sort | tr '\n' ' ')" "./README.md ./notes/9.fixed.md " \
  "assemble deletes only the rendered fragments"

# --- assemble at size, and fail closed (#3463) -------------------------------

heading_only() { printf '%s\n' '# Changelog' '' '## [1.2.0](x) (date)' '' '* kept' >"$1"; }
listing() { (cd "$1" && find . -type f | sort | tr '\n' ' '); }
same() { cmp "$1" "$2" >/dev/null 2>&1 && echo same; }

# A body over 2 MB: more than one argument or environment string may hold.
big="$tmp/big"
mkdir -p "$big"
filler="$(head -c 110000 /dev/zero | tr '\0' x)"
for i in $(seq 100 119); do
  printf -- '- entry %s %s\n' "$i" "$filler" >"$big/$i.fixed.md"
done
heading_only "$tmp/CHANGELOG.md"
{
  printf '%s\n' '# Changelog' '' '## [1.2.0](x) (date)' '' '### Fixed'
  for i in $(seq 119 -1 100); do
    echo
    cat "$big/$i.fixed.md"
  done
  printf '%s\n' '' '* kept'
} >"$tmp/want.md"
run "$big" assemble 1.2.0
assert_eq "$rc" "0" "assemble takes a body over 2 MB: ${out:0:300}"
assert_eq "$(($(wc -c <"$tmp/want.md") > 2097152))" "1" "the large body really is over 2 MB"
assert_eq "$(same "$tmp/want.md" "$tmp/CHANGELOG.md")" "same" "the large body is written byte for byte"
assert_eq "$(listing "$big")" "" "the large fragments are deleted"

# Failing tools, put first on PATH.
shim="$tmp/shim"
mkdir -p "$shim/awk" "$shim/short" "$shim/mv" "$shim/sed" "$shim/rm" "$shim/find"
# A write that fails: awk emits part of the file, then exits non-zero.
cat >"$shim/awk/awk" <<'EOF'
#!/usr/bin/env bash
if [[ -n "${BODY_FILE:-}" ]]; then
  echo partial
  exit 2
fi
exec "$REAL_AWK" "$@"
EOF
# A short write that still reports success.
cat >"$shim/short/awk" <<'EOF'
#!/usr/bin/env bash
if [[ -n "${BODY_FILE:-}" ]]; then
  echo partial
  exit 0
fi
exec "$REAL_AWK" "$@"
EOF
printf '%s\n' '#!/usr/bin/env bash' 'exit 1' >"$shim/mv/mv"
# A fragment that fails to render. The first sed on it is the "already in the
# section" check, so that one works and the second, the render, fails.
cat >"$shim/sed/sed" <<'EOF'
#!/usr/bin/env bash
if [[ "${*: -1}" == */5.added.md ]]; then
  echo x >>"$SED_COUNT"
  [[ $(wc -l <"$SED_COUNT") -lt 2 ]] || exit 4
fi
exec "$REAL_SED" "$@"
EOF
# A scan that lists one file and fails, from call $FIND_FAILS_AT on.
cat >"$shim/find/find" <<'EOF'
#!/usr/bin/env bash
echo x >>"$FIND_COUNT"
if [[ $(wc -l <"$FIND_COUNT") -ge $FIND_FAILS_AT ]]; then
  "$REAL_FIND" "$@" | head -n 1
  exit 1
fi
exec "$REAL_FIND" "$@"
EOF
# Deleting stops after the second fragment.
cat >"$shim/rm/rm" <<'EOF'
#!/usr/bin/env bash
if [[ "${*: -1}" == *.md ]]; then
  echo x >>"$RM_COUNT"
  [[ $(wc -l <"$RM_COUNT") -le 2 ]] || exit 1
fi
exec "$REAL_RM" "$@"
EOF
chmod +x "$shim"/*/*
REAL_AWK="$(command -v awk)"
REAL_SED="$(command -v sed)"
REAL_RM="$(command -v rm)"
REAL_FIND="$(command -v find)"
export REAL_AWK REAL_SED REAL_RM REAL_FIND
export RM_COUNT="$tmp/rm-count" SED_COUNT="$tmp/sed-count" FIND_COUNT="$tmp/find-count"

for tool in awk short mv sed; do
  dir="$tmp/fail-$tool"
  cp -R "$good" "$dir"
  heading_only "$tmp/CHANGELOG.md"
  cp "$tmp/CHANGELOG.md" "$tmp/before.md"
  before="$(listing "$dir")"
  PATH="$shim/$tool:$PATH" run "$dir" assemble 1.2.0
  assert_eq "$rc" "1" "assemble fails when $tool fails: $out"
  assert_eq "$(same "$tmp/before.md" "$tmp/CHANGELOG.md")" "same" "a failing $tool leaves CHANGELOG.md untouched"
  assert_eq "$(listing "$dir")" "$before" "a failing $tool deletes nothing"
  assert_eq "$(find "$tmp" -maxdepth 1 -name 'CHANGELOG.md.*')" "" "a failing $tool leaves no scratch file"
done

assert_eq "$(($(wc -l <"$SED_COUNT")))" "2" "the sed failure was in the render, not before it"

# A failing find, at the check (call 1) and at a later scan.
for at in 1 2 5; do
  dir="$tmp/fail-find-$at"
  cp -R "$good" "$dir"
  heading_only "$tmp/CHANGELOG.md"
  cp "$tmp/CHANGELOG.md" "$tmp/before.md"
  before="$(listing "$dir")"
  : >"$FIND_COUNT"
  FIND_FAILS_AT=$at PATH="$shim/find:$PATH" run "$dir" assemble 1.2.0
  assert_eq "$rc" "1" "assemble fails when find call $at fails: $out"
  assert_eq "$(same "$tmp/before.md" "$tmp/CHANGELOG.md")" "same" "failing find $at leaves CHANGELOG.md untouched"
  assert_eq "$(listing "$dir")" "$before" "failing find $at deletes nothing"
done

# `check` on its own has no later scan to catch a partial list (#3468).
: >"$FIND_COUNT"
FIND_FAILS_AT=1 PATH="$shim/find:$PATH" run "$good" check
assert_eq "$rc" "1" "check fails when its find fails: $out"

# The version heading only mid-line: nothing to insert under, nothing deleted.
mid="$tmp/mid"
cp -R "$good" "$mid"
printf '%s\n' '# Changelog' '' 'See ## [1.2.0] below.' >"$tmp/CHANGELOG.md"
cp "$tmp/CHANGELOG.md" "$tmp/before.md"
before="$(listing "$mid")"
run "$mid" assemble 1.2.0
assert_eq "$rc" "1" "assemble fails when no line starts with the heading"
assert_eq "$(same "$tmp/before.md" "$tmp/CHANGELOG.md")" "same" "no heading line: CHANGELOG.md untouched"
assert_eq "$(listing "$mid")" "$before" "no heading line: nothing deleted"

# Deleting stops halfway; the second run finishes without a second copy.
half="$tmp/half"
cp -R "$good" "$half"
heading_only "$tmp/CHANGELOG.md"
PATH="$shim/rm:$PATH" run "$half" assemble 1.2.0
assert_eq "$rc" "1" "assemble fails when a delete fails"
assert_contains "$out" "run assemble again" "the delete failure says what to do"
cp "$tmp/CHANGELOG.md" "$tmp/once.md"
run "$half" assemble 1.2.0
assert_eq "$rc" "0" "the second run exits 0: $out"
assert_eq "$(same "$tmp/once.md" "$tmp/CHANGELOG.md")" "same" "the second run enters nothing twice"
assert_eq "$(listing "$half")" "./README.md " "the second run deletes the leftovers"

# A new fragment beside a leftover is entered; the leftover is not repeated.
printf '%s\n' '- newer fix (#1200).' >"$half/1200.fixed.md"
printf '%s\n' '- newer' >"$half/1300.fixed.md"
run "$half" assemble 1.2.0
assert_eq "$rc" "0" "assemble with a leftover and a new fragment exits 0"
assert_eq "$(grep -cxF -- '- newer fix (#1200).' "$tmp/CHANGELOG.md")" "1" "the leftover appears once"
# '- newer' is only a prefix of another entry, so it is not a leftover.
assert_eq "$(grep -cxF -- '- newer' "$tmp/CHANGELOG.md")" "1" "the new fragment is entered"

# The same text under an older release does not count as entered.
oldrel="$tmp/oldrel"
mkdir -p "$oldrel"
printf '%s\n' '- repeated.' >"$oldrel/1.fixed.md"
printf '%s\n' '## [1.2.0](x)' '' '## [1.1.0](y)' '' '- repeated.' >"$tmp/CHANGELOG.md"
run "$oldrel" assemble 1.2.0
assert_eq "$(grep -cxF -- '- repeated.' "$tmp/CHANGELOG.md")" "2" "an older release's entry is not a match"

# --- require ---------------------------------------------------------------

req() {
  # req <stdin-files> [env...]
  local files="$1"
  shift
  set +e
  out="$(printf '%s' "$files" | env CHANGELOG_DIR=changelog.d "$@" bash "$SCRIPT" require 2>&1)"
  rc=$?
  set -e
}

req $'internal/api/x.go\nchangelog.d/2357.fixed.md\n'
assert_eq "$rc" "0" "require passes a code PR with a fragment"

req $'internal/api/x.go\nweb/app/page.tsx\n'
assert_eq "$rc" "1" "require fails a code PR without a fragment"
assert_contains "$out" "no-changelog" "the failure names the opt-out label"

req $'internal/api/x.go\nchangelog.d/README.md\n'
assert_eq "$rc" "1" "editing the README is not a fragment"

req $'docs/x.md\nPlans/canvas/01-vision.md\ndocs-site/docs/a.png\nisa/foo.md\nREADME.md\n'
assert_eq "$rc" "0" "require exempts a docs-only PR"

req $'isa/probes/p.sh\n'
assert_eq "$rc" "1" "an isa/ probe script is code, not docs"

req $'isa/run-probes.sh\n'
assert_eq "$rc" "1" "isa/run-probes.sh is code, not docs"

req $'modified\tinternal/api/x.go\nadded\tchangelog.d/2366.fixed.md\n'
assert_eq "$rc" "0" "require passes an added fragment (status-tagged input)"

req $'modified\tinternal/api/x.go\nmodified\tchangelog.d/2366.fixed.md\n'
assert_eq "$rc" "0" "require passes a modified fragment"

req $'modified\tinternal/api/x.go\nremoved\tchangelog.d/2357.fixed.md\n'
assert_eq "$rc" "1" "a deleted fragment does not satisfy require"

req $'modified\tinternal/api/x.go\nadded\tchangelog.d/notes/2366.fixed.md\n'
assert_eq "$rc" "1" "a subdirectory file does not satisfy require"

req $'modified\tinternal/api/x.go\nadded\tchangelog.d/2366.feature.md\n'
assert_eq "$rc" "1" "a misnamed fragment does not satisfy require"

req $'removed\tinternal/api/x.go\n'
assert_eq "$rc" "1" "deleting code still needs a fragment"

req $'internal/api/x.go\n' PR_LABELS=$'bug\nno-changelog'
assert_eq "$rc" "0" "require exempts the no-changelog label"

req $'go.mod\ngo.sum\n' 'PR_AUTHOR=dependabot[bot]'
assert_eq "$rc" "0" "require exempts Dependabot"

req $'CHANGELOG.md\n.release-please-manifest.json\n' PR_HEAD_REF=release-please--branches--main
assert_eq "$rc" "0" "require exempts the release-please PR"

req ''
assert_eq "$rc" "0" "require passes an empty change set"

# --- real tree ---------------------------------------------------------------

set +e
out="$(cd "$REPO_ROOT" && bash "$SCRIPT" check 2>&1)"
rc=$?
set -e
assert_eq "$rc" "0" "every fragment in the real tree is valid${out:+: $out}"

echo "changelog_test: $pass passed, $fail failed"
if [[ $fail -gt 0 ]]; then
  printf '%s\n' "${fail_messages[@]}" >&2
  exit 1
fi
