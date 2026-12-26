#!/bin/sh
# shellcheck disable=SC2154 # _value, _url and _want are assigned by eval
# security-atlas — passwords for the bundled Postgres (security-atlas#3505).
#
# Mounted into the postgres service, with two uses:
#
#   (no argument)  the postgres image runs it once, on a new volume, after
#                  01-roles.sql: it gives atlas_migrate its password.
#   upgrade        on a volume that still trusts the network, run through
#                  require-db-passwords.sh, which passes it the values from .env.
#   upgrade external
#                  the same when DATABASE_URL_MIGRATE names another server:
#                  only the superuser password is set.
#
# A password reaches psql on stdin or in its environment, never on a command
# line. The image may source this file instead of running it, so the first
# use sets no shell options and never exits.

atlas_psql() {
    psql -X -q -w -v ON_ERROR_STOP=1 -U postgres -d "${POSTGRES_DB:-security_atlas}" "$@"
}

atlas_has_role() {
    [ "$(atlas_psql -tAc "SELECT 1 FROM pg_roles WHERE rolname = '$1'")" = "1" ]
}

# atlas_set_password ROLE ENV_NAME
atlas_set_password() {
    atlas_psql <<SQL
SET log_statement = 'none';
SET log_min_error_statement = 'panic';
\getenv pw $2
ALTER ROLE $1 PASSWORD :'pw';
SQL
}

die() {
    echo "atlas-passwords: $*" >&2
    exit 1
}

check_password() { # ENV_NAME
    eval "_value=\${$1-}"
    case $_value in
        '') die "$1 is empty; set it in .env. Nothing was changed." ;;
        *CHANGE_ME*) die "$1 is still the placeholder; set it in .env. Nothing was changed." ;;
    esac
}

# check_url URL_NAME ROLE ENV_NAME — the URL must sign ROLE in with ENV_NAME.
check_url() {
    eval "_url=\${$1-}"
    eval "_want=\${$3}"
    case $_url in
        *://"$2":*@*) ;;
        *) die "$1 must be a postgres:// URL for $2 that carries the value of $3. Nothing was changed." ;;
    esac
    _raw=${_url#*://"$2":}
    _raw=${_raw%%@*}
    # What is left once %XX escapes and the characters Go's URL parser takes in
    # a password are removed. psql takes more than atlas itself does.
    _rest=$(printf '%s' "$_raw" | sed 's/%[0-9A-Fa-f][0-9A-Fa-f]//g' |
        LC_ALL=C tr -d "A-Za-z0-9._~!\$&'()*+,;=:-")
    [ -z "$_rest" ] || die "the password in $1 has a character a URL needs percent-encoded (such as # ? / % { | or a space). Encode it in $1 only, or use a password from: openssl rand -hex 32. Nothing was changed."
    # shellcheck disable=SC2034 # read by pg_conn_split
    _got=$(
        DATABASE_URL=$_url
        unset PGPASSWORD
        # shellcheck source=deploy/docker/bootstrap/pg-conn.sh
        . "${PG_CONN_LIB:-/usr/local/lib/atlas/pg-conn.sh}"
        pg_conn_split
        printf '%sx' "${PGPASSWORD-}"
    )
    [ "${_got%x}" = "$_want" ] || die "$1 and $3 hold different passwords; make them match in .env (an @ in the URL's password must be written %40). Nothing was changed."
}

# refuses_without_password / accepts ROLE ENV_NAME — over the network, on
# the container's own address, so pg_hba.conf's loopback lines do not apply.
refuses_without_password() {
    ! (
        unset PGPASSWORD
        PGPASSFILE=/dev/null psql -X -w -h "$ADDR" -U "$1" -d "${POSTGRES_DB:-security_atlas}" -c 'SELECT 1'
    ) >/dev/null 2>&1
}
accepts() {
    (
        eval "PGPASSWORD=\${$2}"
        export PGPASSWORD
        psql -X -w -h "$ADDR" -U "$1" -d "${POSTGRES_DB:-security_atlas}" -c 'SELECT 1'
    ) >/dev/null 2>&1
}
verify() { # [external]
    for _pair in postgres:POSTGRES_PASSWORD atlas_migrate:ATLAS_MIGRATE_PASSWORD atlas_app:ATLAS_APP_PASSWORD; do
        refuses_without_password "${_pair%:*}" || return 1
        if [ "${1:-}" != external ] || [ "${_pair%:*}" = postgres ]; then
            accepts "${_pair%:*}" "${_pair#*:}" || return 1
        fi
    done
}

