#!/usr/bin/env bash
# security-atlas — run the documented backup and restore commands (#3469).
#
# The shell blocks in docs-site/docs/backup-restore.md and upgrade.md that
# carry a `<!-- restore-test: NAME -->` marker are extracted from the pages
# and run here, unchanged apart from the STAMP placeholder, so a page edit
# that breaks a command fails CI.
#
# Not run: fetching, encrypting and offsite copies (age, rclone), the MinIO
# mirror, the signed-export verify (it needs a browser) and the git checkout
# of a rollback.
#
# The blocks say `docker compose -f deploy/docker/docker-compose.yml
# --env-file deploy/docker/.env`. This script writes that .env itself (and
# refuses if one exists) and sets COMPOSE_PROJECT_NAME, which overrides the
# file's `name:`, so it never touches a real `security-atlas` stack.
#
# The external Postgres blocks call `psql` and `pg_dump` on the host. The page
# asks for the server's major version, and a runner's own may be newer (its
# dumps then fail to restore), so this script puts 16 on PATH from the server
# image.
#
# Needs docker (with `--network host`), curl and shasum. Ports and the web
# subnet can be moved with the RESTORE_TEST_* variables below.
#
# Usage: deploy/docker/test-backup-restore.sh

set -euo pipefail

REPO_ROOT="$(cd "$(dirname "$0")/../.." && pwd)"
cd "${REPO_ROOT}"

export COMPOSE_PROJECT_NAME="${RESTORE_TEST_PROJECT:-sa-restore-test}"
EXT="${COMPOSE_PROJECT_NAME}-external"
ENV_FILE="deploy/docker/.env"
COMPOSE=(docker compose -f deploy/docker/docker-compose.yml --env-file "${ENV_FILE}")
# The default ports, here and in write_env, stay below 32768: Linux hands out
# 32768-60999 to outgoing connections, so one of those can be taken already.
ATLAS_PORT="${RESTORE_TEST_ATLAS_PORT:-28080}"
BACKUP_DOC="docs-site/docs/backup-restore.md"
UPGRADE_DOC="docs-site/docs/upgrade.md"

log()  { echo "[test-backup-restore] $*"; }
fail() {
    echo "[test-backup-restore] FAIL: $*" >&2
    [ -f "${OUT:-}" ] && { echo "---- last block output ----" >&2; cat "${OUT}" >&2; }
    "${COMPOSE[@]}" logs --no-color --tail=100 2>&1 || true
    exit 1
}

case "${COMPOSE_PROJECT_NAME}" in
    security-atlas | security-atlas-edge) echo "refusing to run against project ${COMPOSE_PROJECT_NAME}" >&2; exit 2 ;;
esac
for f in "${ENV_FILE}" drill.sql.gz drill.sql.gz.sha256; do
    [ -e "$f" ] && { echo "refusing to overwrite $f; move it away first" >&2; exit 2; }
done
if [ -n "$(docker volume ls -q --filter "label=com.docker.compose.project=${COMPOSE_PROJECT_NAME}")" ]; then
    echo "project ${COMPOSE_PROJECT_NAME} already has volumes; not mine to delete" >&2
    exit 2
fi
for tool in curl shasum; do
    command -v "$tool" >/dev/null || { echo "$tool is not on PATH" >&2; exit 2; }
done

WORK="$(mktemp -d)"
OUT="${WORK}/block.out"
MADE_FILES=()
cleanup() {
    log "tearing down"
    "${COMPOSE[@]}" down -v --remove-orphans >/dev/null 2>&1 || true
    docker rm -f -v "${EXT}" >/dev/null 2>&1 || true
    rm -f "${ENV_FILE}" drill.sql.gz drill.sql.gz.sha256
    for f in ${MADE_FILES[@]+"${MADE_FILES[@]}"}; do rm -f "$f" "$f.sha256"; done
    rm -rf "${WORK}"
}
trap cleanup EXIT

