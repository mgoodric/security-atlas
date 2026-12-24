# shellcheck shell=bash
# Sourced by scratch-pg.sh and scratch-pg_test.sh (#3433).
#
# find_pg_tools puts initdb, pg_ctl and psql on PATH. Homebrew's
# postgresql@16 is keg-only, so it is installed but not on PATH. Returns 1,
# leaving PATH alone, when the tools are on neither.
#
# SCRATCH_PG_BREW_PREFIXES (space-separated) replaces the Homebrew prefixes
# searched; the self-test uses it.

have_pg_tools() {
    command -v initdb >/dev/null 2>&1 &&
        command -v pg_ctl >/dev/null 2>&1 &&
        command -v psql >/dev/null 2>&1
}

find_pg_tools() {
    have_pg_tools && return 0
    local prefix bin
    for prefix in ${SCRATCH_PG_BREW_PREFIXES-${HOMEBREW_PREFIX:-} /opt/homebrew /usr/local}; do
        bin="$prefix/opt/postgresql@16/bin"
        if [ -x "$bin/initdb" ] && [ -x "$bin/pg_ctl" ] && [ -x "$bin/psql" ]; then
            export PATH="$bin:$PATH"
            return 0
        fi
    done
    return 1
}