# The trust line pg_hba.conf gets from the image, rewritten to ask.
catch_all='^(host[[:space:]]+all[[:space:]]+all[[:space:]]+all[[:space:]]+)trust[[:space:]]*$'
require_scram() { # FILE — FILE with that line changed, on stdout
    sed -E "s/$catch_all/\\1scram-sha-256/" "$1"
}

# upgrade [external]
upgrade() {
    set -eu
    check_password POSTGRES_PASSWORD
    if [ "${1:-}" != external ]; then
        check_password ATLAS_APP_PASSWORD
        check_password ATLAS_MIGRATE_PASSWORD
        check_url DATABASE_URL_APP atlas_app ATLAS_APP_PASSWORD
        check_url DATABASE_URL_MIGRATE atlas_migrate ATLAS_MIGRATE_PASSWORD
        atlas_has_role atlas_app && atlas_has_role atlas_migrate \
            || die "this database has no atlas roles; is it the bundled one? Nothing was changed."
    fi

    hba=$(atlas_psql -tAc 'SHOW hba_file')
    other=$(atlas_psql -tAc "SELECT string_agg(line_number::text, ', ') FROM pg_hba_file_rules
        WHERE type LIKE 'host%' AND auth_method = 'trust'
          AND address NOT IN ('127.0.0.1', '::1')
          AND NOT (type = 'host' AND address = 'all' AND database = '{all}' AND user_name = '{all}')")
    [ -z "$other" ] || die "$hba has its own trust rules (line $other). Change them to scram-sha-256 yourself, then run this again. Nothing was changed."

    # .previous is what an interrupted run replaced. It is only good while the
    # file in place is still the one that run wrote from it.
    if [ -e "$hba.previous" ] && [ "$(require_scram "$hba.previous")" != "$(cat "$hba")" ]; then
        rm "$hba.previous"
    fi

    # Passwords first: while the network is still trusted they break nothing.
    atlas_set_password postgres POSTGRES_PASSWORD
    if [ "${1:-}" != external ]; then
        atlas_set_password atlas_migrate ATLAS_MIGRATE_PASSWORD
        atlas_set_password atlas_app ATLAS_APP_PASSWORD
    fi
    echo "atlas-passwords: passwords set from .env"

    if grep -qE "$catch_all" "$hba"; then
        # The first copy is the way back; a later run never overwrites it.
        if [ ! -e "$hba.before-passwords" ]; then
            cp -p "$hba" "$hba.before-passwords.tmp"
            mv "$hba.before-passwords.tmp" "$hba.before-passwords"
        fi
        cp -p "$hba" "$hba.previous"
        cp -p "$hba" "$hba.new"
        require_scram "$hba" >"$hba.new"
        mv "$hba.new" "$hba"
    fi
    ADDR=$(hostname -i | awk '{print $1}')
    ok=
    if [ "$(atlas_psql -tAc 'SELECT count(*) FROM pg_hba_file_rules WHERE error IS NOT NULL')" = "0" ]; then
        atlas_psql -tAc 'SELECT pg_reload_conf()' >/dev/null
        for _try in 1 2 3 4 5; do
            sleep 1
            if verify "${1:-}"; then
                ok=1
                break
            fi
        done
    fi
    if [ -z "$ok" ]; then
        # Also left by a run that was interrupted before its check.
        if [ -e "$hba.previous" ]; then
            mv "$hba.previous" "$hba"
            atlas_psql -tAc 'SELECT pg_reload_conf()' >/dev/null
            die "the check failed: the old $hba is back in place and the network is trusted as before."
        fi
        die "the check failed: a connection without a password was accepted, or a password from .env was refused. $hba was not changed by this run; see $hba.before-passwords."
    fi
    rm -f "$hba.previous"
    echo "atlas-passwords: done; Postgres asks for a password on every network connection"
}

if [ "${1:-}" = "upgrade" ]; then
    upgrade "${2:-}"
elif [ -n "${ATLAS_MIGRATE_PASSWORD:-}" ] && atlas_has_role atlas_migrate; then
    # No failure here: a failed init script leaves a volume that the next
    # start treats as initialised. atlas-migrate reports the problem.
    case $ATLAS_MIGRATE_PASSWORD in
        *CHANGE_ME*)
            echo "atlas-passwords: ATLAS_MIGRATE_PASSWORD is still the placeholder; not set" >&2
            ;;
        *)
            atlas_set_password atlas_migrate ATLAS_MIGRATE_PASSWORD \
                || echo "atlas-passwords: could not set the atlas_migrate password" >&2
            ;;
    esac
fi
