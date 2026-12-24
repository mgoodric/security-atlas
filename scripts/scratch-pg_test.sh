#!/usr/bin/env bash
# Self-test for scripts/scratch-pg.sh (security-atlas#2033).
#
# Stands up a "foreign" cluster (standing in for another job's scratch
# DB) holding a sentinel row, then drives scratch-pg.sh into the two
# ways it used to clobber such a cluster and asserts it refuses and the
# sentinel survives:
#
#   1. port taken: SCRATCH_PG_PORT names the foreign cluster's port, so
#      our start cannot bind it (caught by the port probe, and with the
#      probe skipped, by the failed `pg_ctl start`).
#   2. stale port file: our own cluster is running, but its recorded
#      port points at the foreign cluster, so a naive script would
#      connect there and DROP DATABASE.
#
# Then a positive case: `up` on a free port migrates, and `down` stops
# only our cluster.
#
# Also (#3433): the binaries are found in Homebrew's keg when not on PATH,
# and a run that wanted a database but has none fails.
#
# Run: bash scripts/scratch-pg_test.sh
# The cluster cases are skipped when initdb/pg_ctl/psql are neither on PATH
# nor in Homebrew; the rest always run.

# SC2015: ok/bad always return 0, so `A && ok || bad` is a safe if/else.
# SC2016: the $$-quoted SQL literal is meant for psql, not the shell.
# shellcheck disable=SC2015,SC2016

set -euo pipefail

SCRIPTS="$(cd "$(dirname "$0")" && pwd -P)"
SCRIPT="$SCRIPTS/scratch-pg.sh"
RUNNER="$SCRIPTS/integration-test.sh"
WORK="$(mktemp -d "${TMPDIR:-/tmp}/scratch-pg-test.XXXXXX")"
WORK="$(cd "$WORK" && pwd -P)"
FOREIGN="$WORK/foreign"

HARMLESS=""
renpid=""
cleanup() {
    # A failing rename case can leave this server with no data directory.
    if [ -n "$renpid" ] && ps -ww -p "$renpid" -o command= 2>/dev/null | grep -F "$WORK" >/dev/null; then
        kill -INT "$renpid" 2>/dev/null || true
    fi
    [ -z "$HARMLESS" ] || { kill "$HARMLESS" && wait "$HARMLESS"; } 2>/dev/null || true
    pg_ctl -D "$FOREIGN" -m immediate -w stop >/dev/null 2>&1 || true
    pg_ctl -D "$WORK/mine/pgdata" -m immediate -w stop >/dev/null 2>&1 || true
    pg_ctl -D "$WORK/ren/pgdata" -m immediate -w stop >/dev/null 2>&1 || true
    pg_ctl -D "$WORK/renamed/pgdata" -m immediate -w stop >/dev/null 2>&1 || true
    rm -rf "${WORK:?}"
}
trap cleanup EXIT

pass=0
fail=0
ok() {
    echo "PASS: $1"
    pass=$((pass + 1))
}
bad() {
    echo "FAIL: $1"
    fail=$((fail + 1))
}

finish() {
    echo "scratch-pg_test: $pass passed, $fail failed"
    [ "$fail" -eq 0 ]
}

# --- No Postgres needed ---

# A PATH holding the basics and no Postgres binaries, on macOS or Linux.
SYSBIN="$WORK/sysbin"
mkdir "$SYSBIN"
for b in bash cat cksum cut dirname mkdir ps pwd rm rmdir sed seq sh; do
    ln -s "$(command -v "$b")" "$SYSBIN/$b"
done
BASH_BIN="$(command -v bash)"
no_pg() { PATH="$SYSBIN" SCRATCH_PG_BREW_PREFIXES="$WORK/nobrew" "$BASH_BIN" "$SCRIPT" "$@"; }

for c in up down; do
    if no_pg "$c" "$WORK/none" >"$WORK/none.out" 2>&1; then
        bad "no postgres: $c exited 0"
    else
        ok "no postgres: $c failed"
    fi
    grep 'brew install postgresql@16' "$WORK/none.out" >/dev/null &&
        ok "no postgres: $c says what to install" || bad "no postgres: $c has no install hint"
done
[ ! -e "$WORK/none" ] && ok "no postgres: nothing created" || bad "no postgres: DIR was created"

