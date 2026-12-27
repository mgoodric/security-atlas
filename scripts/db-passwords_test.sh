#!/usr/bin/env bash
# security-atlas#3505 — no Postgres needed: psql is a fake.
#   1. migrate.sh's password gate stops the bundled install that needs the
#      upgrade step, and no other install.
#   2. db-passwords.sh upgrade refuses a bad .env before it runs any SQL.
#   3. require-db-passwords.sh hands the upgrade run what it needs, by name.
set -uo pipefail

ROOT="$(cd "$(dirname "$0")/.." && pwd)"
WORK="$(mktemp -d)"
trap 'rm -rf "${WORK}"' EXIT
mkdir -p "${WORK}/bin" "${WORK}/repo/migrations/bootstrap" "${WORK}/repo/migrations/sql"
: >"${WORK}/repo/migrations/sql/1.sql"
CALLS="${WORK}/calls"

# FAKE_TRUST=1: a connection with no password works.
# FAKE_LOGIN=<psql error text>: the DATABASE_URL connection fails with it.
cat >"${WORK}/bin/psql" <<EOF
#!/bin/sh
echo "\$*" >>"${CALLS}"
if [ "\${PGPASSWORD:-}" = CHANGE_ME ]; then
    [ "\${FAKE_PLACEHOLDER_SUPERUSER:-}" = 1 ]; exit
fi
if [ "\${PGPASSFILE:-}" = /dev/null ]; then
    [ "\${FAKE_TRUST:-}" = 1 ]; exit
fi
if [ -n "\${FAKE_LOGIN:-}" ]; then echo "\$FAKE_LOGIN" >&2; exit 2; fi
exit 0
EOF
printf '#!/bin/sh\nexit 0\n' >"${WORK}/bin/sleep"
chmod +x "${WORK}/bin/psql" "${WORK}/bin/sleep"

failures=0
ok()  { echo "ok   $1"; }
bad() { echo "FAIL $1"; sed 's/^/     /' "${WORK}/out"; failures=$((failures + 1)); }

SECRET="$(openssl rand -hex 16)"

# migrate NAME WANT_RC WANT_TEXT [VAR=value...]
migrate() {
    local name="$1" want="$2" text="$3" rc=0
    shift 3
    : >"${CALLS}"
    env -i PATH="${WORK}/bin:${PATH}" REPO_ROOT="${WORK}/repo" "$@" \
        sh "${ROOT}/deploy/docker/bootstrap/migrate.sh" >"${WORK}/out" 2>&1 || rc=$?
    if [ "${rc}" != "${want}" ] || ! grep -qF -- "${text}" "${WORK}/out"; then
        bad "${name} (rc ${rc}, want ${want}: ${text})"
    elif [ "${want}" != 0 ] && grep -qE '01-roles|schema_migrations' "${CALLS}"; then
        bad "${name}: wrote to the database after the gate stopped"
    elif grep -qF -- "${SECRET}" "${WORK}/out" "${CALLS}"; then
        bad "${name}: the password reached the output or psql's argv"
    else
        ok "${name}"
    fi
}

bundled="postgres://atlas_migrate:${SECRET}@postgres:5432/security_atlas?sslmode=disable"
old="postgres://atlas_migrate@postgres:5432/security_atlas?sslmode=disable"
external="postgres://atlas_migrate@db.internal:5432/security_atlas?sslmode=require"
GATE=ATLAS_DB_PASSWORD_GATE=postgres

migrate "bundled, password asked" 0 "migrate complete" "${GATE}" DATABASE_URL="${bundled}"
migrate "bundled, still trusting, password set" 1 "accepts a connection with no password" \
    "${GATE}" DATABASE_URL="${bundled}" FAKE_TRUST=1
migrate "bundled, still trusting, old URL" 1 "accepts a connection with no password" \
    "${GATE}" DATABASE_URL="${old}" FAKE_TRUST=1
migrate "bundled, trust set in .env" 1 "remove the line POSTGRES_HOST_AUTH_METHOD=trust" \
    "${GATE}" DATABASE_URL="${bundled}" FAKE_TRUST=1 POSTGRES_HOST_AUTH_METHOD=trust
migrate "bundled, old URL against a password server" 1 "carries no password" \
    "${GATE}" DATABASE_URL="${old}" FAKE_LOGIN="fe_sendauth: no password supplied"
migrate "bundled, wrong password" 1 "refused the password" \
    "${GATE}" DATABASE_URL="${bundled}" FAKE_LOGIN='password authentication failed for user "atlas_migrate"'
PLACEHOLDER=CHANGE_ME
migrate "bundled, placeholder in the URL" 1 "CHANGE_ME placeholder" \
    "${GATE}" DATABASE_URL="postgres://atlas_migrate:${PLACEHOLDER}@postgres:5432/security_atlas"
migrate "bundled, placeholder app password" 1 "CHANGE_ME placeholder" \
    "${GATE}" DATABASE_URL="${bundled}" ATLAS_APP_PASSWORD=CHANGE_ME
