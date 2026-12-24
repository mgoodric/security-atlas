#!/usr/bin/env bash
# Self-test for install-playwright-chromium.sh. Stubs playwright, dpkg, node,
# sudo and pkill; needs timeout (preinstalled on Linux, `brew install
# coreutils` on macOS).
set -euo pipefail

SCRIPT="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)/install-playwright-chromium.sh"
TMP="$(mktemp -d)"
trap 'rm -rf "$TMP"' EXIT
mkdir "$TMP/bin"

# STALL_BROWSER / STALL_DEPS: how many calls of that kind hang before one works.
# The hang is a grandchild, like apt under playwright, and records its pid. It
# leaves a line unfinished, as a cut-off apt does. With IGNORE_TERM the process
# timeout started hangs itself and ignores the first signal. It is that process
# and not a grandchild: uutils timeout (Ubuntu 26.04) sends the -k KILL to its
# direct child only.
cat >"$TMP/bin/playwright" <<'STUB'
#!/usr/bin/env bash
echo "playwright $*" >>"$STATE/calls"
case "$1" in
  install) stalls="${STALL_BROWSER:-0}" ;;
  install-deps) stalls="${STALL_DEPS:-0}" ;;
esac
n=$(grep -c "^playwright $1 " "$STATE/calls")
if [ "$n" -le "$stalls" ]; then
  printf 'Reading package lists...'
  if [ -n "${IGNORE_TERM:-}" ]; then
    trap '' TERM
    echo $$ >>"$STATE/pids"
    exec sleep 20
  fi
  sleep 20 &
  echo $! >>"$STATE/pids"
  wait
fi
STUB
cat >"$TMP/bin/dpkg" <<'STUB'
#!/usr/bin/env bash
echo "dpkg $*" >>"$STATE/calls"
STUB
# Real pkill would signal this machine's processes.
cat >"$TMP/bin/pkill" <<'STUB'
#!/usr/bin/env bash
echo "pkill $*" >>"$STATE/calls"
STUB
# Records what it was asked to run as root, then runs it.
cat >"$TMP/bin/sudo" <<'STUB'
#!/usr/bin/env bash
echo "sudo $*" >>"$STATE/calls"
exec "$@"
STUB
cat >"$TMP/bin/node" <<'STUB'
#!/usr/bin/env bash
echo "launch" >>"$STATE/calls"
exit "${LAUNCH_EXIT:-0}"
STUB
chmod +x "$TMP/bin/"*

FAILED=0
fail() {
  echo "FAIL: $1"
  FAILED=1
}

# run <name> <expected-exit> [VAR=value ...]
run() {
  local name="$1" want="$2" got=0
  shift 2
  STATE="$TMP/$name"
  mkdir "$STATE"
  : >"$STATE/calls"
  : >"$STATE/pids"
  env "$@" STATE="$STATE" PATH="$TMP/bin:$PATH" PW_SUDO="$TMP/bin/sudo" PLAYWRIGHT_BIN="$TMP/bin/playwright" \
    PW_BROWSER_TIMEOUT=3 PW_DEPS_TIMEOUT=3 PW_REPAIR_TIMEOUT=3 PW_KILL_AFTER=1 PW_TERM_GRACE=0 \
    bash "$SCRIPT" >"$STATE/out" 2>&1 || got=$?
  [[ "$got" == "$want" ]] || {
    fail "$name: exit $got, want $want"
    cat "$STATE/out"
  }
  if grep -E '.::(warning|error)::' "$STATE/out" >/dev/null; then
    fail "$name: workflow command not at the start of a line"
  fi
  # A signalled child can take a moment to disappear.
  local pid tries
  while read -r pid; do
    for ((tries = 0; tries < 20; tries++)); do
      kill -0 "$pid" 2>/dev/null || break
      sleep 0.1
    done
    if kill -0 "$pid" 2>/dev/null; then fail "$name: stalled child $pid survived"; fi
  done <"$STATE/pids"
}

# within <name> <started-at> — the stalled child sleeps 20s. timeout's exit
# status does not show whether it was killed or finished by itself; time does.
within() {
  local took=$((SECONDS - $2))
  [[ "$took" -lt 15 ]] || fail "$1: took ${took}s, so the child was not killed"
}

# calls <name> <pattern> <expected-count>
calls() {
  local got
  got=$(grep -c "$2" "$TMP/$1/calls" || true)
  [[ "$got" == "$3" ]] || fail "$1: '$2' ran $got times, want $3"
}

# Which implementation the bounds rest on differs between runners.
timeout --version | head -n 1

run healthy 0
calls healthy "^playwright install chromium" 1
calls healthy "^playwright install-deps chromium" 1
calls healthy "^dpkg" 0
calls healthy "^pkill" 0
calls healthy "^launch" 1

run healthy-apt-browser-broken 1 LAUNCH_EXIT=1
grep "::error::chromium does not launch. The cached browser" \
  "$TMP/healthy-apt-browser-broken/out" >/dev/null ||
  fail "healthy-apt-browser-broken: no error"

run download-stalls-once 0 STALL_BROWSER=1
calls download-stalls-once "^playwright install chromium" 2

run download-always-stalls 1 STALL_BROWSER=9
calls download-always-stalls "^playwright install chromium" 3
calls download-always-stalls "^playwright install-deps" 0

started=$SECONDS
run download-ignores-term 0 STALL_BROWSER=1 IGNORE_TERM=1
within download-ignores-term "$started"
calls download-ignores-term "^playwright install chromium" 2

run apt-stalls-once 0 STALL_DEPS=1
calls apt-stalls-once "^playwright install-deps" 2
calls apt-stalls-once "^dpkg --configure -a" 1
calls apt-stalls-once "^pkill -TERM -x apt-get|dpkg$" 1
calls apt-stalls-once "^pkill -KILL -x apt-get|dpkg$" 1
calls apt-stalls-once "^launch" 1

started=$SECONDS
run apt-ignores-term 0 STALL_DEPS=1 IGNORE_TERM=1
within apt-ignores-term "$started"
calls apt-ignores-term "^playwright install-deps" 2

run apt-always-stalls-browser-works 0 STALL_DEPS=9
calls apt-always-stalls-browser-works "^playwright install-deps" 3
# Cleanup also follows the last attempt.
calls apt-always-stalls-browser-works "^pkill -KILL" 3
calls apt-always-stalls-browser-works "^dpkg --configure -a" 3
calls apt-always-stalls-browser-works "^launch" 1
# apt, its repair and its cleanup run as root, with timeout inside sudo.
calls apt-always-stalls-browser-works "^sudo env PATH=.* timeout -k .* install-deps chromium$" 3
calls apt-always-stalls-browser-works "^sudo env PATH=.* timeout -k .* dpkg --configure -a$" 3
calls apt-always-stalls-browser-works "^sudo env PATH=.* pkill " 6
grep "^::warning::system packages not installed" "$TMP/apt-always-stalls-browser-works/out" >/dev/null ||
  fail "apt-always-stalls-browser-works: no warning"

run apt-always-stalls-browser-broken 1 STALL_DEPS=9 LAUNCH_EXIT=1

[[ "$FAILED" -eq 0 ]] || exit 1
echo "PASS: install-playwright-chromium"