DB_PG_PW="$(openssl rand -hex 32)"
DB_APP_PW="$(openssl rand -hex 32)"
DB_MIGRATE_PW="$(openssl rand -hex 32)"
write_env() {
    cat >"${ENV_FILE}" <<EOF
POSTGRES_PASSWORD=${DB_PG_PW}
ATLAS_APP_PASSWORD=${DB_APP_PW}
ATLAS_MIGRATE_PASSWORD=${DB_MIGRATE_PW}
MINIO_ROOT_USER=test-minio-user
MINIO_ROOT_PASSWORD=test-minio-password
BEARER_HASH_KEY=test-bearer-hash-key-deterministic-value
ATLAS_BOOTSTRAP_TOKEN=test-bootstrap-token-deterministic-value
ATLAS_DEFAULT_USER_EMAIL=admin@example.com
ATLAS_DEFAULT_USER_PASSWORD=test-default-user-password
DATABASE_URL_APP=postgres://atlas_app:${DB_APP_PW}@postgres:5432/security_atlas?sslmode=disable
DATABASE_URL_MIGRATE=postgres://atlas_migrate:${DB_MIGRATE_PW}@postgres:5432/security_atlas?sslmode=disable
ATLAS_HTTP_PORT=${ATLAS_PORT}
ATLAS_GRPC_PORT=${RESTORE_TEST_GRPC_PORT:-28051}
POSTGRES_PORT=${RESTORE_TEST_PG_PORT:-25460}
NATS_PORT=${RESTORE_TEST_NATS_PORT:-24222}
NATS_MONITOR_PORT=${RESTORE_TEST_NATS_MONITOR_PORT:-28222}
MINIO_PORT=${RESTORE_TEST_MINIO_PORT:-29000}
MINIO_CONSOLE_PORT=${RESTORE_TEST_MINIO_CONSOLE_PORT:-29001}
WEB_PORT=${RESTORE_TEST_WEB_PORT:-23000}
ATLAS_BFF_SUBNET=${RESTORE_TEST_BFF_PREFIX:-10.126.34}.0/29
WEB_BFF_IP=${RESTORE_TEST_BFF_PREFIX:-10.126.34}.2
ATLAS_BFF_IP=${RESTORE_TEST_BFF_PREFIX:-10.126.34}.3
EOF
}

# block DOC NAME — the ```sh block that follows the marker.
block() {
    local n
    n="$(grep -c "^<!-- restore-test: $2 -->\$" "$1" || true)"
    [ "$n" = 1 ] || fail "$1: want one restore-test marker '$2', found $n"
    awk -v m="<!-- restore-test: $2 -->" '
        $0 == m { seen = 1; next }
        seen && !open && /^```sh$/ { open = 1; next }
        seen && !open && NF { exit }
        open && /^```$/ { exit }
        open { print }
    ' "$1"
}

# run DOC NAME [DUMP] — run a block the way an operator pastes it, with the
# STAMP placeholder line pointed at DUMP. Sets RC and ${OUT}.
run() {
    block "$1" "$2" >"${WORK}/$2.sh"
    [ -s "${WORK}/$2.sh" ] || fail "$1: no sh block after marker '$2'"
    if [ -n "${3:-}" ]; then
        grep -q '^DUMP=".*STAMP\.sql\.gz"' "${WORK}/$2.sh" || fail "$2: no STAMP placeholder line"
        sed "s|^DUMP=\".*STAMP\\.sql\\.gz\"|DUMP=\"$3\"|" "${WORK}/$2.sh" >"${WORK}/$2.run.sh"
        mv "${WORK}/$2.run.sh" "${WORK}/$2.sh"
    fi
    log "running block '$2'"
    RC=0
    bash "${WORK}/$2.sh" </dev/null >"${OUT}" 2>&1 || RC=$?
}

# expect_ok / expect_stop MARKER — the block succeeded and said MARKER, or
# exited non-zero without saying it.
expect_ok() {
    [ "${RC}" = 0 ] || fail "block exited ${RC}"
    grep -q "$1" "${OUT}" || fail "block did not print '$1'"
}
expect_stop() {
    [ "${RC}" != 0 ] || fail "block exited 0; want a failure"
    if grep -q "$1" "${OUT}"; then fail "block printed '$1' on a failure"; fi
}

sql()  { "${COMPOSE[@]}" exec -T postgres psql -U postgres -d "${2:-security_atlas}" -tA -v ON_ERROR_STOP=1 -c "$1" </dev/null; }
esql() { psql -w -U postgres -d "${2:-security_atlas}" -tA -v ON_ERROR_STOP=1 -c "$1" </dev/null; }

MARKER_INSERT="INSERT INTO tenants (id, name) VALUES"
MARKERS="SELECT coalesce(string_agg(name, ',' ORDER BY name), '') FROM tenants WHERE name LIKE 'marker-%'"
SHAPE="SELECT (SELECT count(*) FROM schema_migrations) || '/' || (SELECT count(*) FROM pg_policies WHERE schemaname = 'public')"
DATABASES="SELECT string_agg(datname, ',' ORDER BY datname) FROM pg_database WHERE datname LIKE '%atlas%'"

