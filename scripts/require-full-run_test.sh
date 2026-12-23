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
# Runs are "event conclusion sha [minute]"; conclusion "running" is unfinished.
run() { # <expected exit> <label> <run> ...
  local want="$1" label="$2" rc=0 json="" r e c s m st
  shift 2
  for r in "$@"; do
    read -r e c s m <<<"$r"
    st=completed
    [[ "$c" != running ]] || st=in_progress
    json+="{\"event\":\"$e\",\"status\":\"$st\",\"conclusion\":\"$c\",\"head_sha\":\"$s\",\"updated_at\":\"2026-01-01T00:${m:-00}:00Z\",\"html_url\":\"u\"},"
  done
  FIX_RUNS="{\"workflow_runs\":[${json%,}]}" PATH="$TMP:$PATH" REPO=o/r TAG=v1.2.3 \
    GITHUB_SHA="${BUILT_SHA:-tagsha}" GITHUB_RUN_ID=42 GITHUB_STEP_SUMMARY="" bash "$SCRIPT" >"$TMP/out" 2>&1 || rc=$?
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
says "gh release edit <previous tag> --latest --repo o/r"
says "gh workflow run ci.yml --repo o/r --ref v1.2.3"
says "gh run rerun 42 --repo o/r --failed"
says "If the full run is red:"
says "No full run has finished on it."
run 1 "green push run only" "push success tagsha"
run 1 "green pull_request run only" "pull_request success tagsha"
run 1 "red full run" "workflow_dispatch failure tagsha"
says "The newest finished full run is failure: u"
run 1 "cancelled full run" "schedule cancelled tagsha"
run 1 "full run still going" "workflow_dispatch running tagsha"
run 1 "full run on another commit" "workflow_dispatch success othersha"
run 0 "green manual run" "push failure tagsha" "workflow_dispatch success tagsha"
run 0 "green scheduled run" "schedule success tagsha"
run 1 "newer red beats older green" "schedule failure tagsha 20" "workflow_dispatch success tagsha 10"
run 0 "newer green beats older red" "workflow_dispatch success tagsha 20" "schedule failure tagsha 10"
run 0 "an unfinished run does not decide" "workflow_dispatch success tagsha 10" "schedule running tagsha 20"
BUILT_SHA=oldsha run 1 "tag moved since this run started" "schedule success tagsha"
says "points at tagsha, but this run builds oldsha"
FIX_API_DOWN=1 run 1 "GitHub unreachable" "schedule success tagsha"

if ((fails)); then
  echo "require-full-run_test: $fails failure(s)" >&2
  exit 1
fi
echo "require-full-run_test: all cases pass"
