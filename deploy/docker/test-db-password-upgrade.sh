#!/usr/bin/env bash
# security-atlas#3505 — the upgrade of an existing install, on a volume the
# v3.0.0 tree created: skipped, half done, done, repeated, restarted and
# rolled back. The operator's commands are read out of docs-site/docs/upgrade.md,
# "Database passwords", and run as written from a stand-in checkout that is
# switched between the two releases.
set -euo pipefail

REPO_ROOT="$(cd "$(dirname "$0")/../.." && pwd)"
PROJECT="${DBPW_TEST_PROJECT:-sa-dbpw-upgrade}"
OLD_REF=v3.0.0
# A port exported by the caller would win over the env file written below.
unset ATLAS_HTTP_PORT ATLAS_GRPC_PORT POSTGRES_PORT NATS_PORT NATS_MONITOR_PORT \
    MINIO_PORT MINIO_CONSOLE_PORT WEB_PORT ATLAS_BFF_SUBNET WEB_BFF_IP ATLAS_BFF_IP
WORK="$(mktemp -d)"
CHECKOUT="${WORK}/checkout"
ENV_FILE="${CHECKOUT}/deploy/docker/.env"
OUT="${WORK}/out"
GUIDE="${REPO_ROOT}/docs-site/docs/upgrade.md"
# The guide's blocks name no project; this does.
export COMPOSE_PROJECT_NAME="${PROJECT}"
COMPOSE=(docker compose -f deploy/docker/docker-compose.yml --env-file deploy/docker/.env)
UPGRADE=(bash deploy/docker/require-db-passwords.sh -f deploy/docker/docker-compose.yml --env-file deploy/docker/.env)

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
    # Without the files: the compose file in place may refuse the .env.
    docker compose -p "${PROJECT}" down -v --remove-orphans >/dev/null 2>&1 || log "teardown failed for project ${PROJECT}"
    rm -rf "${WORK}"
}
trap cleanup EXIT

# shellcheck source=deploy/docker/test-db-auth.sh
. "${REPO_ROOT}/deploy/docker/test-db-auth.sh"

git -C "${REPO_ROOT}" rev-parse -q --verify "refs/tags/${OLD_REF}" >/dev/null ||
    git -C "${REPO_ROOT}" fetch --depth=1 https://github.com/mgoodric/security-atlas.git tag "${OLD_REF}"
# checkout old|new — as `git checkout` in the operator's one directory: the
# .env, which git ignores, stays.
checkout() {
    cd "${WORK}"
    [ -f "${ENV_FILE}" ] && cp "${ENV_FILE}" "${WORK}/env.kept"
    rm -rf "${CHECKOUT}"
    mkdir -p "${CHECKOUT}"
    if [ "$1" = old ]; then
        git -C "${REPO_ROOT}" archive "${OLD_REF}" | tar -x -C "${CHECKOUT}"
    else
        git -C "${REPO_ROOT}" ls-files -z | (cd "${REPO_ROOT}" && tar --null -T - -cf -) | tar -x -C "${CHECKOUT}"
    fi
    [ -f "${WORK}/env.kept" ] && cp "${WORK}/env.kept" "${ENV_FILE}"
    cd "${CHECKOUT}"
}

# guide NAME — run the sh block after `<!-- dbpw-test: NAME -->`, as written.
guide() {
    awk -v m="<!-- dbpw-test: $1 -->" '
        $0 == m { seen = 1; next }
        seen && !open && /^```sh$/ { open = 1; next }
        open && /^```$/ { exit }
        open { print }
    ' "${GUIDE}" >"${WORK}/block.sh"
    [ -s "${WORK}/block.sh" ] || fail "upgrade.md: no sh block after marker '$1'"
    log "  guide block '$1'"
    limited 1200 bash "${WORK}/block.sh" </dev/null >"${OUT}" 2>&1
}
# The server binary in the running container. Not the image ID, which can differ
# between builds of the same source.
atlas_binary() {
    docker cp "$(docker ps -q --filter "label=com.docker.compose.project=${PROJECT}" --filter "label=com.docker.compose.service=atlas")":/usr/local/bin/atlas - | shasum -a 256
}