# A failed `env` must leave URLs that fail, not unset ones that skip.
(
    unset DATABASE_URL DATABASE_URL_APP
    eval "$(no_pg env "$WORK/none" 2>/dev/null)"
    case "${DATABASE_URL:-} ${DATABASE_URL_APP:-}" in
    *@127.0.0.1:1/*" "*@127.0.0.1:1/*) exit 0 ;;
    *) exit 1 ;;
    esac
) && ok "env failure: both URLs set to unreachable values" || bad "env failure: URLs not poisoned"

# The wrapper behind `just test-integration`, with a stub `go`.
mkdir "$WORK/stubgo"
printf '#!/bin/sh\necho "$@" >>"%s"\n' "$WORK/go.calls" >"$WORK/stubgo/go"
chmod +x "$WORK/stubgo/go"
run_suite() { # DATABASE_URL DATABASE_URL_APP [args...]
    local m=$1 a=$2
    shift 2
    DATABASE_URL="$m" DATABASE_URL_APP="$a" PATH="$WORK/stubgo:$PATH" bash "$RUNNER" "$@"
}
for urls in none migrate-only app-only; do
    m='' a=''
    [ "$urls" = migrate-only ] && m=x
    [ "$urls" = app-only ] && a=x
    if run_suite "$m" "$a" >"$WORK/run.out" 2>&1; then
        bad "integration run ($urls): exited 0"
    else
        ok "integration run ($urls): failed"
    fi
    grep 'NO INTEGRATION TESTS RAN' "$WORK/run.out" >/dev/null &&
        ok "integration run ($urls): says nothing ran" || bad "integration run ($urls): no message"
done
[ ! -e "$WORK/go.calls" ] && ok "integration run: go never called without a database" || bad "integration run: go was called"
run_suite x x >/dev/null 2>&1 && run_suite x x ./a ./b >/dev/null 2>&1 &&
    ok "integration run: passes with both URLs" || bad "integration run: failed with both URLs"
[ "$(cat "$WORK/go.calls" 2>/dev/null)" = "test -count=1 -tags=integration -race -p 1 ./internal/db/...
test -count=1 -tags=integration -race -p 1 ./a ./b" ] &&
    ok "integration run: default and given packages reach go test" || bad "integration run: wrong go test arguments"

# Version choice, with stub tools: PATH's initdb says 15.
stub_tools() { # DIR VERSION
    mkdir -p "$1"
    for b in initdb pg_ctl psql; do
        printf '#!/bin/sh\necho "%s (PostgreSQL) %s.4"\n' "$b" "$2" >"$1/$b"
        chmod +x "$1/$b"
    done
}
stub_tools "$WORK/pg15" 15
stub_tools "$WORK/brew16/opt/postgresql@16/bin" 16
pick() { # BREW_PREFIX PATH_DIR: prints the initdb chosen
    PATH="$2:$SYSBIN" SCRATCH_PG_BREW_PREFIXES="$1" "$BASH_BIN" -c \
        'set -euo pipefail; . "$1"; find_pg_tools; command -v initdb' _ "$SCRIPTS/pg-bin.sh"
}
got="$(pick "$WORK/brew16" "$WORK/pg15" 2>"$WORK/ver.err")"
[ "$got" = "$WORK/brew16/opt/postgresql@16/bin/initdb" ] &&
    ok "version: keg preferred over 15 on PATH" || bad "version: chose $got"
grep 'PostgreSQL 15 is on PATH' "$WORK/ver.err" >/dev/null &&
    ok "version: warning names 15" || bad "version: no warning with a keg"
got="$(pick "$WORK/nobrew" "$WORK/pg15" 2>"$WORK/ver.err")"
[ "$got" = "$WORK/pg15/initdb" ] && ok "version: no keg, 15 used" || bad "version: chose $got"
grep 'PostgreSQL 15 is on PATH, 16 is expected' "$WORK/ver.err" >/dev/null &&
    ok "version: no-keg warning names 15" || bad "version: no warning without a keg"
got="$(pick "$WORK/nobrew" "$WORK/brew16/opt/postgresql@16/bin" 2>"$WORK/ver.err")"
[ -n "$got" ] && [ ! -s "$WORK/ver.err" ] && ok "version: 16 on PATH is silent" || bad "version: warned about 16"

# --- Cluster cases ---

# shellcheck source=scripts/pg-bin.sh
. "$SCRIPTS/pg-bin.sh"
if ! find_pg_tools; then
    echo "SKIP: cluster cases (no initdb/pg_ctl/psql on PATH or in Homebrew)"
    finish
    exit
fi

# Keg lookup: a fake Homebrew prefix whose postgresql@16/bin is the real one.
# pg_ctl must come from it, since SYSBIN has none.
mkdir -p "$WORK/brew/opt/postgresql@16" "$WORK/keg"
for b in initdb pg_ctl psql; do ln -s "$(command -v "$b")" "$WORK/keg/$b"; done
ln -s "$WORK/keg" "$WORK/brew/opt/postgresql@16/bin"
# With a PG_VERSION present, `down` runs the keg's pg_ctl.
mkdir -p "$WORK/kegdir/pgdata" && : >"$WORK/kegdir/pgdata/PG_VERSION"
if PATH="$SYSBIN" SCRATCH_PG_BREW_PREFIXES="$WORK/brew" "$BASH_BIN" "$SCRIPT" down "$WORK/kegdir" >"$WORK/keg.out" 2>&1; then
    ok "keg: found postgresql@16 when not on PATH"
else
    bad "keg: not found"
    cat "$WORK/keg.out"
fi

free_port() {
    local p
    for p in $(seq 57000 57999); do
        if ! (exec 3<>"/dev/tcp/127.0.0.1/$p") 2>/dev/null; then
            echo "$p"
            return
        fi
    done
    return 1
}

# The foreign cluster: a database named `atlas` with a sentinel row.
FPORT="$(free_port)"
initdb -D "$FOREIGN" -U postgres --auth=trust >/dev/null
pg_ctl -D "$FOREIGN" -l "$WORK/foreign.log" -w \
    -o "-p $FPORT -c listen_addresses=127.0.0.1 -k $WORK" start >/dev/null
FURL="postgres://postgres@127.0.0.1:$FPORT"
psql -q -X "$FURL/postgres" -c 'CREATE DATABASE atlas'
psql -q -X "$FURL/atlas" -c 'CREATE TABLE sentinel(v text); INSERT INTO sentinel VALUES ($$alive$$)'

sentinel_alive() {
    [ "$(psql -X -At "$FURL/atlas" -c 'SELECT v FROM sentinel' 2>/dev/null)" = alive ]
}

# --- Case 1: forced port is taken by the foreign cluster ---
if SCRATCH_PG_PORT="$FPORT" bash "$SCRIPT" up "$WORK/mine" >"$WORK/case1.out" 2>&1; then
    bad "case 1: up exited 0 with the port held by a foreign cluster"
else
    ok "case 1: up refused (port held by a foreign cluster)"
fi
if sentinel_alive; then ok "case 1: foreign atlas DB intact"; else bad "case 1: foreign atlas DB was touched"; fi
grep -q 'DROP\|migrated' "$WORK/case1.out" && bad "case 1: SQL ran after the failed start" || ok "case 1: no SQL ran"

# --- Case 1b: the probe misses (a race), so pg_ctl start itself fails ---
if SCRATCH_PG_NO_PROBE=1 SCRATCH_PG_PORT="$FPORT" bash "$SCRIPT" up "$WORK/mine" >"$WORK/case1b.out" 2>&1; then
    bad "case 1b: up exited 0 after pg_ctl start failed"
else
    ok "case 1b: up refused (pg_ctl start failed)"
fi
grep -q 'pg_ctl start failed' "$WORK/case1b.out" &&
    ok "case 1b: refusal names the failed start" || bad "case 1b: refusal message missing"
if sentinel_alive; then ok "case 1b: foreign atlas DB intact"; else bad "case 1b: foreign atlas DB was touched"; fi

# --- Positive case: up on a free port ---
if bash "$SCRIPT" up "$WORK/mine" >"$WORK/up.out" 2>&1; then
    ok "up: migrated on a free port"
else
    bad "up: failed on a free port"
    cat "$WORK/up.out"
fi
grep -q "^export DATABASE_URL_APP='postgres://atlas_app@127.0.0.1:" "$WORK/up.out" &&
    ok "up: printed DATABASE_URL_APP" || bad "up: no DATABASE_URL_APP line"
MYPORT="$(cat "$WORK/mine/port")"
[ "$MYPORT" != "$FPORT" ] && ok "up: chose a port other than the foreign one" || bad "up: reused the foreign port"

# --- Case 2: our cluster runs, but the port file points at the foreign one ---
echo "$FPORT" >"$WORK/mine/port"
if bash "$SCRIPT" up "$WORK/mine" >"$WORK/case2.out" 2>&1; then
    bad "case 2: up exited 0 against a foreign data_directory"
else
    ok "case 2: up refused (data_directory mismatch)"
fi
grep -q 'not ours\|not the cluster' "$WORK/case2.out" &&
    ok "case 2: refusal names the data_directory check" || bad "case 2: refusal message missing"
if sentinel_alive; then ok "case 2: foreign atlas DB intact"; else bad "case 2: foreign atlas DB was dropped"; fi
echo "$MYPORT" >"$WORK/mine/port"

# --- down deletes nothing when the server did not stop ---
mkdir "$WORK/nostop"
printf '#!/bin/sh\ncase " $* " in *" stop "*) exit 1 ;; esac\nexec "%s" "$@"\n' \
    "$(command -v pg_ctl)" >"$WORK/nostop/pg_ctl"
chmod +x "$WORK/nostop/pg_ctl"
if PATH="$WORK/nostop:$PATH" bash "$SCRIPT" down "$WORK/mine" >"$WORK/nostop.out" 2>&1; then
    bad "failed stop: down exited 0"
else
    ok "failed stop: down failed"
fi
grep 'nothing was deleted' "$WORK/nostop.out" >/dev/null &&
    ok "failed stop: says nothing was deleted" || bad "failed stop: no message"
[ -f "$WORK/mine/pgdata/PG_VERSION" ] && [ -f "$WORK/mine/port" ] &&
    pg_ctl -D "$WORK/mine/pgdata" status >/dev/null 2>&1 &&
    ok "failed stop: data directory and server intact" || bad "failed stop: our cluster was damaged"

# --- a stale postmaster.pid: down cleans up and signals nothing ---
stale_dir() { # DIR PID
    mkdir -p "$1/pgdata"
    echo 16 >"$1/pgdata/PG_VERSION"
    echo "$2" >"$1/pgdata/postmaster.pid"
}
sleep 0 &
dead=$!
wait "$dead"
stale_dir "$WORK/dead" "$dead"
bash "$SCRIPT" down "$WORK/dead" >"$WORK/dead.out" 2>&1 && [ ! -e "$WORK/dead" ] &&
    ok "stale pid (dead): down cleaned up" || bad "stale pid (dead): down did not clean up"

# Job control, or the background process would ignore SIGINT, which is what
# `pg_ctl stop -m fast` sends, and survive for the wrong reason.
set -m
sleep 300 &
HARMLESS=$!
set +m
stale_dir "$WORK/reused" "$HARMLESS"
bash "$SCRIPT" down "$WORK/reused" >"$WORK/reused.out" 2>&1 && [ ! -e "$WORK/reused" ] &&
    ok "stale pid (reused): down cleaned up" || bad "stale pid (reused): down did not clean up"
sleep 1
kill -0 "$HARMLESS" 2>/dev/null &&
    ok "stale pid (reused): the other process is alive" || bad "stale pid (reused): the other process was killed"

# An empty pid file proves nothing either way: refuse, and say what to do.
stale_dir "$WORK/corrupt" ""
if bash "$SCRIPT" down "$WORK/corrupt" >"$WORK/corrupt.out" 2>&1; then
    bad "corrupt pid: down exited 0"
else
    ok "corrupt pid: down refused"
fi
grep 'To recover' "$WORK/corrupt.out" >/dev/null && [ -f "$WORK/corrupt/pgdata/PG_VERSION" ] &&
    ok "corrupt pid: says how to recover, deleted nothing" || bad "corrupt pid: no recovery hint"

# --- our server, started under another path: signal and delete nothing ---
if bash "$SCRIPT" up "$WORK/ren" >"$WORK/ren.out" 2>&1; then
    ok "renamed: started a cluster"
else
    bad "renamed: up failed"
    cat "$WORK/ren.out"
fi
read -r renpid <"$WORK/ren/pgdata/postmaster.pid"
mv "$WORK/ren" "$WORK/renamed"
if bash "$SCRIPT" down "$WORK/renamed" >"$WORK/renamed.out" 2>&1; then
    bad "renamed: down exited 0"
else
    ok "renamed: down refused"
fi
grep 'To recover' "$WORK/renamed.out" >/dev/null &&
    ok "renamed: says how to recover" || bad "renamed: no recovery hint"
[ -f "$WORK/renamed/pgdata/PG_VERSION" ] && ok "renamed: data directory intact" || bad "renamed: data deleted"
sleep 1
kill -0 "$renpid" 2>/dev/null && ok "renamed: server still running" || bad "renamed: server was signalled"
pg_ctl -D "$WORK/renamed/pgdata" -m fast -w stop >/dev/null 2>&1 &&
    ok "renamed: stopped our server" || bad "renamed: could not stop our server"

# --- down stops only our cluster ---
bash "$SCRIPT" down "$WORK/mine" >/dev/null 2>&1
[ ! -d "$WORK/mine/pgdata" ] && ok "down: removed our data directory" || bad "down: data directory left behind"
if sentinel_alive; then ok "down: foreign cluster still serving"; else bad "down: foreign cluster affected"; fi

finish
