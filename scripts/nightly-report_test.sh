#!/usr/bin/env bash
#
# Self-test for scripts/nightly-report.sh. A stub `gh` on PATH answers from
# fixtures (applying --jq as the real one does) and records writes.

# Backticks in the single-quoted fixtures are literal.
# shellcheck disable=SC2016

set -euo pipefail

SCRIPT="$(cd "$(dirname "$0")" && pwd)/nightly-report.sh"
TMP="$(mktemp -d)"
trap 'rm -rf "$TMP"' EXIT
export TMP
export DEFAULT_JOBS='{"jobs":[{"name":"Go · lint","conclusion":"success"},{"name":"Helm","conclusion":"skipped"},{"name":"Go · build + test","conclusion":"failure"}]}'

cat >"$TMP/gh" <<'STUB'
#!/usr/bin/env bash
set -euo pipefail
jqf="" body="" args="$*" num="${3:-}"
while (($#)); do
  case "$1" in
    --jq) jqf="$2"; shift ;;
    --body) body="$2"; shift ;;
  esac
  shift
done
case "$args" in
  "issue create"*) echo create >>"$TMP/writes"; printf '%s' "$body" >"$TMP/body"; exit 0 ;;
  "issue comment"*) echo "comment $num" >>"$TMP/writes"; printf '%s' "$body" >"$TMP/body"; exit 0 ;;
  "issue list"*) json="$FIX_ISSUES" ;;
  *"/workflows/ci.yml/runs"*) json="$FIX_RUNS" ;;
  *"/workflows/main-check.yml/runs?event=push&"*) json='{"workflow_runs":[{"head_sha":"2222222223333"}]}' ;;
  *"/jobs"*) json="${FIX_JOBS:-$DEFAULT_JOBS}" ;;
  *"/compare/"*)
    slice='.[-250:]'
    [[ "$args" != *per_page=250* ]] || slice='.[:250]'
    json="$(jq -c "{total_commits: (.commits | length), commits: (.commits | $slice)}" <<<"$FIX_COMPARE")"
    ;;
  *"/commits?"*) json='[{"sha":"ccccccccc111","commit":{"message":"feat: first"}}]' ;;
  *) echo "stub gh: unexpected: $args" >&2; exit 1 ;;
esac
if [[ -n "$jqf" ]]; then jq -r "$jqf" <<<"$json"; else printf '%s\n' "$json"; fi
STUB
chmod +x "$TMP/gh"

fails=0
fail() {
  echo "FAIL: $1" >&2
  fails=$((fails + 1))
}

run() { # <conclusion>
  rm -f "$TMP/writes" "$TMP/body"
  touch "$TMP/writes" "$TMP/body"
  PATH="$TMP:$PATH" REPO=o/r RUN_ID=1 RUN_URL=https://example.test/1 \
    HEAD_SHA=abcdef0123456 CONCLUSION="$1" bash "$SCRIPT" >/dev/null
}
has() { grep -qF -- "$1" "$TMP/body" || fail "$2"; }

export FIX_RUNS='{"workflow_runs":[{"head_sha":"1111111112222"}]}'
export FIX_COMPARE='{"commits":[{"sha":"aaaaaaaaa999","commit":{"message":"fix: older `x`\n\nbody"}},{"sha":"bbbbbbbbb999","commit":{"message":"chore: @someone newer"}}]}'
export FIX_ISSUES='[]'

run success
[[ ! -s "$TMP/writes" ]] || fail "a green run wrote something"

run failure
[[ "$(cat "$TMP/writes")" == "create" ]] || fail "a red run with no open issue did not create one"
has "Go · build + test: failure" "failed job missing"
grep -qF "Go · lint" "$TMP/body" && fail "a green job was listed"
has 'bbbbbbbbb `chore: @someone newer`' "commit subject not quoted"
has 'aaaaaaaaa `fix: older x`' "backticks or message body not stripped"
has 'since the last green run (`111111111`): 2' "last green or count missing"

FIX_ISSUES='[{"number":7,"title":"Nightly full CI is red on main"}]' run cancelled
[[ "$(cat "$TMP/writes")" == "comment 7" ]] || fail "an open issue was not commented on"

FIX_ISSUES='[{"number":8,"title":"Nightly full CI is red on main, again?"}]' run failure
[[ "$(cat "$TMP/writes")" == "create" ]] || fail "a different title was reused"

FIX_RUNS='{"workflow_runs":[]}' run timed_out
has "No earlier green run on record" "first-night heading missing"
has 'ccccccccc `feat: first`' "first-night commits missing"

FIX_COMPARE='{"commits":[]}' run failure
has "the same commit was green before" "same-commit note missing"

# 300 commits, oldest first: c1 .. c300.
FIX_COMPARE="$(jq -nc '{commits: [range(1; 301) | {sha: "sha\(.)", commit: {message: "c\(.)"}}]}')" run failure
has "300, newest 100 shown" "truncation not stated"
has '`c300`' "the newest commit is missing"
has '`c201`' "fewer than the newest 100 listed"
grep -qF '`c200`' "$TMP/body" && fail "more than 100 commits listed"

FIX_JOBS='{"jobs":[{"name":"Go · govulncheck","conclusion":"failure"},{"name":"Frontend · npm audit","conclusion":"failure"},{"name":"Container · Trivy scan","conclusion":"timed_out"},{"name":"Go · lint","conclusion":"failure"}]}' run failure
has "a scheduled check failed: https://example.test/1" "scan jobs not reported neutrally"
has "Go · lint: failure" "an ordinary job was dropped"
grep -qiE 'govulncheck|npm audit|trivy|secur|vulnerab' "$TMP/body" && fail "a scan job was named"
(($(grep -c "a scheduled check failed" "$TMP/body") == 1)) || fail "scan jobs not merged into one line"

FIX_JOBS='{"jobs":[{"name":"Container · Trivy scan","conclusion":"failure"}]}' run failure
has "a scheduled check failed" "a lone scan failure is missing"

TITLE="main does not build or lint" WORKFLOW=main-check.yml EVENT=push \
  FIX_ISSUES='[{"number":7,"title":"Nightly full CI is red on main"}]' run failure
[[ "$(cat "$TMP/writes")" == "create" ]] || fail "a red main check reused the nightly issue"
has 'since the last green run (`222222222`)' "the main check's own last green run is not used"

if ((fails)); then
  echo "nightly-report_test: $fails failure(s)" >&2
  exit 1
fi
echo "nightly-report_test: all cases pass"