migrate "bundled, placeholder superuser password" 1 "POSTGRES_PASSWORD is still the CHANGE_ME placeholder" \
    "${GATE}" DATABASE_URL="${bundled}" FAKE_PLACEHOLDER_SUPERUSER=1
migrate "gate names another host" 0 "migrate complete" \
    ATLAS_DB_PASSWORD_GATE=postgres-edge DATABASE_URL="${old}" FAKE_TRUST=1
migrate "Helm and native: gate unset" 0 "migrate complete" DATABASE_URL="${old}" FAKE_TRUST=1
migrate "external server, passwordless auth" 0 "migrate complete" "${GATE}" DATABASE_URL="${external}" FAKE_TRUST=1
migrate "external server, auth error keeps the old behaviour" 1 "not reachable after 60 attempts" \
    "${GATE}" DATABASE_URL="${external}" FAKE_LOGIN="fe_sendauth: no password supplied"

warning="still accepts connections without a password"
migrate "external server, idle bundled one trusting: warned, not stopped" 0 "${warning}" \
    "${GATE}" DATABASE_URL="${external}" FAKE_TRUST=1
# quiet NAME VAR=value... — this run must not print the warning.
quiet() {
    local name="$1"
    shift
    env -i PATH="${WORK}/bin:${PATH}" REPO_ROOT="${WORK}/repo" "$@" \
        sh "${ROOT}/deploy/docker/bootstrap/migrate.sh" >"${WORK}/out" 2>&1
    if grep -qF -- "${warning}" "${WORK}/out"; then bad "${name}"; else ok "${name}"; fi
}
quiet "external server, idle bundled one asks: no warning" "${GATE}" DATABASE_URL="${external}"
quiet "Helm and native: no warning" DATABASE_URL="${old}" FAKE_TRUST=1

# Nothing but the two Compose files switches the gate on.
users="$(cd "${ROOT}" && git grep -l ATLAS_DB_PASSWORD_GATE -- deploy ':!deploy/docker/bootstrap/migrate.sh' | tr '\n' ' ')"
if [ "${users}" = "deploy/docker/docker-compose.edge.yml deploy/docker/docker-compose.yml " ]; then
    ok "only the Compose files set the gate"
else
    echo "${users:-none}" >"${WORK}/out"
    bad "only the Compose files set the gate"
fi

# upgrade_with VAR=value... — db-passwords.sh upgrade, overrides on a good .env.
upgrade_with() {
    : >"${CALLS}"
    env -i PATH="${WORK}/bin:${PATH}" PG_CONN_LIB="${ROOT}/deploy/docker/bootstrap/pg-conn.sh" \
        POSTGRES_PASSWORD="${SECRET}p" ATLAS_APP_PASSWORD="${SECRET}a" ATLAS_MIGRATE_PASSWORD="${SECRET}m" \
        DATABASE_URL_APP="postgres://atlas_app:${SECRET}a@postgres:5432/security_atlas" \
        DATABASE_URL_MIGRATE="postgres://atlas_migrate:${SECRET}m@postgres:5432/security_atlas" \
        "$@" sh "${ROOT}/deploy/docker/db-passwords.sh" upgrade >"${WORK}/out" 2>&1
}

# refuses NAME WANT_TEXT VAR=value...
refuses() {
    local name="$1" text="$2" rc=0
    shift 2
    upgrade_with "$@" || rc=$?
    if [ "${rc}" = 0 ] || ! grep -qF -- "${text}" "${WORK}/out"; then
        bad "${name} (rc ${rc}: ${text})"
    elif [ -s "${CALLS}" ]; then
        bad "${name}: psql ran before the refusal"
    elif grep -qF -- "${SECRET}" "${WORK}/out"; then
        bad "${name}: the password reached the output"
    else
        ok "${name}"
    fi
}

refuses "empty superuser password" "POSTGRES_PASSWORD is empty" POSTGRES_PASSWORD=
refuses "placeholder app password" "ATLAS_APP_PASSWORD is still the placeholder" ATLAS_APP_PASSWORD=CHANGE_ME
refuses "empty migrate password" "ATLAS_MIGRATE_PASSWORD is empty" ATLAS_MIGRATE_PASSWORD=
refuses "old passwordless migrate URL" "must be a postgres:// URL for atlas_migrate" \
    DATABASE_URL_MIGRATE="postgres://atlas_migrate@postgres:5432/security_atlas"
refuses "migrate URL and variable differ" "hold different passwords" \
    DATABASE_URL_MIGRATE="postgres://atlas_migrate:${SECRET}x@postgres:5432/security_atlas"
refuses "app URL and variable differ" "hold different passwords" ATLAS_APP_PASSWORD="${SECRET}x"
for ch in '#' '?' '/' ' ' '%' '@' '\' '"' '<' '>' '^' '{' '}' '|' '`' '[' ']'; do
    want="percent-encoded"
    # An unencoded @ ends the password early, so it reads as a mismatch.
    [ "${ch}" = '@' ] && want="must be written %40"
    refuses "unencoded '${ch}' in a URL password" "${want}" ATLAS_MIGRATE_PASSWORD="${SECRET}${ch}z" \
        DATABASE_URL_MIGRATE="postgres://atlas_migrate:${SECRET}${ch}z@postgres:5432/security_atlas"
