#!/usr/bin/env bash
# Install Playwright's chromium and its system packages with a wall-clock
# limit and a retry on each half (#3343).
#
# `npx playwright install --with-deps chromium` has neither: on 2026-12-23 an
# apt mirror trickling at 22 kB/s held one job's install step for 17 minutes
# and the tests ran out of time. A socket timeout does not catch a trickle, so
# each attempt is bounded by GNU timeout.
#
# Run by .github/actions/playwright-chromium, after it restores the browser
# cache. Self-test: bash scripts/install-playwright-chromium_test.sh
set -euo pipefail

ROOT="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
ATTEMPTS="${PW_ATTEMPTS:-3}"
BROWSER_SECS="${PW_BROWSER_TIMEOUT:-120}"
DEPS_SECS="${PW_DEPS_TIMEOUT:-150}"
KILL_AFTER="${PW_KILL_AFTER:-10}"
PW="${PLAYWRIGHT_BIN:-$ROOT/node_modules/.bin/playwright}"
SUDO="${PW_SUDO-sudo}" # empty in the self-test

# timeout goes INSIDE sudo: an unprivileged timeout cannot signal root's apt,
# which would outlive the attempt and keep the dpkg lock.
as_root_bounded() {
  local secs="$1"
  shift
  ${SUDO:+"$SUDO" env "PATH=$PATH"} timeout -k "$KILL_AFTER" "$secs" "$@"
}

# A no-op when the restored cache already holds the revision this Playwright
# version wants; otherwise it downloads that revision.
install_browser() {
  timeout -k "$KILL_AFTER" "$BROWSER_SECS" "$PW" install chromium
}

install_deps() {
  as_root_bounded "$DEPS_SECS" "$PW" install-deps chromium
}

# A killed apt can leave dpkg half-configured, which fails every later apt run.
repair_dpkg() {
  as_root_bounded "$DEPS_SECS" dpkg --configure -a ||
    echo "::warning::dpkg --configure -a failed"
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
    echo "::warning::$label: attempt $i/$ATTEMPTS failed (exit $rc)"
    "$between"
  done
  return 1
}

launches() {
  (cd "$ROOT" && timeout -k "$KILL_AFTER" 60 node -e \
    "require('playwright-core').chromium.launch().then((b) => b.close())")
}

if ! retry "chromium download" install_browser; then
  echo "::error::chromium download failed $ATTEMPTS times"
  exit 1
fi

if ! retry "system packages" install_deps repair_dpkg; then
  # The runner image already carries chromium's libraries; what apt adds is
  # mostly fonts. If the browser starts, a slow mirror should not fail the PR.
  if ! launches; then
    echo "::error::system packages failed $ATTEMPTS times and chromium does not launch without them"
    exit 1
  fi
  echo "::warning::system packages not installed after $ATTEMPTS attempts; chromium launches, continuing with the runner image's fonts and libraries"
fi