add_marker()  { "$1" "${MARKER_INSERT} (gen_random_uuid(), '$2')" >/dev/null; }
expect_eq()   { [ "$2" = "$3" ] || fail "$1: got '$2', want '$3'"; }
state()       { echo "$(sql "${MARKERS}") $(sql "${SHAPE}") $(sql "${DATABASES}" postgres)"; }

wait_atlas() {
    for _ in $(seq 1 90); do
        curl -fsS "http://127.0.0.1:${ATLAS_PORT}/health" >/dev/null 2>&1 && return 0
        sleep 2
    done
    fail "atlas /health did not answer"
}
sign_in() {
    local code
    code="$(curl -sS -o "${WORK}/login.json" -w '%{http_code}' -X POST -H 'Content-Type: application/json' \
        --data '{"tenant_id":"00000000-0000-4000-8000-000000000001","email":"admin@example.com","password":"test-default-user-password"}' \
        "http://127.0.0.1:${ATLAS_PORT}/auth/local/login")"
    expect_eq "sign-in after restore" "${code}" 200
}

# new_dump — the dump a backup block just reported.
new_dump() {
    DUMP="$(sed -n 's/^BACKUP OK: //p; s/^CHECKPOINT OK: //p' "${OUT}")"
    [ -s "${DUMP}" ] || fail "no dump named by the block"
    MADE_FILES+=("${DUMP}")
}

# ---------------------------------------------------------------------
log "starting the bundle as project ${COMPOSE_PROJECT_NAME}"
write_env
name_line="$("${COMPOSE[@]}" config | sed -n 's/^name: //p')"
expect_eq "compose project" "${name_line}" "${COMPOSE_PROJECT_NAME}"

"${COMPOSE[@]}" up -d --build atlas >"${OUT}" 2>&1 || fail "up failed"
BOOT="$("${COMPOSE[@]}" ps -aq atlas-bootstrap)"
[ -n "${BOOT}" ] || fail "no atlas-bootstrap container"
expect_eq "atlas-bootstrap exit code" "$(docker wait "${BOOT}")" 0
wait_atlas

# ---------------------------------------------------------------------
# Backup, then write something newer.
add_marker sql marker-in-backup
SHAPE_AT_BACKUP="$(sql "${SHAPE}")"
run "${BACKUP_DOC}" backup
expect_ok "BACKUP OK"
new_dump
GOOD="${DUMP}"
add_marker sql marker-later

# ---------------------------------------------------------------------
# Every way of getting it wrong stops non-zero and changes nothing.
BEFORE="$(state)"
ATLAS_CID="$("${COMPOSE[@]}" ps -q atlas)"
unchanged() {
    expect_eq "$1: database" "$(state)" "${BEFORE}"
    expect_eq "$1: atlas still running" "$(docker inspect -f '{{.State.Running}}' "${ATLAS_CID}")" true
}

run "${BACKUP_DOC}" restore # placeholder not edited: no such file
expect_stop "RESTORE COMPLETE"
unchanged "unedited placeholder"

BAD="atlas-pg-restore-test-bad.sql.gz"
MADE_FILES+=("${BAD}")

cp "${GOOD}" "${BAD}"
shasum -a 256 "${BAD}" >"${BAD}.sha256"
printf 'x' >>"${BAD}"
run "${BACKUP_DOC}" restore "${BAD}"
expect_stop "RESTORE COMPLETE"
unchanged "checksum mismatch"

gunzip -c "${GOOD}" | sed -n '1,50p' | gzip -c >"${BAD}"
shasum -a 256 "${BAD}" >"${BAD}.sha256"
run "${BACKUP_DOC}" restore "${BAD}"
expect_stop "RESTORE COMPLETE"
unchanged "incomplete dump with a matching checksum"

sed -i.bak '/^POSTGRES_PASSWORD=/d' "${ENV_FILE}"
run "${BACKUP_DOC}" restore "${GOOD}"
mv "${ENV_FILE}.bak" "${ENV_FILE}"
expect_stop "RESTORE COMPLETE"
unchanged "missing required variable"

# A complete dump of some other database is refused.
"${COMPOSE[@]}" exec -T postgres pg_dump -U postgres -d postgres --no-owner </dev/null | gzip -c >"${BAD}"
shasum -a 256 "${BAD}" >"${BAD}.sha256"
run "${BACKUP_DOC}" restore "${BAD}"
expect_stop "RESTORE COMPLETE"
unchanged "dump of the wrong database"

# A statement that fails part way through a complete, matching dump stops the
# restore before the swap.
gunzip -c "${GOOD}" \
    | awk '/^COPY public\.schema_migrations / { print "SELECT restore_test_no_such_column;" } { print }' \
    | gzip -c >"${BAD}"
