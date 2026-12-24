# shellcheck shell=bash
# Sourced by scratch-pg.sh and scratch-pg_test.sh (#3433).
#
# find_pg_tools puts initdb, pg_ctl and psql on PATH. Homebrew's
# postgresql@16 is keg-only, so it is installed but not on PATH. That keg is
# preferred when PATH's initdb is another major version; with no keg, the
# tools on PATH are used with a warning. Returns 1, leaving PATH alone, when
# the tools are in neither place.
#
# SCRATCH_PG_BREW_PREFIXES (space-separated) replaces the Homebrew prefixes
# searched; the self-test uses it.

have_pg_tools() {
    command -v initdb >/dev/null 2>&1 &&
        command -v pg_ctl >/dev/null 2>&1 &&
        command -v psql >/dev/null 2>&1
}

find_pg_tools() {
    local prefix bin found=""
    if have_pg_tools; then
        # The server's version; a newer psql (libpq) on PATH is fine.
        found="$(initdb --version 2>/dev/null |
            sed -n 's/^initdb (PostgreSQL) \([0-9][0-9]*\).*/\1/p')" || found=""
        found="${found:-unknown}"
        [ "$found" = 16 ] && return 0
    fi
    for prefix in ${SCRATCH_PG_BREW_PREFIXES-${HOMEBREW_PREFIX:-} /opt/homebrew /usr/local}; do
        bin="$prefix/opt/postgresql@16/bin"
        if [ -x "$bin/initdb" ] && [ -x "$bin/pg_ctl" ] && [ -x "$bin/psql" ]; then
            [ -z "$found" ] ||
                echo "warning: PostgreSQL $found is on PATH; using postgresql@16 from $bin" >&2
            export PATH="$bin:$PATH"
            return 0
        fi
    done
    [ -n "$found" ] || return 1
    echo "warning: PostgreSQL $found is on PATH, 16 is expected, and there is no postgresql@16 keg" >&2
}
