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
if [[ "$args" == "workflow run ci.yml --repo o/r --ref v1.2.3" ]]; then
  [[ -z "${FIX_START_FAILS:-}" ]] || exit 1
  echo start >>"$FIX_DIR/started"
  exit 0
fi
case "$args" in
  *"/commits/refs/tags/v1.2.3"*) json='{"sha":"tagsha"}' ;;
  *"/workflows/ci.yml/runs?head_sha=tagsha"*)
    # FIX_DIR/answer.<n> answers the n-th listing; the last one repeats.
    n=$(($(cat "$FIX_DIR/n" 2>/dev/null || echo 0) + 1))
    echo "$n" >"$FIX_DIR/n"
    while [[ ! -f "$FIX_DIR/answer.$n" ]]; do n=$((n - 1)); done
    json="$(cat "$FIX_DIR/answer.$n")"
    [[ "$json" != down ]] || { echo "stub gh: HTTP 502" >&2; exit 1; }
    ;;
  *) echo "stub gh: unexpected: $args" >&2; exit 1 ;;
esac
jq -r "$jqf" <<<"$json"
STUB
chmod +x "$TMP/gh"

fails=0
# Runs are "event conclusion sha [minute]"; conclusion "running" is unfinished.
listing() { # <run> ...
  local json="" r e c s m st concl
  for r in "$@"; do
    read -r e c s m <<<"$r"
    st=completed concl="\"$c\""
    [[ "$c" != running ]] || { st=in_progress concl=null; }
    json+="{\"event\":\"$e\",\"status\":\"$st\",\"conclusion\":$concl,\"head_sha\":\"$s\",\"run_started_at\":\"2026-01-01T00:${m:-00}:00Z\",\"html_url\":\"u\"},"
  done
  echo "{\"workflow_runs\":[${json%,}]}"
}
# Each `then_` adds what the next listing answers.
given() {
  rm -rf "$TMP/fix"
  mkdir "$TMP/fix"
  answers=0
  then_ "$@"
}
then_() {
  answers=$((answers + 1))
  if [[ "${1:-}" == down ]]; then echo down; else listing "$@"; fi >"$TMP/fix/answer.$answers"
}
check() { # <expected exit> <label>
  local rc=0
  rm -f "$TMP/fix/n" "$TMP/fix/started"
  FIX_DIR="$TMP/fix" PATH="$TMP:$PATH" REPO=o/r TAG=v1.2.3 POLL_SECONDS=0 \
    GITHUB_SHA="${BUILT_SHA:-tagsha}" GITHUB_RUN_ID=42 GITHUB_STEP_SUMMARY="" bash "$SCRIPT" >"$TMP/out" 2>&1 || rc=$?
  if [[ "$rc" != "$1" ]]; then
    echo "FAIL: $2: exit $rc, want $1" >&2
    cat "$TMP/out" >&2
    fails=$((fails + 1))
  fi
}
run() { # <expected exit> <label> <run> ... : one listing, check-only unless set
  local want="$1" label="$2"
  shift 2
  given "$@"
  check "$want" "$label"
}
starts() { # <expected number of starts> <label>
  local n=0
  [[ ! -f "$TMP/fix/started" ]] || n=$(wc -l <"$TMP/fix/started")
  if ((n != $1)); then
    echo "FAIL: $2: $n full runs started, want $1" >&2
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
says "latest"
says "gh workflow run ci.yml --repo o/r --ref v1.2.3"
says "gh run rerun 42 --repo o/r --failed"
says "If the full run is red:"
says "There is no full run on it."
starts 0 "check-only never starts a run"
run 1 "green push run only" "push success tagsha"
run 1 "green pull_request run only" "pull_request success tagsha"
run 1 "red full run" "workflow_dispatch failure tagsha"
says "The newest full run is failure: u"
run 1 "cancelled full run" "schedule cancelled tagsha"
run 1 "full run still going" "workflow_dispatch running tagsha"
says "has not finished"
run 1 "full run on another commit" "workflow_dispatch success othersha"
run 0 "green manual run" "push failure tagsha" "workflow_dispatch success tagsha"
run 0 "green scheduled run" "schedule success tagsha"
run 1 "newer red beats older green" "schedule failure tagsha 20" "workflow_dispatch success tagsha 10"
run 0 "newer green beats older red" "workflow_dispatch success tagsha 20" "schedule failure tagsha 10"
run 1 "newer unfinished beats older green" "workflow_dispatch success tagsha 10" "schedule running tagsha 20"
BUILT_SHA=oldsha run 1 "tag moved since this run started" "schedule success tagsha"
says "points at tagsha, but this run builds oldsha"
FIX_API_DOWN=1 run 1 "GitHub unreachable" "schedule success tagsha"

export WAIT=1
run 1 "waiting only: no run is refused at once"
starts 0 "waiting without START never starts a run"
given "workflow_dispatch running tagsha"
then_ "workflow_dispatch success tagsha"
check 0 "waits for a running full run"
given "workflow_dispatch running tagsha"
then_ "workflow_dispatch failure tagsha"
check 1 "waited run ends red"
says "The newest full run is failure: u"
given "schedule running tagsha 20" "workflow_dispatch success tagsha 10"
then_ "schedule failure tagsha 20" "workflow_dispatch success tagsha 10"
check 1 "newer run over an older green ends red"

export START=1
given
then_
then_ "workflow_dispatch running tagsha"
then_ "workflow_dispatch success tagsha"
check 0 "starts a run, waits, passes"
starts 1 "started once although it was slow to appear"
run 0 "green run present" "schedule success tagsha"
starts 0 "no second run when one is green"
run 1 "red run present" "schedule failure tagsha"
starts 0 "a red run is not replaced by a new one"
FIX_START_FAILS=1 run 1 "start fails"
says "Starting a full run failed."
given down
then_ "schedule success tagsha"
check 0 "one failed call while waiting is retried"
run 1 "GitHub stays down" down
says "GitHub could not be asked"
WAIT_SECONDS=0 run 1 "full run never finishes" "schedule running tagsha"
says "Gave up after 0s."
WAIT_SECONDS=0 run 1 "started run never appears"
says "has not appeared"
unset WAIT START

if ((fails)); then
  echo "require-full-run_test: $fails failure(s)" >&2
  exit 1
fi
echo "require-full-run_test: all cases pass"
