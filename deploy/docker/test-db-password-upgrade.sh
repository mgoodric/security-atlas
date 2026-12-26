#!/usr/bin/env bash
# security-atlas#3505 — the upgrade of an existing install, on a volume the
# v3.0.0 tree created: skipped, half done, done, repeated, restarted and
# rolled back. The commands are the ones in docs-site/docs/upgrade.md,
# "Database passwords".
set -euo pipefail

REPO_ROOT="$(cd "$(dirname "$0")/../.." && pwd)"
PROJECT="${DBPW_TEST_PROJECT:-sa-dbpw-upgrade}"
OLD_REF=v3.0.0
# A port exported by the caller would win over the env file written below.
unset ATLAS_HTTP_PORT ATLAS_GRPC_PORT POSTGRES_PORT NATS_PORT NATS_MONITOR_PORT \
    MINIO_PORT MINIO_CONSOLE_PORT WEB_PORT ATLAS_BFF_SUBNET WEB_BFF_IP ATLAS_BFF_IP
WORK="$(mktemp -d)"
ENV_FILE="${WORK}/env"
OUT="${WORK}/out"
NEW=(docker compose -f "${REPO_ROOT}/deploy/docker/docker-compose.yml" --env-file "${ENV_FILE}" -p "${PROJECT}")
OLD=(docker compose -f "${WORK}/old/deploy/docker/docker-compose.yml" --env-file "${ENV_FILE}" -p "${PROJECT}")
UPGRADE=(exec -T -u postgres postgres sh /docker-entrypoint-initdb.d/02-atlas-passwords.sh upgrade)

log()  { echo "[test-db-password-upgrade] $*"; }
fail() {
    echo "[test-db-password-upgrade] FAIL: $*" >&2
    [ -f "${OUT}" ] && tail -40 "${OUT}" >&2
    docker compose -p "${PROJECT}" logs --no-color --tail=60 2>&1 || true
    exit 1
}

if [ -n "$(docker volume ls -q --filter "label=com.docker.compose.project=${PROJECT}")" ]; then
    echo "project ${PROJECT} already has volumes; not mine to delete" >&2
    exit 2
fi
cleanup() {
    log "tearing down"
    # The last step leaves the old .env, which the new compose file refuses.
    echo "ATLAS_MIGRATE_PASSWORD=teardown" >>"${ENV_FILE}"
    "${NEW[@]}" down -v --remove-orphans >/dev/null 2>&1 || log "teardown failed for project ${PROJECT}"
    rm -rf "${WORK}"
}
trap cleanup EXIT

# shellcheck source=deploy/docker/test-db-auth.sh
. "${REPO_ROOT}/deploy/docker/test-db-auth.sh"

git -C "${REPO_ROOT}" rev-parse -q --verify "refs/tags/${OLD_REF}" >/dev/null ||
    git -C "${REPO_ROOT}" fetch --depth=1 https://github.com/mgoodric/security-atlas.git tag "${OLD_REF}"
mkdir "${WORK}/old"
git -C "${REPO_ROOT}" archive "${OLD_REF}" | tar -x -C "${WORK}/old"

PG_PW="$(openssl rand -hex 32)"
APP_PW="$(openssl rand -hex 32)"
MIGRATE_PW="$(openssl rand -hex 32)"
PREFIX="${DBPW_TEST_BFF_PREFIX:-10.127.35}"
HTTP_PORT="${DBPW_TEST_ATLAS_PORT:-48080}"
# The .env of a v3.0.0 install: no ATLAS_MIGRATE_PASSWORD, none in the URL.
old_env() {
    cat >"${ENV_FILE}" <<EOF
POSTGRES_PASSWORD=${PG_PW}
ATLAS_APP_PASSWORD=${APP_PW}
MINIO_ROOT_USER=test-minio-user
MINIO_ROOT_PASSWORD=test-minio-password
BEARER_HASH_KEY=test-bearer-hash-key-deterministic-value
ATLAS_BOOTSTRAP_TOKEN=test-bootstrap-token-deterministic-value
ATLAS_DEFAULT_USER_EMAIL=admin@example.com
ATLAS_DEFAULT_USER_PASSWORD=test-default-user-password
DATABASE_URL_APP=postgres://atlas_app:${APP_PW}@postgres:5432/security_atlas?sslmode=disable
DATABASE_URL_MIGRATE=postgres://atlas_migrate@postgres:5432/security_atlas?sslmode=disable
ATLAS_HTTP_PORT=${HTTP_PORT}
ATLAS_GRPC_PORT=${DBPW_TEST_GRPC_PORT:-48051}
POSTGRES_PORT=${DBPW_TEST_PG_PORT:-45460}
NATS_PORT=${DBPW_TEST_NATS_PORT:-44222}
NATS_MONITOR_PORT=${DBPW_TEST_NATS_MONITOR_PORT:-48222}
MINIO_PORT=${DBPW_TEST_MINIO_PORT:-49000}
MINIO_CONSOLE_PORT=${DBPW_TEST_MINIO_CONSOLE_PORT:-49001}
WEB_PORT=${DBPW_TEST_WEB_PORT:-43000}
ATLAS_BFF_SUBNET=${PREFIX}.0/29
WEB_BFF_IP=${PREFIX}.2
ATLAS_BFF_IP=${PREFIX}.3
EOF
}
new_env() {
    old_env
    sed -i.bak "s#^DATABASE_URL_MIGRATE=postgres://atlas_migrate@#DATABASE_URL_MIGRATE=postgres://atlas_migrate:${MIGRATE_PW}@#" "${ENV_FILE}"
    rm "${ENV_FILE}.bak"
    echo "ATLAS_MIGRATE_PASSWORD=${MIGRATE_PW}" >>"${ENV_FILE}"
}