shasum -a 256 "${BAD}" >"${BAD}.sha256"
run "${BACKUP_DOC}" restore "${BAD}"
expect_stop "RESTORE COMPLETE"
grep -q '^ERROR: .*restore_test_no_such_column' "${OUT}" || fail "the restore did not stop on the SQL error"
expect_eq "SQL error: live database" "$(sql "${MARKERS}") $(sql "${SHAPE}")" "${BEFORE% *}"

# A pg_dump that fails leaves no checksum behind.
"${COMPOSE[@]}" stop postgres >/dev/null 2>&1
ls atlas-pg-*.sha256 >"${WORK}/before.ls"
sleep 1 # the dump name carries the second
run "${BACKUP_DOC}" backup
ls atlas-pg-*.sha256 >"${WORK}/after.ls"
for f in atlas-pg-*.sql.gz; do
    [ -e "$f.sha256" ] || { MADE_FILES+=("$f"); }
done
expect_stop "BACKUP OK"
cmp -s "${WORK}/before.ls" "${WORK}/after.ls" || fail "a failed pg_dump wrote a checksum"
"${COMPOSE[@]}" up -d --wait postgres atlas >"${OUT}" 2>&1 || fail "restart failed"
wait_atlas

# ---------------------------------------------------------------------
# Restore into an install with newer data, with a session held open.
"${COMPOSE[@]}" exec -d postgres psql -U postgres -d security_atlas -c 'SELECT pg_sleep(900)'
sleep 2
run "${BACKUP_DOC}" restore "${GOOD}"
expect_ok "RESTORE COMPLETE"
expect_eq "newer install: rows" "$(sql "${MARKERS}")" marker-in-backup
expect_eq "newer install: migrations/policies" "$(sql "${SHAPE}")" "${SHAPE_AT_BACKUP}"
expect_eq "newer install: the old database is kept" \
    "$(sql "${MARKERS}" security_atlas_before_restore)" marker-in-backup,marker-later

# A second run must not overwrite the kept copy.
BEFORE="$(state)"
run "${BACKUP_DOC}" restore "${GOOD}"
expect_stop "RESTORE COMPLETE"
# Only the scratch copy, which the next run replaces, is new.
expect_eq "second run" "$(state)" "${BEFORE/security_atlas,/atlas_restore,security_atlas,}"
run "${BACKUP_DOC}" restore-old-copy
[ "${RC}" = 0 ] || fail "renaming the earlier copy failed"

run "${BACKUP_DOC}" app-start
[ "${RC}" = 0 ] || fail "starting the app after restore failed"
wait_atlas
sign_in

# ---------------------------------------------------------------------
# The drill restores beside the live database and cleans up after itself.
run "${BACKUP_DOC}" drill-restore
expect_ok "DRILL RESTORE COMPLETE"
run "${BACKUP_DOC}" drill-verify
expect_ok "mismatches=0"
expect_eq "drill: live and restored counts" \
    "$(sed -n 's/^security_atlas|//p' "${OUT}")" "$(sed -n 's/^atlas_drill|//p' "${OUT}")"
grep -q '^atlas_drill|' "${OUT}" || fail "drill printed no counts"
if [ -e drill.sql.gz ] || [ -e drill.sql.gz.sha256 ]; then fail "the drill left its dump behind"; fi
expect_eq "drill: scratch database removed" \
    "$(sql "SELECT count(*) FROM pg_database WHERE datname = 'atlas_drill'" postgres)" 0

# ---------------------------------------------------------------------
# upgrade.md: checkpoint and roll back.
run "${UPGRADE_DOC}" checkpoint
expect_ok "CHECKPOINT OK"
new_dump
add_marker sql marker-after-checkpoint
run "${UPGRADE_DOC}" rollback-restore "${DUMP}"
expect_ok "RESTORE COMPLETE"
expect_eq "rollback: rows" "$(sql "${MARKERS}")" marker-in-backup

# ---------------------------------------------------------------------
# External Postgres: a second server with password authentication, reached
# from the host.
log "starting a separate Postgres for the external blocks"
EXT_PG_PW="$(openssl rand -hex 32)"
EXT_MIGRATE_PW="$(openssl rand -hex 32)"
POSTGRES_PASSWORD="${EXT_PG_PW}" docker run -d --name "${EXT}" -e POSTGRES_PASSWORD \
    -p 127.0.0.1::5432 postgres:16-alpine >/dev/null
