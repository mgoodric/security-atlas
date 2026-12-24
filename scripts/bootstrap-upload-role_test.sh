#!/usr/bin/env bash
# Self-test for the upload step of deploy/docker/bootstrap/bootstrap.sh: the
# client gives up `admin` on every way out of that step, repeated signals
# included, and the exit status still says why the run ended. atlas-cli, psql
# and curl are stubs; the shell under test is $SH (default: sh).
#
# Run: bash scripts/bootstrap-upload-role_test.sh
# Exits non-zero if any case fails.

set -eu
set -m # each bootstrap run gets its own process group, as at a terminal

ROOT="$(cd "$(dirname "$0")/.." && pwd)"
BOOT="$ROOT/deploy/docker/bootstrap/bootstrap.sh"
SH="${SH:-sh}"

tmp="$(mktemp -d)"
trap 'rm -rf "$tmp"' EXIT
mkdir -p "$tmp/bin" "$tmp/repo" "$tmp/controls/example" "$tmp/cw"
: >"$tmp/controls/example/control.yaml"

cat >"$tmp/bin/atlas-cli" <<'EOF'
#!/bin/sh
case "$*" in
"bootstrap hash-password") cat >/dev/null; echo hash ;;
"oauth issue-client "*) echo "client_id: example-client"; echo "client_secret: example-secret" ;;
"oauth grant-role "*) : >"$STATE/admin" ;;
"oauth revoke-role "*)
    # Slow once the upload has begun, so a signal can arrive during it.
    if [ -e "$STATE/uploading" ]; then
        : >"$STATE/revoking"
        sleep 2
    fi
    rm -f "$STATE/admin"
    ;;
"controls upload "*)
    : >"$STATE/uploading"
    [ -z "${UPLOAD_STATUS:-}" ] || exit "$UPLOAD_STATUS"
    # Take a moment to stop, as a client with a request in flight does.
    trap 'kill "$nap" 2>/dev/null; : >"$STATE/stopping"; sleep 2; exit 1' TERM
    sleep 30 &
    nap=$!
    wait "$nap"
    ;;
esac
EOF
printf '#!/bin/sh\necho 0 | grep -v "^0$" || true\n' >"$tmp/bin/psql"
printf '#!/bin/sh\nexit 0\n' >"$tmp/bin/curl"
chmod +x "$tmp/bin/atlas-cli" "$tmp/bin/psql" "$tmp/bin/curl"

pass=0
fail=0
ok() { pass=$((pass + 1)); }
bad() { fail=$((fail + 1)); echo "FAIL: $1" >&2; }

# start NAME [VAR=value...] -> runs bootstrap.sh in the background; sets $boot
start() {
    STATE="$tmp/$1"
    shift
    mkdir -p "$STATE"
    env PATH="$tmp/bin:$PATH" STATE="$STATE" REPO_ROOT="$tmp/repo" \
        CONTROLS_DIR="$tmp/controls" CROSSWALKS_DIR="$tmp/cw" SOC2_CROSSWALK=none \
        ATLAS_DATA_DIR="$STATE/data" ATLAS_HTTP_URL=http://127.0.0.1:1 \
        DATABASE_URL=postgres://atlas@127.0.0.1:1/atlas \
        ATLAS_BOOTSTRAP_TENANT=00000000-0000-4000-8000-000000000009 \
        ATLAS_DEFAULT_USER_EMAIL=user@example.com \
        ATLAS_DEFAULT_USER_PASSWORD=example-password \
        "$@" "$SH" "$BOOT" >"$STATE/log" 2>&1 &
    boot=$!
}

await() {
    n=0
    while [ ! -e "$STATE/$1" ]; do
        n=$((n + 1))
        if [ "$n" -gt 100 ]; then
            echo "timed out waiting for $1; log:" >&2
            cat "$STATE/log" >&2
            exit 1
        fi
        sleep 0.1
    done
}

# check NAME WANT-STATUS -> waits for $boot; the role must be gone
check() {
    set +e
    wait "$boot"
    rc=$?
    set -e
    if [ "$rc" = "$2" ]; then ok; else bad "$1: exit $rc, want $2"; fi
    if [ ! -e "$STATE/admin" ]; then ok; else bad "$1: admin was not revoked"; fi
}

start failed UPLOAD_STATUS=3
check "failed upload" 3

start stopped
await uploading
kill -TERM "$boot"
check "one TERM" 143

start stopped-again
await uploading
kill -TERM "$boot"
await stopping
kill -TERM "$boot" # while the script waits for the upload to stop
await revoking
kill -TERM "$boot" # while the revoke runs
check "repeated TERM" 143

start interrupted-again
await uploading
kill -INT -- "-$boot" # Ctrl-C reaches the whole process group
await stopping
kill -INT -- "-$boot"
await revoking
kill -INT -- "-$boot"
check "repeated Ctrl-C" 130

start hung-up
await uploading
kill -HUP "$boot"
await stopping
kill -HUP "$boot"
check "repeated HUP" 129

echo "bootstrap-upload-role_test: $pass passed, $fail failed"
[ "$fail" -eq 0 ]