PG_PW="$(openssl rand -hex 32)"
APP_PW="$(openssl rand -hex 32)"
MIGRATE_PW="$(openssl rand -hex 32)"
PREFIX="${DBPW_TEST_BFF_PREFIX:-10.127.35}"
# The default ports, here and in old_env, stay below 32768: Linux hands out
# 32768-60999 to outgoing connections, so one of those can be taken already.
HTTP_PORT="${DBPW_TEST_ATLAS_PORT:-18380}"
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
ATLAS_GRPC_PORT=${DBPW_TEST_GRPC_PORT:-18351}
POSTGRES_PORT=${DBPW_TEST_PG_PORT:-15460}
NATS_PORT=${DBPW_TEST_NATS_PORT:-14222}
NATS_MONITOR_PORT=${DBPW_TEST_NATS_MONITOR_PORT:-18222}
MINIO_PORT=${DBPW_TEST_MINIO_PORT:-19000}
MINIO_CONSOLE_PORT=${DBPW_TEST_MINIO_CONSOLE_PORT:-19001}
WEB_PORT=${DBPW_TEST_WEB_PORT:-13000}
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

pg() { docker exec -u postgres "$(pg_cid)" sh -c "$1"; }
roles_sum() { sql "SELECT md5(string_agg(rolname || coalesce(rolpassword, ''), ',' ORDER BY rolname)) FROM pg_authid WHERE rolname LIKE 'atlas%'"; }
# refused TEXT WHY — step 3 must fail and say TEXT.
refused() {
    local rc=0
    limited 300 "${UPGRADE[@]}" >"${OUT}" 2>&1 || rc=$?
    [ "${rc}" != 0 ] && grep -qF -- "$1" "${OUT}" || fail "$2"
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
hba_sum() { pg 'sha256sum "$PGDATA/pg_hba.conf"'; }
# limited SECONDS COMMAND... — macOS has no timeout(1).
limited() { perl -e 'alarm shift; exec @ARGV' "$@"; }

log "installing ${OLD_REF}"
checkout old
old_env
"${COMPOSE[@]}" up -d --build >"${OUT}" 2>&1 || fail "${OLD_REF} did not start"
wait_atlas
sql "CREATE TABLE public.upgrade_marker(v text); INSERT INTO public.upgrade_marker VALUES ('kept')" >/dev/null
trusting || fail "${OLD_REF} volume does not trust the network; this test would prove nothing"
LEDGER="$(sql 'SELECT count(*) FROM schema_migrations')"
OLD_ATLAS="$(atlas_binary)"
# went_back WHEN — the old release is what runs, not an image step 1 built.
went_back() {
    wait_atlas
    [ "$(atlas_binary)" = "${OLD_ATLAS}" ] || fail "$1: atlas does not run the old release's server"
    marker "$1"
}

log "skipped: new release, .env unchanged"
checkout new
BEFORE="$(ids)"
rc=0
guide start || rc=$?
[ "${rc}" != 0 ] || fail "up -d succeeded with no ATLAS_MIGRATE_PASSWORD"
grep -qF "add ATLAS_MIGRATE_PASSWORD" "${OUT}" || fail "the message does not name the variable"
[ "$(ids)" = "${BEFORE}" ] || fail "containers changed although compose refused"
wait_atlas

log "go back after step 1"
new_env
guide build || fail "step 1 failed"
checkout old
old_env
guide go-back || fail "going back after step 1 failed"
went_back "after step 1"

log "half done: step 3 skipped, trust still set in .env"
checkout new
new_env
echo "POSTGRES_HOST_AUTH_METHOD=trust" >>"${ENV_FILE}"
guide build || fail "step 1 failed"
rc=0
guide start || rc=$?
[ "${rc}" != 0 ] || fail "up -d succeeded on a volume that trusts the network"
"${COMPOSE[@]}" logs --no-color atlas-migrate >"${OUT}" 2>&1
grep -qF "accepts a connection with no password" "${OUT}" || fail "atlas-migrate did not say why"
grep -qF "remove the line POSTGRES_HOST_AUTH_METHOD=trust" "${OUT}" || fail "the message does not name the trust line"
[ "$(sql 'SELECT count(*) FROM schema_migrations')" = "${LEDGER}" ] || fail "a migration ran"
[ "$(docker inspect -f '{{.State.Running}}' "$("${COMPOSE[@]}" ps -aq atlas)")" = false ] || fail "atlas is running"
marker "half done"
new_env

log "step 2"
guide recreate || fail "step 2 failed"

log "a pg_hba.conf with its own trust rule is left alone, passwords included"
pg 'cp -p "$PGDATA/pg_hba.conf" /tmp/stock && sed -i "1i host all all 10.0.0.0/8 trust" "$PGDATA/pg_hba.conf"'
BEFORE="$(hba_sum) $(roles_sum)"
refused "has its own trust rules (line 1)" "custom rule not reported"
[ "$(hba_sum) $(roles_sum)" = "${BEFORE}" ] || fail "something changed although the rule was reported"

log "a failed check puts the file back"
pg 'cp /tmp/stock "$PGDATA/pg_hba.conf" && sed -i "1i host all atlas_app all reject" "$PGDATA/pg_hba.conf"'
BEFORE="$(hba_sum)"
refused "is back in place" "failed check not reported"
[ "$(hba_sum)" = "${BEFORE}" ] || fail "pg_hba.conf was not put back"
trusting || fail "after putting the file back the network is not trusted as before"

log "a run interrupted before its check is put back by the next one"
# As the interruption leaves it: the file that run wrote, .previous beside it.
pg 'cp "$PGDATA/pg_hba.conf" "$PGDATA/pg_hba.conf.previous" &&
    sed -i "s/^\(host all all all \)trust$/\1scram-sha-256/" "$PGDATA/pg_hba.conf"'
refused "is back in place" "interrupted run not recovered"
[ "$(hba_sum)" = "${BEFORE}" ] || fail "pg_hba.conf was not put back after an interrupted run"

log "a .previous file that no longer matches is not restored"
pg 'cp /tmp/stock "$PGDATA/pg_hba.conf.previous" &&
    sed -i "s/^\(host all all all \)trust$/\1scram-sha-256/; 1i host all atlas_app all reject" "$PGDATA/pg_hba.conf"'
BEFORE="$(hba_sum)"
refused "was not changed by this run" "a stale .previous was used"
[ "$(hba_sum)" = "${BEFORE}" ] || fail "a stale .previous replaced pg_hba.conf"
pg '[ ! -e "$PGDATA/pg_hba.conf.previous" ]' || fail "the stale .previous was kept"

log "external Postgres: only the bundled superuser's password"
pg 'cp /tmp/stock "$PGDATA/pg_hba.conf" && rm "$PGDATA/pg_hba.conf.before-passwords" &&
    psql -U postgres -qc "SELECT pg_reload_conf()" >/dev/null'
STOCK="$(hba_sum)"
BEFORE="$(roles_sum)"
sed -i.bak 's#@postgres:#@db.example:#' "${ENV_FILE}"
guide require || fail "step 3 failed for an external Postgres"
[ "$(roles_sum)" = "${BEFORE}" ] || fail "an atlas role's password changed with an external Postgres"
! trusting || fail "a connection with no password was accepted"
new_env
pg 'cp /tmp/stock "$PGDATA/pg_hba.conf" && rm "$PGDATA/pg_hba.conf.before-passwords" &&
    psql -U postgres -qc "SELECT pg_reload_conf()" >/dev/null'

log "step 3, then step 3 again"
# Changed after step 2: the container still holds the earlier value.
PG_PW="$(openssl rand -hex 16)"
new_env
guide require || fail "step 3 failed"
guide require || fail "a second run failed"
for pw in "${PG_PW}" "${APP_PW}" "${MIGRATE_PW}"; do
    docker logs "$(pg_cid)" >"${OUT}" 2>&1
    ! grep -qF -- "${pw}" "${OUT}" || fail "the postgres log holds a password"
done
# The saved copy is still the file from before the change.
[ "$(pg 'sha256sum "$PGDATA/pg_hba.conf.before-passwords"' | awk '{print $1}')" = "${STOCK%% *}" ] ||
    fail "the saved copy is not the original"

log "step 4"
guide start || fail "step 4 failed"
wait_atlas
marker "upgraded"
[ "$(atlas_binary)" != "${OLD_ATLAS}" ] || fail "the two releases have the same server binary; going back proves nothing"
check_db_auth "$(pg_cid)" "${ENV_FILE}"

log "restart"
"${COMPOSE[@]}" restart postgres atlas >"${OUT}" 2>&1 || fail "restart failed"
wait_atlas
marker "restarted"
check_db_auth "$(pg_cid)" "${ENV_FILE}"

log "go back after step 4, keeping the new .env"
checkout old
guide go-back || fail "${OLD_REF} did not start on the upgraded volume"
went_back "rolled back, new .env"
check_db_auth "$(pg_cid)" "${ENV_FILE}"

log "go back with the old .env: saved pg_hba.conf first"
checkout new
guide restore-hba || fail "restoring the saved file failed"
checkout old
old_env
guide go-back || fail "${OLD_REF} did not start with the old .env"
went_back "rolled back, old .env"
trusting || fail "the saved file did not bring the old behaviour back"

log "ALL ASSERTIONS PASSED"
