#!/usr/bin/env bash
# Behind `just test-integration` (#3433).
#
# Running this means you want a database, so it fails when a URL is missing
# instead of letting the suites skip and exit 0. A plain
# `go test -tags=integration` (what CI runs) keeps the skip.
#
# Usage: scripts/integration-test.sh [packages...]   (default ./internal/db/...)

set -euo pipefail

missing=""
[ -n "${DATABASE_URL:-}" ] || missing="DATABASE_URL"
[ -n "${DATABASE_URL_APP:-}" ] || missing="${missing:+$missing and }DATABASE_URL_APP"
if [ -n "$missing" ]; then
    cat >&2 <<MSG
================================================================
NO INTEGRATION TESTS RAN: $missing not set.
Without a database they would skip and still exit 0.

  just scratch-pg-up
  eval "\$(scripts/scratch-pg.sh env)"
================================================================
MSG
    exit 1
fi

[ "$#" -gt 0 ] || set -- ./internal/db/...
# -p 1: packages share one database.
exec go test -count=1 -tags=integration -race -p 1 "$@"
