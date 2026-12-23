#!/usr/bin/env bash
#
# Self-test for scripts/require-full-run.sh. A stub `gh` on PATH answers from
# fixtures and applies --jq as the real one does.

set -euo pipefail

SCRIPT="$(cd "$(dirname "$0")" && pwd)/require-full-run.sh"
TMP="$(mktemp -d)"
trap 'rm -rf "$TMP"' EXIT

cat >"$TMP/gh" <<'STUB'
#!/usr/bin/env bash
set -euo pipefail
jqf="" args="$*"
while (($#)); do
  if [[ "$1" == "--jq" ]]; then jqf="$2"; shift; fi
  shift
done
[[ -z "${FIX_API_DOWN:-}" ]] || { echo "stub gh: HTTP 502" >&2; exit 1; }
case "$args" in
  *"/commits/refs/tags/v1.2.3"*) json='{"sha":"tagsha"}' ;;
  *"/workflows/ci.yml/runs?head_sha=tagsha"*) json="$FIX_RUNS" ;;
  *) echo "stub gh: unexpected: $args" >&2; exit 1 ;;
esac
jq -r "$jqf" <<<"$json"
STUB
chmod +x "$TMP/gh"

fails=0
run() { # <expected exit> <label> <runs as "event conclusion sha" ...>
  local want="$1" label="$2" rc=0 json="" r e c s
  shift 2
  for r in "$@"; do
    read -r e c s <<<"$r"
    json+="{\"event\":\"$e\",\"conclusion\":\"$c\",\"head_sha\":\"$s\",\"html_url\":\"u\"},"
  done
  FIX_RUNS="{\"workflow_runs\":[${json%,}]}" PATH="$TMP:$PATH" REPO=o/r TAG=v1.2.3 \
    GITHUB_RUN_ID=42 GITHUB_STEP_SUMMARY="" bash "$SCRIPT" >"$TMP/out" 2>&1 || rc=$?
  if [[ "$rc" != "$want" ]]; then
    echo "FAIL: $label: exit $rc, want $want" >&2
    cat "$TMP/out" >&2
    fails=$((fails + 1))
  fi
}
says() {
  grep -qF -- "$1" "$TMP/out" || {
    echo "FAIL: refusal lacks: $1" >&2
    fails=$((fails + 1))
  }
}

run 1 "no run at all"
says "gh workflow run ci.yml --repo o/r --ref v1.2.3"
says "gh run rerun 42 --repo o/r --failed"
run 1 "green push run only" "push success tagsha"
run 1 "green pull_request run only" "pull_request success tagsha"
run 1 "red full run" "workflow_dispatch failure tagsha"
run 1 "cancelled full run" "schedule cancelled tagsha"
run 1 "full run still going" "workflow_dispatch null tagsha"
run 1 "full run on another commit" "workflow_dispatch success othersha"
run 0 "green manual run" "push failure tagsha" "workflow_dispatch success tagsha"
run 0 "green scheduled run" "schedule success tagsha"
FIX_API_DOWN=1 run 1 "GitHub unreachable" "schedule success tagsha"

if ((fails)); then
  echo "require-full-run_test: $fails failure(s)" >&2
  exit 1
fi
echo "require-full-run_test: all cases pass"