sql() { docker exec -i "$(pg_cid)" psql -U postgres -d security_atlas -tAc "$1" </dev/null; }
pg_cid() { docker ps -q --filter "label=com.docker.compose.project=${PROJECT}" --filter "label=com.docker.compose.service=postgres"; }
ids() { docker ps -a --filter "label=com.docker.compose.project=${PROJECT}" --format '{{.ID}} {{.Label "com.docker.compose.service"}} {{.State}}' | sort; }
wait_atlas() {
    for _ in $(seq 1 90); do
        curl -fsS -o /dev/null "http://127.0.0.1:${HTTP_PORT}/health" 2>/dev/null && return 0
        sleep 2
    done
    fail "atlas /health never returned 200"
}
marker() { [ "$(sql 'SELECT v FROM public.upgrade_marker')" = "kept" ] || fail "$1: the marker row is gone"; }
trusting() { # a connection with no password from another container works
    local net
    net="$(docker inspect -f '{{range $k, $_ := .NetworkSettings.Networks}}{{$k}} {{end}}' "$(pg_cid)" | awk '{print $1}')"
    docker run --rm --network "${net}" postgres:16-alpine psql -X -w -h postgres -U postgres -d security_atlas -tAc 'SELECT 1' >/dev/null 2>&1
}
hba_sum() { docker exec "$(pg_cid)" sh -c 'sha256sum "$PGDATA/pg_hba.conf"'; }
# limited SECONDS COMMAND... — macOS has no timeout(1).
limited() { perl -e 'alarm shift; exec @ARGV' "$@"; }

log "installing ${OLD_REF}"
old_env
"${OLD[@]}" up -d --build atlas >"${OUT}" 2>&1 || fail "${OLD_REF} did not start"
wait_atlas
sql "CREATE TABLE public.upgrade_marker(v text); INSERT INTO public.upgrade_marker VALUES ('kept')" >/dev/null
trusting || fail "${OLD_REF} volume does not trust the network; this test would prove nothing"
LEDGER="$(sql 'SELECT count(*) FROM schema_migrations')"

log "skipped: new release, .env unchanged"
BEFORE="$(ids)"
rc=0
"${NEW[@]}" up -d atlas >"${OUT}" 2>&1 || rc=$?
[ "${rc}" != 0 ] || fail "up -d succeeded with no ATLAS_MIGRATE_PASSWORD"
grep -qF "add ATLAS_MIGRATE_PASSWORD" "${OUT}" || fail "the message does not name the variable"
[ "$(ids)" = "${BEFORE}" ] || fail "containers changed although compose refused"
wait_atlas

log "half done: variable set, database step skipped"
new_env
echo "POSTGRES_HOST_AUTH_METHOD=trust" >>"${ENV_FILE}"
rc=0
limited 900 "${NEW[@]}" up -d --build atlas >"${OUT}" 2>&1 || rc=$?
log "up -d returned ${rc}"
[ "${rc}" != 0 ] || fail "up -d succeeded on a volume that trusts the network"
"${NEW[@]}" logs --no-color atlas-migrate >"${OUT}" 2>&1
grep -qF "accepts a connection with no password" "${OUT}" || fail "atlas-migrate did not say why"
grep -qF "remove the line POSTGRES_HOST_AUTH_METHOD=trust" "${OUT}" || fail "the message does not name the trust line"
[ "$(sql 'SELECT count(*) FROM schema_migrations')" = "${LEDGER}" ] || fail "a migration ran"
[ "$(docker inspect -f '{{.State.Running}}' "$("${NEW[@]}" ps -aq atlas)")" = false ] || fail "atlas is running"
marker "half done"
new_env

log "step 2: stop the app, recreate postgres only"
"${NEW[@]}" stop atlas >"${OUT}" 2>&1 || fail "stop failed"
"${NEW[@]}" up -d --no-deps --wait postgres >"${OUT}" 2>&1 || fail "postgres did not come up"

