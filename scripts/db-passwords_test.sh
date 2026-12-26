#!/usr/bin/env bash
# security-atlas#3505 — no Postgres needed: psql is a fake.
#   1. migrate.sh's password gate stops the bundled install that needs the
#      upgrade step, and no other install.
#   2. db-passwords.sh upgrade refuses a bad .env before it runs any SQL.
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
migrate "gate names another host" 0 "migrate complete" \
    ATLAS_DB_PASSWORD_GATE=postgres-edge DATABASE_URL="${old}" FAKE_TRUST=1
migrate "Helm and native: gate unset" 0 "migrate complete" DATABASE_URL="${old}" FAKE_TRUST=1
migrate "external server, passwordless auth" 0 "migrate complete" "${GATE}" DATABASE_URL="${external}" FAKE_TRUST=1
migrate "external server, auth error keeps the old behaviour" 1 "not reachable after 60 attempts" \
    "${GATE}" DATABASE_URL="${external}" FAKE_LOGIN="fe_sendauth: no password supplied"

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
for ch in '#' '?' '/' ' ' '%' '@'; do
    want="percent-encoded"
    # An unencoded @ ends the password early, so it reads as a mismatch.
    [ "${ch}" = '@' ] && want="hold different passwords"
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

[ "${failures}" -eq 0 ] || { echo "${failures} failed"; exit 1; }
echo "all passed"
