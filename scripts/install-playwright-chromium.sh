#!/usr/bin/env bash
# Install Playwright's chromium and its system packages with a wall-clock
# limit and a retry on each half (#3343).
#
# `npx playwright install --with-deps chromium` has neither: on 2026-12-23 an
# apt mirror trickling at 22 kB/s held one job's install step for 17 minutes
# and the tests ran out of time. A socket timeout does not catch a trickle, so
# each attempt is bounded by timeout.
#
# Worst case with the defaults, kill grace included: download 3x(90+5), apt
# 3x(120+5), cleanup and repair 3x(2+20+5), launch check 30+5 = 776s. The step
# that runs this has 16 minutes (960s). Keep the sum under 780 when changing a
# limit. The cache restore shares those minutes, and its 3-minute limit
# (SEGMENT_DOWNLOAD_TIMEOUT_MINS) applies to each 128 MB segment, not to the
# whole restore: a slow restore of several segments can take longer than that.
#
# Run by .github/actions/playwright-chromium, after it restores the browser
# cache. Self-test: bash scripts/install-playwright-chromium_test.sh
set -euo pipefail

ROOT="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
ATTEMPTS="${PW_ATTEMPTS:-3}"
BROWSER_SECS="${PW_BROWSER_TIMEOUT:-90}"
DEPS_SECS="${PW_DEPS_TIMEOUT:-120}"
REPAIR_SECS="${PW_REPAIR_TIMEOUT:-20}"
LAUNCH_SECS="${PW_LAUNCH_TIMEOUT:-30}"
KILL_AFTER="${PW_KILL_AFTER:-5}"
TERM_GRACE="${PW_TERM_GRACE:-2}"
PW="${PLAYWRIGHT_BIN:-$ROOT/node_modules/.bin/playwright}"
SUDO="${PW_SUDO-sudo}" # a stub in the self-test

# A workflow command is only parsed at the start of a line, and a cut-off apt
# can leave one unfinished.
annotate() {
  printf '\n::%s::%s\n' "$1" "$2"
}

as_root() {
  ${SUDO:+"$SUDO" env "PATH=$PATH"} "$@"
}

# timeout goes INSIDE sudo: an unprivileged timeout cannot signal root's apt,
# which would outlive the attempt and keep the dpkg lock.
as_root_bounded() {
  local secs="$1"
  shift
  as_root timeout -k "$KILL_AFTER" "$secs" "$@"
}

# A no-op when the restored cache already holds the revision this Playwright
# version wants; otherwise it downloads that revision.
install_browser() {
  timeout -k "$KILL_AFTER" "$BROWSER_SECS" "$PW" install chromium
}

install_deps() {
  as_root_bounded "$DEPS_SECS" "$PW" install-deps chromium
}

# timeout does not reach everything: apt starts dpkg in its own session, and a
# grandchild that ignores TERM can outlive the attempt (uutils timeout, as on
# Ubuntu 26.04, sends the -k KILL to its direct child only). Kill both by
# name, so neither keeps running or holds a lock into the next attempt. This
# does not cover a maintainer script dpkg had started (it holds no dpkg lock)
# or a process in uninterruptible sleep.
stop_apt() {
  # pkill exits 1 when nothing matches: nothing to wait for.
  as_root pkill -TERM -x 'apt-get|dpkg' || return 0
  sleep "$TERM_GRACE"
  as_root pkill -KILL -x 'apt-get|dpkg' || true
}

# A killed apt can leave dpkg half-configured, which fails every later apt run.
repair_dpkg() {
  stop_apt
  as_root_bounded "$REPAIR_SECS" dpkg --configure -a ||
    annotate warning "dpkg --configure -a failed"
}

# retry <label> <attempt-function> [<between-attempts-function>]
retry() {
  local label="$1" attempt="$2" between="${3:-true}" i rc
  for ((i = 1; i <= ATTEMPTS; i++)); do
    echo "$label: attempt $i/$ATTEMPTS"
    rc=0
    "$attempt" || rc=$?
    [[ "$rc" -eq 0 ]] && return 0
    # 124 = stopped by timeout, 137 = had to be killed.
    annotate warning "$label: attempt $i/$ATTEMPTS failed (exit $rc)"
    "$between"
  done
  return 1
}

launches() {
  (cd "$ROOT" && timeout -k "$KILL_AFTER" "$LAUNCH_SECS" node -e \
    "require('playwright-core').chromium.launch().then((b) => b.close())")
}

if ! retry "chromium download" install_browser; then
  annotate error "chromium download failed $ATTEMPTS times"
  exit 1
fi

deps_installed=1
retry "system packages" install_deps repair_dpkg || deps_installed=0

# Run every time: a damaged cached browser is otherwise first seen as failing
# tests. When apt failed it also decides the step: the runner image already
# carries chromium's libraries and what apt adds is mostly fonts, so a slow
# mirror should not fail the PR if the browser starts.
echo "chromium launch check"
if ! launches; then
  if [[ "$deps_installed" -eq 1 ]]; then
    annotate error "chromium does not launch. The cached browser may be damaged: re-run first; if it fails again, delete the playwright-chromium-* Actions cache"
  else
    annotate error "system packages failed $ATTEMPTS times and chromium does not launch without them"
  fi
  exit 1
fi
echo "chromium launches"

if [[ "$deps_installed" -eq 0 ]]; then
  annotate warning "system packages not installed after $ATTEMPTS attempts; chromium launches, continuing with the runner image's fonts and libraries"
fi