log "a pg_hba.conf with its own trust rule is left alone"
docker exec -u postgres "$(pg_cid)" sh -c 'cp -p "$PGDATA/pg_hba.conf" /tmp/stock && sed -i "1i host all all 10.0.0.0/8 trust" "$PGDATA/pg_hba.conf"'
BEFORE="$(hba_sum)"
rc=0
"${NEW[@]}" "${UPGRADE[@]}" >"${OUT}" 2>&1 || rc=$?
[ "${rc}" != 0 ] && grep -qF "has its own trust rules (line 1); it was left alone" "${OUT}" || fail "custom rule not reported"
[ "$(hba_sum)" = "${BEFORE}" ] || fail "a customised pg_hba.conf was changed"

log "a failed check puts the file back"
docker exec -u postgres "$(pg_cid)" sh -c 'cp /tmp/stock "$PGDATA/pg_hba.conf" && sed -i "1i host all atlas_app all reject" "$PGDATA/pg_hba.conf"'
BEFORE="$(hba_sum)"
rc=0
"${NEW[@]}" "${UPGRADE[@]}" >"${OUT}" 2>&1 || rc=$?
[ "${rc}" != 0 ] && grep -qF "is back in place" "${OUT}" || fail "failed check not reported"
[ "$(hba_sum)" = "${BEFORE}" ] || fail "pg_hba.conf was not put back"
trusting || fail "after putting the file back the network is not trusted as before"
docker exec -u postgres "$(pg_cid)" sh -c 'cp /tmp/stock "$PGDATA/pg_hba.conf"'
STOCK="$(hba_sum)"

log "a run interrupted before its check is put back by the next one"
# As the interruption leaves it: the new file in place, .previous beside it.
docker exec -u postgres "$(pg_cid)" sh -c 'cp /tmp/stock "$PGDATA/pg_hba.conf.previous" &&
    sed -i "s/^\(host all all all \)trust$/\1scram-sha-256/; 1i host all atlas_app all reject" "$PGDATA/pg_hba.conf"'
rc=0
"${NEW[@]}" "${UPGRADE[@]}" >"${OUT}" 2>&1 || rc=$?
[ "${rc}" != 0 ] && grep -qF "is back in place" "${OUT}" || fail "interrupted run not recovered"
[ "$(hba_sum)" = "${STOCK}" ] || fail "pg_hba.conf was not put back after an interrupted run"
docker exec -u postgres "$(pg_cid)" sh -c 'rm "$PGDATA/pg_hba.conf.before-passwords"'

log "step 3, then step 3 again"
"${NEW[@]}" "${UPGRADE[@]}" >"${OUT}" 2>&1 || fail "the upgrade step failed"
"${NEW[@]}" "${UPGRADE[@]}" >"${OUT}" 2>&1 || fail "a second run failed"
for pw in "${PG_PW}" "${APP_PW}" "${MIGRATE_PW}"; do
    docker logs "$(pg_cid)" >"${OUT}" 2>&1
    ! grep -qF -- "${pw}" "${OUT}" || fail "the postgres log holds a password"
done
# The saved copy is still the file from before the change.
[ "$(docker exec "$(pg_cid)" sh -c 'sha256sum "$PGDATA/pg_hba.conf.before-passwords"' | awk '{print $1}')" = "${STOCK%% *}" ] ||
    fail "the saved copy is not the original"

log "step 4: up -d"
"${NEW[@]}" up -d atlas >"${OUT}" 2>&1 || fail "up -d failed after the upgrade"
wait_atlas
marker "upgraded"
check_db_auth "$(pg_cid)" "${ENV_FILE}"

log "restart"
"${NEW[@]}" restart postgres atlas >"${OUT}" 2>&1 || fail "restart failed"
wait_atlas
marker "restarted"
check_db_auth "$(pg_cid)" "${ENV_FILE}"

log "rollback to ${OLD_REF}, keeping the new .env"
"${OLD[@]}" up -d --build atlas >"${OUT}" 2>&1 || fail "${OLD_REF} did not start on the upgraded volume"
wait_atlas
marker "rolled back"
check_db_auth "$(pg_cid)" "${ENV_FILE}"

log "rollback all the way: the saved file and the old .env"
docker exec -u postgres "$(pg_cid)" sh -c 'cp "$PGDATA/pg_hba.conf.before-passwords" "$PGDATA/pg_hba.conf" && psql -U postgres -tAc "SELECT pg_reload_conf()"' >/dev/null
old_env
"${OLD[@]}" up -d atlas >"${OUT}" 2>&1 || fail "${OLD_REF} did not start with the old .env"
wait_atlas
marker "old .env"
trusting || fail "the saved file did not bring the old behaviour back"

log "ALL ASSERTIONS PASSED"
