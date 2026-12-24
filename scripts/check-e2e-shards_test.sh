#!/usr/bin/env bash
# Self-test for check-e2e-shards.py.
set -euo pipefail

SCRIPT="$(cd "$(dirname "$0")" && pwd)/check-e2e-shards.py"
TMP="$(mktemp -d)"
trap 'rm -rf "$TMP"' EXIT

# report <file> <status|none> <title>... — one spec file, one describe block.
report() {
  local out="$1" status="$2" specs="" results title
  shift 2
  results="[{\"status\":\"$status\"}]"
  [[ "$status" != none ]] || results="[]"
  for title in "$@"; do
    specs+="${specs:+,}{\"title\":\"$title\",\"file\":\"a.spec.ts\",\"tests\":[{\"projectName\":\"chromium\",\"status\":\"$status\",\"results\":$results}]}"
  done
  printf '{"suites":[{"title":"a.spec.ts","specs":[],"suites":[{"title":"d","specs":[%s]}]}]}' "$specs" >"$TMP/$out"
}

fails=0
expect() { # <rc> <text> <label> <args>...
  local want="$1" text="$2" label="$3" rc=0 out
  shift 3
  out="$(cd "$TMP" && python3 -I "$SCRIPT" "$@" 2>&1)" || rc=$?
  if [[ "$rc" != "$want" ]] || ! grep -qF -- "$text" <<<"$out"; then
    echo "FAIL: $label (rc=$rc): $out" >&2
    fails=$((fails + 1))
  fi
}

report list.json none one two three
report s1.json expected one two
report s2.json expected three

expect 0 "3 listed, 3 ran in 2 shards" "complete run" list.json 2 s1.json s2.json
expect 1 "2 shards, 1 result files" "a shard with no result file" list.json 2 s1.json
expect 1 "missing: [chromium] a.spec.ts > d > three" "its tests are named" list.json 2 s1.json

report short.json expected one
expect 1 "missing: [chromium] a.spec.ts > d > two" "a dropped test" list.json 2 short.json s2.json

report twice.json expected three two
expect 1 "extra or twice: [chromium] a.spec.ts > d > two" "a test run twice" list.json 2 s1.json twice.json

report notrun.json none three
expect 1 "did not run: [chromium] a.spec.ts > d > three" "listed but not run" list.json 2 s1.json notrun.json

report skip.json skipped three
expect 0 "skipped: [chromium] a.spec.ts > d > three" "a skip is printed" list.json 2 s1.json skip.json

echo '{' >"$TMP/bad.json"
expect 2 "cannot read bad.json" "unreadable input" list.json 2 s1.json bad.json
echo '{"suites":[]}' >"$TMP/empty.json"
expect 2 "the unsharded list is empty" "empty list" empty.json 1 s1.json

if ((fails)); then
  echo "check-e2e-shards_test: $fails failure(s)" >&2
  exit 1
fi
echo "check-e2e-shards_test: all cases pass"