export PGHOST=127.0.0.1 PGPASSFILE="${WORK}/pgpass" ADMIN_USER=postgres
HOST_PATH="${PATH}"
mkdir "${WORK}/bin"
for tool in psql pg_dump; do
    cat >"${WORK}/bin/${tool}" <<EOF
#!/bin/sh
exec docker run --rm -i --network host --user $(id -u):$(id -g) \\
    -e PGHOST -e PGPORT -e PGPASSFILE -v "${WORK}:${WORK}" \\
    -v "${REPO_ROOT}:${REPO_ROOT}:ro" -w "${REPO_ROOT}" \\
    postgres:16-alpine ${tool} "\$@"
EOF
    chmod +x "${WORK}/bin/${tool}"
done
export PATH="${WORK}/bin:${PATH}"
PGPORT="$(docker port "${EXT}" 5432/tcp | sed -n '1s/.*://p')"
export PGPORT
cat >"${PGPASSFILE}" <<EOF
*:*:*:postgres:${EXT_PG_PW}
*:*:*:atlas_migrate:${EXT_MIGRATE_PW}
EOF
chmod 600 "${PGPASSFILE}"
for _ in $(seq 1 60); do
    esql 'SELECT 1' postgres >/dev/null 2>&1 && break
    sleep 1
done

new_external_database() {
    esql 'CREATE DATABASE security_atlas' postgres >/dev/null
    psql -w -U postgres -d security_atlas -v ON_ERROR_STOP=1 -q \
        -f migrations/bootstrap/01-roles.sql </dev/null
}
new_external_database
psql -w -U postgres -d security_atlas -v ON_ERROR_STOP=1 -q >/dev/null <<EOF
ALTER ROLE atlas_migrate PASSWORD '${EXT_MIGRATE_PW}';
EOF
gunzip -c "${GOOD}" | psql -w -U atlas_migrate -d security_atlas -v ON_ERROR_STOP=1 -q >/dev/null

sleep 1
# Without PGHOST, libpq would quietly use whatever server is local.
PGHOST='' run "${BACKUP_DOC}" external-backup
expect_stop "BACKUP OK"
run "${BACKUP_DOC}" external-backup
expect_ok "BACKUP OK"
new_dump
EXT_DUMP="${DUMP}"
add_marker esql marker-later

BEFORE="$(esql "${MARKERS}") $(esql "${DATABASES}" postgres)"
PGHOST='' run "${BACKUP_DOC}" external-restore "${EXT_DUMP}"
expect_stop "RESTORE COMPLETE"
expect_eq "external, PGHOST unset" "$(esql "${MARKERS}") $(esql "${DATABASES}" postgres)" "${BEFORE}"
ADMIN_USER='' run "${BACKUP_DOC}" external-restore "${EXT_DUMP}"
expect_stop "RESTORE COMPLETE"
expect_eq "external, ADMIN_USER unset" "$(esql "${MARKERS}") $(esql "${DATABASES}" postgres)" "${BEFORE}"

run "${BACKUP_DOC}" external-restore "${EXT_DUMP}"
expect_ok "RESTORE COMPLETE"
expect_eq "external, newer: rows" "$(esql "${MARKERS}")" marker-in-backup
expect_eq "external, newer: migrations/policies" "$(esql "${SHAPE}")" "${SHAPE_AT_BACKUP}"

log "external: into an empty database"
esql 'DROP DATABASE security_atlas' postgres >/dev/null
esql 'DROP DATABASE security_atlas_before_restore' postgres >/dev/null
new_external_database
run "${BACKUP_DOC}" external-restore "${EXT_DUMP}"
expect_ok "RESTORE COMPLETE"
expect_eq "external, empty: rows" "$(esql "${MARKERS}")" marker-in-backup
expect_eq "external, empty: migrations/policies" "$(esql "${SHAPE}")" "${SHAPE_AT_BACKUP}"
unset PGHOST PGPORT PGPASSFILE ADMIN_USER
PATH="${HOST_PATH}"

# ---------------------------------------------------------------------
log "into an empty install: every volume removed first"
"${COMPOSE[@]}" down -v --remove-orphans >"${OUT}" 2>&1 || fail "down failed"
run "${BACKUP_DOC}" restore "${GOOD}"
expect_ok "RESTORE COMPLETE"
expect_eq "empty install: rows" "$(sql "${MARKERS}")" marker-in-backup
expect_eq "empty install: migrations/policies" "$(sql "${SHAPE}")" "${SHAPE_AT_BACKUP}"
run "${BACKUP_DOC}" app-start
[ "${RC}" = 0 ] || fail "starting the app on the restored empty install failed"
wait_atlas
sign_in

log "ALL ASSERTIONS PASSED"