done

# Percent-encoded in the URL, raw in the variable: accepted, so SQL starts.
upgrade_with ATLAS_APP_PASSWORD="${SECRET}#b@c" \
    DATABASE_URL_APP="postgres://atlas_app:${SECRET}%23b%40c@postgres:5432/security_atlas"
if [ -s "${CALLS}" ]; then
    ok "percent-encoded password accepted"
else
    bad "percent-encoded password accepted"
fi

# Every character Go's URL parser takes in a password, unencoded.
punct="-._~!\$&'()*+,;=:"
upgrade_with ATLAS_APP_PASSWORD="${SECRET}${punct}" \
    DATABASE_URL_APP="postgres://atlas_app:${SECRET}${punct}@postgres:5432/security_atlas"
if [ -s "${CALLS}" ]; then
    ok "punctuation Go accepts is accepted"
else
    bad "punctuation Go accepts is accepted"
fi

# upgrade external asks for the superuser password only.
: >"${CALLS}"
env -i PATH="${WORK}/bin:${PATH}" POSTGRES_PASSWORD="${SECRET}p" \
    sh "${ROOT}/deploy/docker/db-passwords.sh" upgrade external >"${WORK}/out" 2>&1
if [ -s "${CALLS}" ] && ! grep -qF "is empty" "${WORK}/out" && ! grep -qE 'atlas_(app|migrate) PASSWORD' "${CALLS}"; then
    ok "external: needs no atlas password"
else
    bad "external: needs no atlas password"
fi

# require-db-passwords.sh, with a fake docker: what the run is given.
cat >"${WORK}/bin/docker" <<EOF
#!/bin/sh
case "\$*" in
    *"config --services") cat "${WORK}/services" ;;
    *"config --environment") cat "${WORK}/environment" ;;
    *) echo "\$*" >"${CALLS}" ;;
esac
EOF
chmod +x "${WORK}/bin/docker"
wrapper() { # MIGRATE_HOST [SERVICE] [URL suffix] [URL password tail]
    local service="${2:-postgres}" s="${3:-}" tail="${4:-}"
    printf '%s\n' "${service}" atlas >"${WORK}/services"
    cat >"${WORK}/environment" <<EOF
ATLAS_APP_PASSWORD=${SECRET}a
ATLAS_MIGRATE_PASSWORD=${SECRET}m
DATABASE_URL_APP${s}=postgres://atlas_app:${SECRET}a@$1:5432/security_atlas
DATABASE_URL_MIGRATE${s}=postgres://atlas_migrate:${SECRET}m${tail}@$1:5432/security_atlas
EOF
    : >"${CALLS}"
    env -i PATH="${WORK}/bin:${PATH}" bash "${ROOT}/deploy/docker/require-db-passwords.sh" \
        -f compose.yml >"${WORK}/out" 2>&1
}
wrapper postgres
if grep -qE -- '-e POSTGRES_PASSWORD -e ATLAS_APP_PASSWORD -e ATLAS_MIGRATE_PASSWORD -e DATABASE_URL_APP -e DATABASE_URL_MIGRATE postgres sh .* upgrade$' "${CALLS}" &&
    ! grep -qF -- "${SECRET}" "${CALLS}" "${WORK}/out"; then
    ok "wrapper, bundled: values passed by name only"
else
    bad "wrapper, bundled: values passed by name only"
fi
wrapper db.internal
if grep -qE -- '-u postgres -e POSTGRES_PASSWORD postgres sh .* upgrade external$' "${CALLS}" &&
    ! grep -qE 'ATLAS_|DATABASE_URL' "${CALLS}" && grep -qF 'use the host name postgres' "${WORK}/out" &&
    ! grep -qF -- "${SECRET}" "${CALLS}" "${WORK}/out"; then
    ok "wrapper, external: only the superuser password passed in"
else
    bad "wrapper, external: only the superuser password passed in"
fi

wrapper postgres postgres "" "@cd"
if grep -qF "must be written %40" "${WORK}/out" && [ ! -s "${CALLS}" ] && ! grep -qF -- "${SECRET}" "${WORK}/out"; then
    ok "wrapper: an unencoded @ is refused, nothing run"
else
    bad "wrapper: an unencoded @ is refused, nothing run"
fi
wrapper postgres-edge postgres-edge _EDGE
if grep -qE -- '-e DATABASE_URL_MIGRATE postgres-edge sh .* upgrade$' "${CALLS}" && ! grep -qF -- "${SECRET}" "${CALLS}"; then
    ok "wrapper, edge: the _EDGE URLs, bundled"
else
    bad "wrapper, edge: the _EDGE URLs, bundled"
fi
wrapper db.internal postgres-edge _EDGE
if grep -qE -- 'postgres-edge sh .* upgrade external$' "${CALLS}"; then
    ok "wrapper, edge: external"
else
    bad "wrapper, edge: external"
fi

[ "${failures}" -eq 0 ] || { echo "${failures} failed"; exit 1; }
echo "all passed"
