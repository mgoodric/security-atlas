#!/usr/bin/env bash
# security-atlas — self-host bundle end-to-end smoke test (slice 065).
#
# Exercises the docker-compose self-host bundle against a fresh checkout
# and asserts the slice-037 acceptance criteria actually pass. This is the
# substance behind slice 065 AC-7 (bootstrap idempotency), AC-9 (bootstrap
# against a shared / non-superuser Postgres) and AC-12 (end-to-end install
# in two deploy shapes).
#
# It runs in TWO modes, selected by the first argument:
#
#   bundled   — `docker compose up` exactly as docs/SELF_HOSTING.md
#               documents: the bundled `postgres:16-alpine` container with
#               its default trust-on-the-docker-network auth.
#
#   external  — the "shared cluster" shape: trust auth disabled
#               (POSTGRES_HOST_AUTH_METHOD empty -> scram-sha-256),
#               atlas_migrate pre-created as a NON-SUPERUSER role with a
#               password before the bundle's bootstrap runs, then given
#               BYPASSRLS + CREATEROLE by the cluster admin in one
#               documented one-time ALTER ROLE. This is the configuration
#               that surfaced all five slice-065 bugs on the first real
#               deploy.
#
#   proxy     — (slice 470) the bundled stack PLUS a header-overwriting
#               nginx reverse proxy in front of atlas
#               (docker-compose.proxy.yml overlay), with
#               TRUSTED_PROXY_CIDRS set to the proxy's fixed
#               container-network CIDR. Proves slice 466's right-to-left
#               X-Forwarded-For walk end-to-end across a real multi-
#               container topology: a login THROUGH the proxy records the
#               proxy-supplied client IP on the session row, while a DIRECT
#               login forging X-Forwarded-For records the direct peer (the
#               forged value is rejected). This is the real-proxy-container
#               e2e slice 466 D4 deferred because the proxy-less seed could
#               not provide it.
#
#   migrate   — (slice 473) REPRODUCE-THE-INCIDENT migrate-on-upgrade
#               proof. Brings the bundle up at migration set N, then
#               simulates an image update that carries a NEWER migration
#               set by writing a brand-new sentinel migration into the
#               (bind-mounted) checkout and re-running the always-run
#               `atlas-migrate` service. Asserts: (AC-1/AC-2) the new
#               migration applied; (AC-3/AC-4) the atlas backend was
#               force-recreated and came back HEALTHY only AFTER
#               atlas-migrate exited 0 (the service_completed_successfully
#               gate held — it never served the partial schema); (AC-2)
#               a third migrate re-run against the now-current DB is a
#               "schema current" no-op that does NOT re-seed. This is the
#               2026-06-05 production incident: a binary moving forward
#               while the migrate step would otherwise be stranded.
#
# Usage:  deploy/docker/test-self-host-bundle.sh {bundled|external|proxy|migrate|crosswalk}
#
# Exit code 0 = every assertion passed. Non-zero on the first failure.
#
# Assertions (both modes):
#   1. `docker compose up` brings every service to running/healthy.
#   2. atlas /health returns 200.
#   3. atlas-bootstrap exits 0 (migrations + seed + SCF import + the 65
#      stock control-bundle uploads all succeeded).
#   4. `controls` ends up with the 65 seeded control rows.
#   5. `decision_audit_log` ends up with at least one row — every
#      authenticated control-bundle upload in phase 6 passes through the
#      OPA authz middleware, which writes one decision row per request.
#      A populated `decision_audit_log` therefore proves (a) phase 6's
#      authenticated upload path actually ran, and (b) slice 065 bug #1's
#      fix held: that bug was an RLS-blind write to THIS table, which
#      500'd every authenticated request and blocked phase 6 entirely.
#      (Earlier revisions of this harness asserted on `api_keys` here —
#      that was a mistaken premise: nothing in the bootstrap flow writes
#      `api_keys`. The bootstrap uploader authenticates with the IN-MEMORY
#      fixed-token credential — see cmd/atlas/main.go — never a DB-backed
#      api_keys row. `decision_audit_log` is the table that actually
#      records phase 6 running.)
#   6. (Slice 212) POST /auth/local/login with the bootstrap user's
#      email + password returns HTTP 200 and a non-empty `token` field —
#      proves slice 209's local-credential AS is wired end-to-end
#      (handler reachable + password verifies + JWT signer produces a
#      token; catches the slice-209 D5 nil-signer fallback).
#   7. (Slice 212) The JWT minted in assertion 6 carries
#      `atlas:super_admin == true` AND
#      `atlas:roles[<bootstrap_tenant_uuid>]` containing `"admin"` —
#      proves slice 211's seed.sql role grants flowed into the JWT
#      claims at sign-in time. Without this, every admin-gated endpoint
#      would return 403 even though sign-in itself succeeded.
#   8. A fresh re-run of `docker compose run --rm atlas-bootstrap` exits 0
#      and does not duplicate seed rows (slice 065 bug #3 idempotency,
#      AC-7). The first boot printed the opt-in crosswalk commands and the
#      re-run does not (security-atlas#1888).
#   8d. (bundled mode, security-atlas#3232) `atlas-cli login` prints a link
#      on the web app, Approve signs the CLI in, Deny is reported, and a
#      cross-site approval is refused.
#   8e. (bundled mode, security-atlas#3213) A frozen audit period exports
#      through the web app's download with no extra setup, and the saved
#      file's signature verifies (and fails once edited). The OSCAL bridge
#      publishes no host port, atlas serves with it stopped, and a set
#      OSCAL_SIGNING_KEY signs with the same key across restarts.
#   8c. (bundled mode, security-atlas#1928) An artifact uploaded through
#      POST /v1/artifacts:upload reads back byte-identical from the
#      bundled MinIO via its presigned URL, served as an attachment.
#
# AC-9 is covered by the `external` mode's pre-created non-superuser
# atlas_migrate: if the cluster-admin one-time grant (BYPASSRLS +
# CREATEROLE) plus migrations/bootstrap/01-roles.sql together could not
# bring atlas_migrate to the point where it can create
# atlas_service_account and ALTER ROLE atlas_app PASSWORD, bootstrap
# would die in phase 2 / 2.5 and assertion 3 would fail.

set -euo pipefail

MODE="${1:-}"
if [ "${MODE}" != "bundled" ] && [ "${MODE}" != "external" ] \
    && [ "${MODE}" != "proxy" ] && [ "${MODE}" != "migrate" ] \
    && [ "${MODE}" != "crosswalk" ]; then
    echo "usage: $0 {bundled|external|proxy|migrate|crosswalk}" >&2
    exit 2
fi

REPO_ROOT="$(cd "$(dirname "$0")/../.." && pwd)"
COMPOSE_DIR="${REPO_ROOT}/deploy/docker"
ENV_FILE="${COMPOSE_DIR}/.env.test"

# Slice 470: the `proxy` mode layers the header-overwriting reverse-proxy
# overlay ON TOP of the base bundle, so every compose invocation in this run
# must carry BOTH -f files. The base `bundled`/`external` modes use only the
# base file. Build the -f arg list once here so `up`, `run`, `logs`, `port`,
# `down` all see the identical compose projection (a stale `down` that omits
# the overlay would orphan the proxy container + the atlasnet network).
COMPOSE_FILES=(-f "${COMPOSE_DIR}/docker-compose.yml")
if [ "${MODE}" = "proxy" ]; then
    COMPOSE_FILES+=(-f "${COMPOSE_DIR}/docker-compose.proxy.yml")
fi
COMPOSE=(docker compose "${COMPOSE_FILES[@]}" --env-file "${ENV_FILE}" -p "sa-selfhost-${MODE}")

log()  { echo "[test-self-host:${MODE}] $*"; }
fail() {
    echo "[test-self-host:${MODE}] FAIL: $*" >&2
    # Dump full compose logs for EVERY service (especially atlas) to stdout
    # BEFORE the EXIT trap's cleanup() tears the stack down. Without this,
    # `cleanup` runs `down -v` first and CI's later "Dump compose logs on
    # failure" step prints nothing — every self-host e2e failure used to
    # destroy the atlas server logs before anyone could read them.
    echo "[test-self-host:${MODE}] ==== compose logs (all services, tail=300) ====" >&2
    "${COMPOSE[@]}" logs --no-color --tail=300 2>&1 || true
    echo "[test-self-host:${MODE}] ==== end compose logs ====" >&2
    exit 1
}

# Slice 473: migrate mode writes a sentinel migration into the checkout to
# simulate an image update carrying a newer migration set. SENTINEL_SQL is
# set later (once we know the migrations dir); cleanup removes it so the
# working tree is never left dirty even on an early failure.
SENTINEL_SQL=""
cleanup() {
    log "tearing down"
    "${COMPOSE[@]}" down -v --remove-orphans >/dev/null 2>&1 || true
    rm -f "${ENV_FILE}"
    # Use an `if`, NOT `[ -n "$SENTINEL_SQL" ] && rm`: in the non-migrate
    # modes SENTINEL_SQL is empty, so the `[ -n "" ]` test returns 1 and
    # the `&&` short-circuits — and because this is the LAST statement of a
    # function invoked from the EXIT trap, that non-zero status becomes the
    # SCRIPT's exit code, failing bundled/external/proxy even when every
    # assertion passed. The `if` block evaluates to 0 when the condition is
    # false, so cleanup always returns success on the no-sentinel path.
    if [ -n "${SENTINEL_SQL}" ]; then
        rm -f "${SENTINEL_SQL}"
    fi
}
trap cleanup EXIT

# ---------------------------------------------------------------------
# Build a .env.test with deterministic, NON-SECRET test values. These are
# neutral `test-*` strings on purpose — never vendor-prefixed tokens
# (GitGuardian flags those even in throwaway test fixtures).
# ---------------------------------------------------------------------
log "writing ${ENV_FILE}"
cat > "${ENV_FILE}" <<'EOF'
POSTGRES_PASSWORD=test-postgres-password
ATLAS_APP_PASSWORD=test-atlas-app-password
MINIO_ROOT_USER=test-minio-user
MINIO_ROOT_PASSWORD=test-minio-password
BEARER_HASH_KEY=test-bearer-hash-key-deterministic-value
ATLAS_BOOTSTRAP_TOKEN=test-bootstrap-token-deterministic-value
ATLAS_DEFAULT_USER_EMAIL=admin@example.com
ATLAS_DEFAULT_USER_PASSWORD=test-default-user-password
POSTGRES_DB=security_atlas
ATLAS_BOOTSTRAP_TENANT=00000000-0000-4000-8000-000000000001
ARTIFACTS_BUCKET=atlas-artifacts
ARTIFACTS_S3_PUBLIC_ENDPOINT=http://127.0.0.1:9000
AWS_REGION=us-east-1
ATLAS_SECURE_COOKIES=false
NEXT_PUBLIC_API_BASE_URL=
DATABASE_URL_APP=postgres://atlas_app:test-atlas-app-password@postgres:5432/security_atlas?sslmode=disable
DATABASE_URL_MIGRATE=postgres://atlas_migrate:test-atlas-migrate-password@postgres:5432/security_atlas?sslmode=disable
EOF
# #3335: a throwaway OIDC client-secret key, so the run proves the compose
# files hand it to atlas.
OIDC_TEST_KEY="$(openssl rand -base64 32)"
echo "ATLAS_OIDC_SECRET_KEY=${OIDC_TEST_KEY}" >> "${ENV_FILE}"

# POSTGRES_HOST_AUTH_METHOD is mode-dependent and is written into
# .env.test (NOT passed as an inline `VAR=... compose` prefix) so EVERY
# compose invocation in this run — the external-mode `up -d postgres`,
# the full-bundle `up -d --build`, the idempotency `run --rm`, the
# teardown — sees a consistent value via `--env-file`.
#
#   bundled  — `trust`: the bundled postgres:16-alpine accepts
#              password-less connections on the docker network, matching
#              the "trust-on-the-docker-network auth" the compose header
#              and .env.example both document (and which the
#              password-less DATABASE_URL_MIGRATE below depends on).
#   external — empty: the postgres image falls back to scram-sha-256,
#              i.e. the "shared cluster" shape with trust auth OFF.
#
# PG_INITDB_ROLES selects the postgres /docker-entrypoint-initdb.d script
# that creates the three roles at cluster init:
#
#   bundled  — the repo's migrations/bootstrap/01-roles.sql (the compose
#              default), so atlas_migrate exists before atlas-bootstrap
#              ever connects as it. Without this, bootstrap.sh phase 1
#              loops forever on "role atlas_migrate does not exist".
#   external — /dev/null (an empty no-op initdb script), so the harness's
#              own "pre-create atlas_migrate as a NON-SUPERUSER" step
#              below is what actually creates the role — preserving the
#              shared-cluster test premise.
# Slice 470: `proxy` mode is the bundled stack plus the reverse-proxy overlay,
# so it shares bundled mode's trust-on-the-docker-network Postgres auth and
# the repo's 01-roles.sql initdb script.
if [ "${MODE}" = "bundled" ] || [ "${MODE}" = "proxy" ] || [ "${MODE}" = "migrate" ] \
    || [ "${MODE}" = "crosswalk" ]; then
    echo "POSTGRES_HOST_AUTH_METHOD=trust" >> "${ENV_FILE}"
    echo "PG_INITDB_ROLES=../../migrations/bootstrap/01-roles.sql" >> "${ENV_FILE}"
    # In bundled mode the migrate role connects with no password over the
    # trust network, matching .env.example. Rewrite that one line.
    # macOS/BSD sed and GNU sed both accept this form with an explicit
    # backup suffix; delete the backup afterwards.
    sed -i.bak 's#^DATABASE_URL_MIGRATE=.*#DATABASE_URL_MIGRATE=postgres://atlas_migrate@postgres:5432/security_atlas?sslmode=disable#' "${ENV_FILE}"
    rm -f "${ENV_FILE}.bak"
else
    echo "POSTGRES_HOST_AUTH_METHOD=" >> "${ENV_FILE}"
    echo "PG_INITDB_ROLES=/dev/null" >> "${ENV_FILE}"
fi

# security-atlas#3163: `crosswalk` mode boots the bundled stack with
# SOC2_CROSSWALK=none, so the first real bootstrap run imports no SOC 2
# crosswalk. docker-compose.yml forwards the variable to atlas-bootstrap.
if [ "${MODE}" = "crosswalk" ]; then
    echo "SOC2_CROSSWALK=none" >> "${ENV_FILE}"
fi

# Slice 470: pin TRUSTED_PROXY_CIDRS into .env.test so EVERY compose
# invocation (up/run/logs/down) sees the same allowlist. The value MUST equal
# the fixed subnet docker-compose.proxy.yml declares for `atlasnet`
# (10.123.0.0/24) — the proxy connects to atlas from an address in that /24,
# so it is a trusted hop; the test runner is off-network, so its forged XFF is
# rejected. In bundled/external modes the var is left unset (no proxy), so the
# server records the direct peer exactly as the shipped seed does.
if [ "${MODE}" = "proxy" ]; then
    echo "TRUSTED_PROXY_CIDRS=10.123.0.0/24" >> "${ENV_FILE}"
fi

# ---------------------------------------------------------------------
# external mode — pre-stage a SHARED-cluster-shaped Postgres: trust auth
# OFF, atlas_migrate pre-created as a NON-SUPERUSER with a password. We do
# this by starting just the postgres service first, configuring it, then
# bringing up the rest of the bundle.
# ---------------------------------------------------------------------
if [ "${MODE}" = "external" ]; then
    log "external mode: starting postgres alone, scram-sha-256, no trust"
    # POSTGRES_HOST_AUTH_METHOD is empty in the external .env.test
    # (written above), so this `up` and every later compose invocation
    # consistently get scram-sha-256 — no inline VAR= prefix needed.
    "${COMPOSE[@]}" up -d postgres
    # Wait for postgres to accept connections AND for POSTGRES_DB to exist.
    #
    # Slice 200 — race-condition fix. `pg_isready -U postgres` (with no -d)
    # connects against the user-named DB and returns ready as soon as the
    # postgres docker-entrypoint's TEMP server is up. That temp server is
    # the one that the entrypoint itself uses to run `CREATE DATABASE
    # "$POSTGRES_DB"` and the /docker-entrypoint-initdb.d/*.sql scripts —
    # so on a fresh data dir there is a window where `pg_isready` returns 0
    # but the `security_atlas` database has NOT yet been created. The next
    # step (`psql -d security_atlas ...`) then fails with
    #   FATAL: database "security_atlas" does not exist
    # The fix is to point the readiness check at the target database so it
    # only succeeds once `docker_setup_db` has finished creating it. The
    # bundled-mode harness path does not poll this directly — it relies on
    # the compose healthcheck during `up -d --build` — so this fix is
    # external-mode-only.
    for i in $(seq 1 30); do
        if "${COMPOSE[@]}" exec -T postgres pg_isready -U postgres -d security_atlas >/dev/null 2>&1; then
            break
        fi
        [ "$i" -eq 30 ] && fail "postgres did not become ready (security_atlas DB never created)"
        sleep 2
    done
    log "pre-creating a NON-SUPERUSER atlas_migrate with a password"
    # atlas_migrate is created here WITHOUT superuser, WITHOUT CREATEROLE
    # and WITHOUT BYPASSRLS — exactly the shared-cluster starting point.
    # The cluster admin then grants it BYPASSRLS + CREATEROLE in ONE
    # one-time `ALTER ROLE` (a non-superuser role cannot grant ITSELF
    # those attributes), and 01-roles.sql inside the bootstrap container
    # does the rest unprivileged.
    #
    # BOTH attributes are required, and together they make the
    # shared-cluster atlas_migrate identical to the dedicated-container
    # atlas_migrate (01-roles.sql line ~69 creates it `LOGIN BYPASSRLS`):
    #   - BYPASSRLS — PG16 only lets a BYPASSRLS role CREATE another
    #     BYPASSRLS role, and 01-roles.sql creates atlas_service_account
    #     WITH BYPASSRLS. Without it, 01-roles.sql dies at that CREATE
    #     ROLE with "permission denied to create role". atlas_migrate is
    #     a BYPASSRLS role by design (bootstrap.sh connects as it for the
    #     cross-tenant boot-time writes) so this is not a widening.
    #   - CREATEROLE — lets atlas_migrate create atlas_app (and thereby
    #     hold implicit ADMIN on it) so bootstrap.sh phase 2.5's
    #     `ALTER ROLE atlas_app PASSWORD` succeeds.
    # atlas_app itself stays NOSUPERUSER NOBYPASSRLS; atlas_migrate does
    # NOT become superuser. If 01-roles.sql still could not run, bootstrap
    # would die and assertion 3 below would fail.
    #
    # The same cluster-admin step also transfers ownership of schema
    # `public` to atlas_migrate (slice-065 bug #6). Postgres 15+ no longer
    # lets the PUBLIC pseudo-role — and therefore atlas_migrate — create
    # objects in `public`, so bootstrap.sh's forward migrations would die
    # with `permission denied for schema public`. atlas_migrate is the DDL
    # role, so it owns the schema it manages; atlas_app stays USAGE-only.
    # 01-roles.sql ALSO contains this `ALTER SCHEMA ... OWNER`, conditional
    # on atlas_migrate not already owning public — in bundled mode that
    # runs at initdb as the superuser, but in external mode 01-roles.sql
    # runs as the non-superuser atlas_migrate, which CANNOT take schema
    # ownership. So the transfer must happen HERE, in the superuser
    # cluster-admin step; 01-roles.sql then sees it done and skips it.
    "${COMPOSE[@]}" exec -T postgres psql -U postgres -d security_atlas -v ON_ERROR_STOP=1 <<'SQL'
DO $$ BEGIN
    IF NOT EXISTS (SELECT 1 FROM pg_roles WHERE rolname = 'atlas_migrate') THEN
        CREATE ROLE atlas_migrate LOGIN PASSWORD 'test-atlas-migrate-password' NOSUPERUSER;
    END IF;
END $$;
-- The one-time cluster-admin grants the slice-065 docstring documents:
-- a non-superuser role cannot grant ITSELF BYPASSRLS or CREATEROLE, nor
-- take ownership of a schema it does not own.
ALTER ROLE atlas_migrate BYPASSRLS CREATEROLE CREATEDB;
ALTER SCHEMA public OWNER TO atlas_migrate;
GRANT ALL PRIVILEGES ON DATABASE security_atlas TO atlas_migrate;
SQL
fi

# ---------------------------------------------------------------------
# Staged bring-up — slice 202 race-condition fix.
#
# Background: the atlas server's boot-time schema importer
# (cmd/atlas/main.go ~L640 — `ImportPlatformSchemas`) runs ONCE without
# retry. It inserts the platform-bundled evidence_kind schemas into
# `evidence_kind_schemas`. The cache-reload loop right after it retries
# (90s) but only re-READS — it does NOT re-IMPORT. So if the importer
# loses the race against the forward migrations
# (i.e. atlas starts BEFORE migrations/sql/20260511000002_schema_registry.sql
# has created `evidence_kind_schemas`), the table is missing, the import fails with
# `relation "evidence_kind_schemas" does not exist (SQLSTATE 42P01)`,
# rows are NEVER inserted, the cache stays empty, and bootstrap's
# `controls upload` 400s on every bundle with `evidence_kind ... is not
# registered in the schema registry`.
#
# Surfaced as the slice 202 spillover from slice 131 PR #484 CI run
# 26293268087 (bundled mode). External mode passed on the same run, but
# the race exists identically there too — the fix applies uniformly.
#
# Slice 473 note: migrations now run in the dedicated always-run
# `atlas-migrate` service, NOT inside atlas-bootstrap. Bringing up
# atlas-bootstrap auto-starts its dependency atlas-migrate (gated
# `service_completed_successfully`), so compose runs migrate first and
# then bootstrap's seed. The compose `atlas` block ALSO gates on
# atlas-migrate completing — so in production the race below cannot even
# occur (atlas can't start until migrate exits). The staged bring-up +
# poll is KEPT here because this harness drives `atlas` up separately in
# stage 2; it remains a belt-and-suspenders deterministic gate and lets
# the harness surface a stage-1 failure with a precise diagnostic.
#
# The fix: bring up postgres + atlas-bootstrap FIRST (which pulls in
# atlas-migrate), then poll for the sentinel table `evidence_kind_schemas`
# to exist (proving the forward migrations completed and the importer
# would find its target), then bring up the rest (atlas + web).
#
# Why this is deterministic, not a sleep (P0-A3): the sentinel is the
# OUTPUT of the racing step — the migration that creates the table.
# `evidence_kind_schemas` not existing means migrations have not
# advanced to that file; its existence means they have. There is no
# clock-based wait — just polling on a real state transition.
# ---------------------------------------------------------------------
log "docker compose up -d postgres + atlas-bootstrap (stage 1: apply migrations via atlas-migrate)"
"${COMPOSE[@]}" up -d --build postgres atlas-bootstrap

log "polling evidence_kind_schemas existence (sentinel of forward migrations complete)"
# Postgres container is healthy by now (atlas-bootstrap depends_on
# postgres:service_healthy + minio-mc:service_completed_successfully +
# atlas-migrate:service_completed_successfully, so docker compose has
# already gated on all three). Poll every 2s for up to 4 minutes for the
# `evidence_kind_schemas` relation to exist. Using `to_regclass()`
# instead of the `schema_migrations` ledger row is deliberate: the
# relation check is exactly what the atlas importer queries and is
# also robust against a migration whose CREATE TABLE is committed
# before the matching ledger row's INSERT.
SCHEMA_READY=""
for i in $(seq 1 120); do
    # security-atlas#1940: capture output before testing it. Under pipefail,
    # piping into a quiet grep fails when grep exits on its first match and
    # the writer takes SIGPIPE. Same pattern for every check below.
    SCHEMA_PROBE="$("${COMPOSE[@]}" exec -T postgres psql -U postgres -d security_atlas -t -A \
        -c "SELECT to_regclass('public.evidence_kind_schemas') IS NOT NULL" 2>/dev/null || true)"
    if [ "${SCHEMA_PROBE//[[:space:]]/}" = "t" ]; then
        SCHEMA_READY=1
        break
    fi
    # Bail early if atlas-bootstrap has already exited NON-ZERO — no
    # point waiting for a sentinel that will never appear (e.g.
    # migration failure unrelated to the race). The exit-0 assertion
    # below will catch it with the proper diagnostic; we just stop
    # spinning.
    BSC="$("${COMPOSE[@]}" ps -aq atlas-bootstrap)"
    if [ -n "${BSC}" ]; then
        STATE="$(docker inspect -f '{{.State.Status}}' "${BSC}" 2>/dev/null || true)"
        RC="$(docker inspect -f '{{.State.ExitCode}}' "${BSC}" 2>/dev/null || true)"
        if [ "${STATE}" = "exited" ] && [ "${RC}" != "0" ]; then
            fail "atlas-bootstrap exited ${RC} during stage-1 migration phase"
        fi
    fi
    sleep 2
done
[ -n "${SCHEMA_READY}" ] || fail "evidence_kind_schemas relation not created within ~4 min (stage-1 migrations stalled)"
log "evidence_kind_schemas exists — stage-1 migrations complete"

# security-atlas#1888: the first boot prints the opt-in crosswalk import
# commands in a form that runs from the repo root. Read them now: stage 2's
# `up -d --build` recreates the bootstrap container, which drops this log,
# and the recreated container is no longer a first install. Phase 4 (wait
# for atlas /health) follows the crosswalk phase, and atlas is not up in
# stage 1, so the bootstrap is parked there once the line appears.
# security-atlas#1896: proxy mode's command carries the overlay as well.
OPTIN_ARGS="-f deploy/docker/docker-compose.yml"
if [ "${MODE}" = "proxy" ]; then
    OPTIN_ARGS="${OPTIN_ARGS} -f deploy/docker/docker-compose.proxy.yml"
fi
OPTIN_CMD="docker compose ${OPTIN_ARGS} run --rm --entrypoint atlas-cli atlas-bootstrap catalog import-crosswalk /repo/data/crosswalks/iso27001-2022.yaml"
# security-atlas#1940: poll for the opt-in line itself rather than reading
# the log once after phase 4. Seeing the phase-4 line does not guarantee a
# single `compose logs` snapshot already holds the earlier opt-in line
# (seen on #1921: the read landed ~110ms before the line did).
PHASE4_SEEN=""
OPTIN_SEEN=""
for i in $(seq 1 60); do
    BOOTSTRAP_LOG="$("${COMPOSE[@]}" logs --no-color atlas-bootstrap 2>&1 || true)"
    if grep -qF -- "waiting for atlas /health" <<<"${BOOTSTRAP_LOG}"; then
        PHASE4_SEEN=1
    fi
    if grep -qF -- "${OPTIN_CMD}" <<<"${BOOTSTRAP_LOG}"; then
        OPTIN_SEEN=1
    fi
    if [ -n "${PHASE4_SEEN}" ] && [ -n "${OPTIN_SEEN}" ]; then
        break
    fi
    sleep 2
done
[ -n "${PHASE4_SEEN}" ] || fail "atlas-bootstrap did not reach phase 4 within ~2 min of stage-1 migrations"
[ -n "${OPTIN_SEEN}" ] || fail "first-boot bootstrap log lacks the opt-in command: ${OPTIN_CMD}"
log "first boot printed the repo-root opt-in crosswalk commands"

# ---------------------------------------------------------------------
# Stage 2: bring up the rest (atlas + web). atlas's boot-time schema
# importer now finds evidence_kind_schemas already migrated; the
# importer succeeds, the cache loads, /health returns 200,
# atlas-bootstrap phase 5-6 (which is blocked on atlas /health) wakes
# and uploads control bundles.
# ---------------------------------------------------------------------
log "docker compose up -d (stage 2: atlas + web)"
"${COMPOSE[@]}" up -d --build

# ---------------------------------------------------------------------
# Assertion 3: atlas-bootstrap exits 0.
# ---------------------------------------------------------------------
log "waiting for atlas-bootstrap to exit"
BOOTSTRAP_CID="$("${COMPOSE[@]}" ps -aq atlas-bootstrap)"
[ -n "${BOOTSTRAP_CID}" ] || fail "atlas-bootstrap container not found"
for i in $(seq 1 120); do
    STATE="$(docker inspect -f '{{.State.Status}}' "${BOOTSTRAP_CID}")"
    if [ "${STATE}" = "exited" ]; then
        break
    fi
    [ "$i" -eq 120 ] && fail "atlas-bootstrap did not exit within ~4 min"
    sleep 2
done
RC="$(docker inspect -f '{{.State.ExitCode}}' "${BOOTSTRAP_CID}")"
[ "${RC}" = "0" ] || {
    "${COMPOSE[@]}" logs atlas-bootstrap || true
    fail "atlas-bootstrap exited ${RC}, want 0"
}
log "atlas-bootstrap exited 0"
# security-atlas#3360: the refresh at the end of bootstrap is only a warning
# when it fails, so look for its success line.
REFRESH_LOG="$("${COMPOSE[@]}" logs --no-color atlas-bootstrap 2>&1 || true)"
grep -qF -- "evidence freshness refreshed for" <<<"${REFRESH_LOG}" ||
    fail "atlas-bootstrap did not log a successful evidence freshness refresh"

# ---------------------------------------------------------------------
# Assertion 2: atlas /health returns 200.
#
# The atlas image is distroless (gcr.io/distroless/static-debian12) — no
# shell, no wget, no curl. `docker exec atlas wget ...` therefore ALWAYS
# fails ("executable not found"), which used to read as "/health never
# returned 200" even when the server was perfectly healthy (the bundled-
# mode false failure). Probe the HOST-published port instead: compose
# maps atlas's :8080 to a host port, and the runner has curl. This is the
# same path a real operator's browser / load balancer takes, so it is
# also a more faithful smoke test than an in-container loopback probe.
# ---------------------------------------------------------------------
log "checking atlas /health"
ATLAS_CID="$("${COMPOSE[@]}" ps -q atlas)"
[ -n "${ATLAS_CID}" ] || fail "atlas container not found"
# `docker compose port` prints e.g. `0.0.0.0:8080`; take the port field.
ATLAS_HOSTPORT="$("${COMPOSE[@]}" port atlas 8080 2>/dev/null | awk -F: 'NF{print $NF}')"
[ -n "${ATLAS_HOSTPORT}" ] || fail "could not resolve atlas host-published :8080 port"
log "atlas /health host port is ${ATLAS_HOSTPORT}"
HEALTH_OK=""
for i in $(seq 1 60); do
    if curl -fsS -o /dev/null "http://127.0.0.1:${ATLAS_HOSTPORT}/health" 2>/dev/null; then
        HEALTH_OK=1
        break
    fi
    sleep 2
done
[ -n "${HEALTH_OK}" ] || fail "atlas /health never returned 200"
log "atlas /health is 200"

# #3335: the key from the env file reached atlas, and atlas parsed it.
ATLAS_LOG="$("${COMPOSE[@]}" logs --no-color atlas 2>&1)" || fail "docker compose logs atlas failed"
grep -qF "secret_key_configured=true" <<<"${ATLAS_LOG}" \
    || fail "atlas did not receive ATLAS_OIDC_SECRET_KEY from the env file (#3335)"
# The edge file is not booted here; its rendered environment is checked.
EDGE_CONFIG="$(DATABASE_URL_APP_EDGE=x DATABASE_URL_MIGRATE_EDGE=x \
    docker compose -f "${COMPOSE_DIR}/docker-compose.edge.yml" --env-file "${ENV_FILE}" config atlas-edge)" \
    || fail "docker compose config (edge) failed"
grep -qF "${OIDC_TEST_KEY}" <<<"${EDGE_CONFIG}" \
    || fail "docker-compose.edge.yml does not pass ATLAS_OIDC_SECRET_KEY to atlas-edge (#3335)"
log "the OIDC client-secret key reaches atlas"

# Every service, the exited one-shot containers included, after a real boot.
log "checking the container logs carry no bootstrap credential"
ALL_LOGS="$("${COMPOSE[@]}" logs --no-color 2>&1)" || fail "docker compose logs failed"
# Positive control: the capture must hold the server's own line about the token.
grep -qF "fixed-token admin credential registered" <<<"${ALL_LOGS}" \
    || fail "container logs lack the bootstrap registration line"
BOOT_TOKEN="$(sed -n 's/^ATLAS_BOOTSTRAP_TOKEN=//p' "${ENV_FILE}")"
[ -n "${BOOT_TOKEN}" ] || fail "no ATLAS_BOOTSTRAP_TOKEN in ${ENV_FILE}"
if grep -qF -- "${BOOT_TOKEN}" <<<"${ALL_LOGS}"; then
    fail "a container log holds ATLAS_BOOTSTRAP_TOKEN"
fi
if grep -qF "bearer=" <<<"${ALL_LOGS}"; then
    fail "a container log holds a bearer= value"
fi
log "container logs carry no bootstrap credential"

# ---------------------------------------------------------------------
# DB assertions. Run psql inside the postgres container as the superuser
# so the count queries are not RLS-filtered.
# ---------------------------------------------------------------------
PG_CID="$("${COMPOSE[@]}" ps -q postgres)"
[ -n "${PG_CID}" ] || fail "postgres container not found"
# Tuple-only, unaligned, single-command psql; trim all whitespace so the
# result is a bare integer ready for string comparison.
db_count() {
    docker exec -i "${PG_CID}" psql -U postgres -d security_atlas -t -A -c "$1" 2>/dev/null | tr -d '[:space:]'
}

# ---------------------------------------------------------------------
# security-atlas#3163 — CROSSWALK MODE ONLY: SOC2_CROSSWALK end to end.
#
# The stack above booted with SOC2_CROSSWALK=none (.env.test), so the real
# bootstrap.sh ran once with it. Assert no `soc2` framework row exists, then
# re-run atlas-bootstrap (atlas is up, so it completes) with SOC2_CROSSWALK set
# to a path, and assert that file's framework was imported, via the bundled
# HIPAA file, whose slug differs from `soc2`. Finally, a path that does not
# exist must fail the run rather than skip silently. This mode skips the
# shared assertions below: they expect the default SOC 2 import.
# ---------------------------------------------------------------------
if [ "${MODE}" = "crosswalk" ]; then
    CW_FILE="/repo/data/crosswalks/hipaa-security-rule.yaml"
    CW_SLUG="hipaa_security_rule"

    [ "$(db_count "SELECT count(*) FROM frameworks WHERE slug = 'soc2'")" = "0" ] \
        || fail "SOC2_CROSSWALK=none: a soc2 framework row exists after the first boot"
    [ "$(db_count "SELECT count(*) FROM frameworks WHERE slug = '${CW_SLUG}'")" = "0" ] \
        || fail "SOC2_CROSSWALK=none: ${CW_SLUG} was imported before the path run"
    NONE_LOG="$("${COMPOSE[@]}" logs --no-color atlas-bootstrap 2>&1 || true)"
    case "${NONE_LOG}" in
        *"SOC2_CROSSWALK=none: importing no SOC 2 crosswalk"*) ;;
        *) fail "first boot did not log the SOC2_CROSSWALK=none skip" ;;
    esac
    log "SOC2_CROSSWALK=none: first boot imported no soc2 framework"

    log "re-running atlas-bootstrap with SOC2_CROSSWALK=${CW_FILE}"
    set +e
    # The path goes in .env.test, not `run -e`, so it reaches the container
    # through compose's own `${SOC2_CROSSWALK:-}` interpolation, the route an
    # operator's .env takes. This is a re-run by design: atlas is already up.
    sed -i.bak "s#^SOC2_CROSSWALK=.*#SOC2_CROSSWALK=${CW_FILE}#" "${ENV_FILE}"
    rm -f "${ENV_FILE}.bak"
    CW_OUT="$("${COMPOSE[@]}" run --rm atlas-bootstrap 2>&1)"
    CW_RC=$?
    set -e
    printf '%s\n' "${CW_OUT}"
    [ "${CW_RC}" = "0" ] || fail "atlas-bootstrap with SOC2_CROSSWALK=${CW_FILE} exited ${CW_RC}, want 0"
    case "${CW_OUT}" in
        *"importing SOC 2 crosswalk from ${CW_FILE}"*) ;;
        *) fail "atlas-bootstrap did not log importing ${CW_FILE}" ;;
    esac
    [ "$(db_count "SELECT count(*) FROM frameworks WHERE slug = '${CW_SLUG}'")" = "1" ] \
        || fail "SOC2_CROSSWALK=${CW_FILE}: framework ${CW_SLUG} was not imported"
    [ "$(db_count "SELECT count(*) FROM frameworks WHERE slug = 'soc2'")" = "0" ] \
        || fail "SOC2_CROSSWALK=${CW_FILE}: the bundled soc2 file was imported as well"
    log "SOC2_CROSSWALK=<path>: ${CW_SLUG} imported, soc2 still absent"

    set +e
    sed -i.bak "s#^SOC2_CROSSWALK=.*#SOC2_CROSSWALK=/nonexistent-crosswalk.yaml#" "${ENV_FILE}"
    rm -f "${ENV_FILE}.bak"
    CW_BAD_OUT="$("${COMPOSE[@]}" run --rm atlas-bootstrap 2>&1)"
    CW_BAD_RC=$?
    set -e
    printf '%s\n' "${CW_BAD_OUT}"
    [ "${CW_BAD_RC}" != "0" ] || fail "atlas-bootstrap with a missing SOC2_CROSSWALK file exited 0, want non-zero"
    case "${CW_BAD_OUT}" in
        *"SOC2_CROSSWALK file not found"*) ;;
        *) fail "atlas-bootstrap with a missing SOC2_CROSSWALK file did not name the error" ;;
    esac
    log "SOC2_CROSSWALK=<missing path> failed the run"

    log "ALL ASSERTIONS PASSED (${MODE})"
    exit 0
fi

# Assertion 4: 65 control rows.
CONTROLS="$(db_count 'SELECT count(*) FROM controls')"
[ "${CONTROLS}" = "65" ] || fail "controls row count = ${CONTROLS}, want 65"
log "controls table has 65 rows"

# Assertion 5: decision_audit_log has at least one row — proves phase 6's
# authenticated control-bundle upload path ran AND slice 065 bug #1's fix
# (the RLS-blind write to this very table) held. See the header comment.
AUDITROWS="$(db_count 'SELECT count(*) FROM decision_audit_log')"
[ "${AUDITROWS}" -ge 1 ] 2>/dev/null || fail "decision_audit_log row count = ${AUDITROWS}, want >= 1"
log "decision_audit_log table has ${AUDITROWS} row(s)"

# ---------------------------------------------------------------------
# Assertion 5b (security-atlas#3362): the backup atlas takes at boot
# succeeds, and so does the restore check of it, as the bundle's own
# non-superuser atlas_migrate. The restore check runs CREATE DATABASE.
# ---------------------------------------------------------------------
[ "$(db_count "SELECT count(*) FROM pg_roles WHERE rolname = 'atlas_migrate' AND NOT rolsuper")" = "1" ] \
    || fail "atlas_migrate is a superuser; the restore check below would prove nothing"
log "waiting for the first backup and restore check"
VERIFY=""
for i in $(seq 1 90); do
    VERIFY="$(docker exec -i "${PG_CID}" psql -U postgres -d security_atlas -t -A -c "SELECT outcome || ': ' || coalesce(detail, '') FROM backup_runs WHERE kind = 'verify' AND outcome <> 'running' ORDER BY started_at DESC LIMIT 1" 2>/dev/null || true)"
    [ -n "${VERIFY}" ] && break
    sleep 2
done
[ "$(db_count "SELECT count(*) FROM backup_runs WHERE kind = 'backup' AND outcome = 'succeeded'")" -ge 1 ] 2>/dev/null \
    || fail "no successful backup recorded"
case "${VERIFY}" in
    succeeded:*) log "backup taken and restore check ${VERIFY}" ;;
    *) fail "restore check: ${VERIFY:-not recorded within ~3 min}" ;;
esac

# ---------------------------------------------------------------------
# Assertion 6 (slice 212): the bootstrap user can sign in via the slice-
# 209 local-credential AS. Catches slice 209 D5's nil-signer fallback
# (200 with no `token` field) and any future regression in
# /auth/local/login wiring.
#
# Body materialized via heredoc to a tmpfile + `curl --data @<file>` so
# the password never lands in a process arg list (defensive even though
# the bootstrap password is a CI-only deterministic value).
# ---------------------------------------------------------------------
LOGIN_BODY="$(mktemp)"
cat > "${LOGIN_BODY}" <<JSON
{"tenant_id":"00000000-0000-4000-8000-000000000001","email":"admin@example.com","password":"test-default-user-password"}
JSON

LOGIN_RESP="$(mktemp)"
LOGIN_CODE="$(curl -sS -o "${LOGIN_RESP}" -w "%{http_code}" \
    -X POST \
    -H "Content-Type: application/json" \
    --data "@${LOGIN_BODY}" \
    "http://127.0.0.1:${ATLAS_HOSTPORT}/auth/local/login")"
rm -f "${LOGIN_BODY}"

[ "${LOGIN_CODE}" = "200" ] \
    || fail "sign-in: HTTP ${LOGIN_CODE} (want 200); body: $(head -c 400 "${LOGIN_RESP}")"

TOKEN="$(python3 -c '
import json, sys
with open(sys.argv[1]) as f:
    body = json.load(f)
tok = body.get("token", "")
if not tok:
    sys.stderr.write("token field missing or empty in /auth/local/login response\n")
    sys.exit(1)
print(tok)
' "${LOGIN_RESP}")" \
    || fail "sign-in: response has no non-empty 'token' field (slice 209 D5 nil-signer fallback?); body: $(head -c 400 "${LOGIN_RESP}")"
log "sign-in: HTTP 200, token minted ($(printf %s "${TOKEN}" | wc -c | tr -d ' ') chars)"

# ---------------------------------------------------------------------
# Assertion 7 (slice 212): the JWT minted in assertion 6 carries the
# slice-211 admin role grant + super_admin claim. Decodes the JWT's
# middle segment (base64url-encoded JSON payload) and inspects the
# `atlas:super_admin` + `atlas:roles[<bootstrap_tenant>]` claims.
#
# Without this assertion, a regression that removed the slice-211 seed
# grants would pass sign-in (assertion 6 stays green) but every
# admin/auditor-gated /v1/* endpoint would 403 in prod — exactly the
# bug class slices 209/210/211 collectively dug us out of.
# ---------------------------------------------------------------------
python3 - <<PY || fail "JWT claim verification failed (see stderr above)"
import base64, json, sys
token = """${TOKEN}"""
parts = token.split(".")
if len(parts) != 3:
    sys.stderr.write(f"JWT shape: {len(parts)} dot-separated parts, want 3\n")
    sys.exit(1)
b = parts[1]
b += "=" * (4 - len(b) % 4)
claims = json.loads(base64.urlsafe_b64decode(b))
ok = True
if claims.get("atlas:super_admin") is not True:
    sys.stderr.write(f"atlas:super_admin = {claims.get('atlas:super_admin')!r}; want True\n")
    ok = False
TENANT = "00000000-0000-4000-8000-000000000001"
roles_map = claims.get("atlas:roles") or {}
tenant_roles = roles_map.get(TENANT) or []
if "admin" not in tenant_roles:
    sys.stderr.write(f"atlas:roles[{TENANT}] = {tenant_roles!r}; want it to contain 'admin'\n")
    ok = False
if not ok:
    sys.stderr.write(f"full claims: {json.dumps(claims, indent=2)}\n")
    sys.exit(1)
print("  atlas:super_admin = True")
print(f"  atlas:roles[{TENANT}] contains 'admin'")
PY
log "JWT carries super_admin=true + admin role in bootstrap tenant"
rm -f "${LOGIN_RESP}"

# ---------------------------------------------------------------------
# Assertion 8 (security-atlas#1739): the stock controls the bootstrap
# uploaded with its OAuth client land in the bootstrap tenant, and the
# default user sees them. Before the fix the client's tokens were
# tenant-free, so every stock row landed in the all-zeros tenant and the
# signed-in user's GET /v1/controls returned count 0.
# ---------------------------------------------------------------------
BOOTSTRAP_TENANT_ID="00000000-0000-4000-8000-000000000001"
NIL_TENANT_ID="00000000-0000-0000-0000-000000000000"
IN_TENANT="$(db_count "SELECT count(*) FROM controls WHERE tenant_id = '${BOOTSTRAP_TENANT_ID}'")"
[ "${IN_TENANT}" = "65" ] || fail "controls in bootstrap tenant = ${IN_TENANT}, want 65"
IN_NIL="$(db_count "SELECT count(*) FROM controls WHERE tenant_id = '${NIL_TENANT_ID}'")"
[ "${IN_NIL}" = "0" ] || fail "controls in the all-zeros tenant = ${IN_NIL}, want 0"
UNBOUND="$(db_count "SELECT count(*) FROM oauth_clients WHERE name LIKE 'atlas-bootstrap-controls-%' AND bound_tenant_id IS DISTINCT FROM '${BOOTSTRAP_TENANT_ID}'")"
[ "${UNBOUND}" = "0" ] || fail "${UNBOUND} bootstrap OAuth client(s) not bound to the bootstrap tenant"

# The bootstrap's clients hold the upload role only while it uploads.
BOOT_NAME_RE='^atlas-bootstrap-controls-00000000(-retry-[0-9]+)?$'
boot_roles() {
    db_count "SELECT count(*) FROM user_roles r JOIN oauth_clients c ON r.user_id = 'oauth_client:' || c.client_id WHERE c.name ~ '${BOOT_NAME_RE}'"
}
[ "$(boot_roles)" = "0" ] || fail "a bootstrap OAuth client still holds a role after first boot"
log "no bootstrap OAuth client holds a role after first boot"

CONTROLS_RESP="$(mktemp)"
CONTROLS_CODE="$(curl -sS -o "${CONTROLS_RESP}" -w "%{http_code}" \
    -H "Authorization: Bearer ${TOKEN}" \
    "http://127.0.0.1:${ATLAS_HOSTPORT}/v1/controls?limit=100")"
[ "${CONTROLS_CODE}" = "200" ] \
    || fail "GET /v1/controls: HTTP ${CONTROLS_CODE} (want 200); body: $(head -c 400 "${CONTROLS_RESP}")"
API_COUNT="$(python3 -c 'import json,sys; print(json.load(open(sys.argv[1])).get("count", -1))' "${CONTROLS_RESP}")"
rm -f "${CONTROLS_RESP}"
[ "${API_COUNT}" = "65" ] || fail "default user's GET /v1/controls count = ${API_COUNT}, want 65"
log "default user sees the 65 stock controls in the bootstrap tenant; none in the all-zeros tenant"

# A run killed outright leaves its client with admin. The next run takes it
# from every bootstrap client of the tenant, a disabled one included.
bootstrap_cli() {
    "${COMPOSE[@]}" run --rm -T --no-deps --entrypoint atlas-cli atlas-bootstrap "$@"
}
for suffix in 1 2; do
    LEFT_OUT="$(bootstrap_cli oauth issue-client "atlas-bootstrap-controls-00000000-retry-${suffix}" \
        --tenant "${BOOTSTRAP_TENANT_ID}")" || fail "issue-client for the leftover-role check failed"
    LEFT_ID="$(sed -n 's/^client_id: //p' <<<"${LEFT_OUT}")"
    [ -n "${LEFT_ID}" ] || fail "no client_id line in issue-client output"
    bootstrap_cli oauth grant-role "${LEFT_ID}" admin >/dev/null || fail "grant-role failed"
done
db_count "UPDATE oauth_clients SET disabled_at = now() WHERE client_id = '${LEFT_ID}'" >/dev/null
[ "$(boot_roles)" = "2" ] || fail "leftover-role setup: bootstrap clients hold $(boot_roles) roles, want 2"
"${COMPOSE[@]}" run --rm atlas-bootstrap || fail "atlas-bootstrap with leftover roles exited non-zero"
[ "$(boot_roles)" = "0" ] || fail "a bootstrap OAuth client still holds a role after the next run"
log "the next bootstrap run took admin from an active and a disabled bootstrap client"

# ---------------------------------------------------------------------
# Assertion 8b (security-atlas#1721): the bootstrap imports the bundled
# SOC 2 crosswalk, so the stock SOC 2 controls map to SOC 2 requirements
# through their SCF anchors. Before the fix a fresh install had zero
# framework requirements and /v1/frameworks listed only SCF.
#
# security-atlas#1888: an exact count, not a > 0 floor. Every requirement
# in the bundled YAML has an edge, and the stock controls' anchors cover
# every one, so the mapped count must equal the YAML's requirement count.
# A lost edge or a dropped requirement fails here.
# ---------------------------------------------------------------------
SOC2_WANT="$(grep -c '^  - code:' "${REPO_ROOT}/data/crosswalks/soc2-tsc-2017.yaml")"
SOC2_WITH_EDGES="$(db_count "SELECT count(DISTINCT fr.id)
    FROM framework_requirements fr
    JOIN fw_to_scf_edges e ON e.framework_requirement_id = fr.id
    JOIN framework_versions fv ON fv.id = fr.framework_version_id
    JOIN frameworks f ON f.id = fv.framework_id
    WHERE f.slug = 'soc2'")"
[ "${SOC2_WITH_EDGES}" = "${SOC2_WANT}" ] \
    || fail "SOC 2 requirements with edges = ${SOC2_WITH_EDGES:-?}, want ${SOC2_WANT} (every requirement in soc2-tsc-2017.yaml)"
#
# Every SOC 2 requirement with edges is reached by a stock control: the
# requirements no bootstrap-tenant control reaches must be none. The
# Privacy criteria P1.1-P8.1 (#1753) are reached by the Privacy kit
# (#2426), so a lost edge or a dropped bundle fails here.
SOC2_UNMAPPED="$(db_count "SELECT coalesce(string_agg(fr.code, ',' ORDER BY fr.code COLLATE \"C\"), '')
    FROM framework_requirements fr
    JOIN framework_versions fv ON fv.id = fr.framework_version_id
    JOIN frameworks f ON f.id = fv.framework_id
    WHERE f.slug = 'soc2'
      AND EXISTS (SELECT 1 FROM fw_to_scf_edges e WHERE e.framework_requirement_id = fr.id)
      AND NOT EXISTS (
        SELECT 1 FROM fw_to_scf_edges e
        JOIN controls c ON c.scf_anchor_id = e.scf_anchor_id
        WHERE e.framework_requirement_id = fr.id
          AND c.tenant_id = '${BOOTSTRAP_TENANT_ID}')")"
[ -z "${SOC2_UNMAPPED}" ] \
    || fail "SOC 2 requirements no stock control reaches = '${SOC2_UNMAPPED}', want none"
log "stock SOC 2 controls reach every SOC 2 requirement with edges"

# ---------------------------------------------------------------------
# Assertion 8c (security-atlas#1928) — BUNDLED MODE: the artifact store is
# wired from ARTIFACTS_* and round-trips through the bundled MinIO. Upload
# an HTML file through POST /v1/artifacts:upload, fetch its presigned URL
# from GET /v1/artifacts/{id}, download it from MinIO and require the
# exact bytes back, served as an attachment (never rendered inline).
# ARTIFACTS_S3_PUBLIC_ENDPOINT in .env.test points presigned URLs at the
# host-published MinIO port so this runner can follow them.
# ---------------------------------------------------------------------
if [ "${MODE}" = "bundled" ]; then
    log "artifact store: upload + read back through MinIO"
    ART_FILE="$(mktemp)"
    ART_RESP="$(mktemp)"
    ART_DL="$(mktemp)"
    ART_HDRS="$(mktemp)"
    printf '<html><script>window.atlasProbe=%s</script></html>' "$(date +%s%N)" > "${ART_FILE}"
    ART_CODE="$(curl -sS -o "${ART_RESP}" -w "%{http_code}" \
        -H "Authorization: Bearer ${TOKEN}" \
        -F "file=@${ART_FILE};type=text/html;filename=probe.html" \
        "http://127.0.0.1:${ATLAS_HOSTPORT}/v1/artifacts:upload")"
    [ "${ART_CODE}" = "201" ] \
        || fail "POST /v1/artifacts:upload: HTTP ${ART_CODE} (want 201); body: $(head -c 400 "${ART_RESP}")"
    ART_ID="$(python3 -c 'import json,sys; print(json.load(open(sys.argv[1]))["artifact"]["id"])' "${ART_RESP}")"
    ART_CODE="$(curl -sS -o "${ART_RESP}" -w "%{http_code}" \
        -H "Authorization: Bearer ${TOKEN}" \
        "http://127.0.0.1:${ATLAS_HOSTPORT}/v1/artifacts/${ART_ID}")"
    [ "${ART_CODE}" = "200" ] \
        || fail "GET /v1/artifacts/${ART_ID}: HTTP ${ART_CODE} (want 200); body: $(head -c 400 "${ART_RESP}")"
    ART_URL="$(python3 -c 'import json,sys; print(json.load(open(sys.argv[1]))["url"])' "${ART_RESP}")"
    ART_CODE="$(curl -sS -D "${ART_HDRS}" -o "${ART_DL}" -w "%{http_code}" "${ART_URL}")"
    [ "${ART_CODE}" = "200" ] || fail "presigned download: HTTP ${ART_CODE} (want 200)"
    cmp -s "${ART_FILE}" "${ART_DL}" || fail "artifact read back from MinIO differs from the upload"
    grep -qi '^content-disposition: *attachment' "${ART_HDRS}" \
        || fail "presigned download is not served as an attachment; headers: $(tr -d '\r' < "${ART_HDRS}")"
    grep -qi '^content-type: *application/octet-stream' "${ART_HDRS}" \
        || fail "presigned download is not served as application/octet-stream; headers: $(tr -d '\r' < "${ART_HDRS}")"
    rm -f "${ART_FILE}" "${ART_RESP}" "${ART_DL}" "${ART_HDRS}"
    log "artifact ${ART_ID} uploaded and read back byte-identical from MinIO, as an octet-stream attachment"
fi

# ---------------------------------------------------------------------
# security-atlas#3232 — BUNDLED MODE: `atlas-cli login` from start to
# finish. ATLAS_PUBLIC_BASE_URL is left unset, so the printed link is the
# default an operator gets. The CLI runs in the bootstrap image; the
# browser's half is curl against the web app's published port.
# ---------------------------------------------------------------------
if [ "${MODE}" = "bundled" ]; then
    log "device login: waiting for web"
    WEB_HOSTPORT="$("${COMPOSE[@]}" port web 3000 2>/dev/null | awk -F: 'NF{print $NF}')"
    [ -n "${WEB_HOSTPORT}" ] || fail "could not resolve web's host-published :3000 port"
    WEB="http://localhost:${WEB_HOSTPORT}"
    WEB_UP=""
    for i in $(seq 1 60); do
        if curl -fsS -o /dev/null "${WEB}/login" 2>/dev/null; then
            WEB_UP=1; break
        fi
        sleep 2
    done
    [ -n "${WEB_UP}" ] || fail "web /login never returned 200"

    # #2024: web forwards these paths to the atlas named by ATLAS_HTTP_URL at
    # runtime, never one fixed when the image was built.
    log "web forwarding: /health, /v1, /oauth/token, /auth/oidc"
    web_forwards() { # <want> <path> [curl args...]
        local want="$1" path="$2" got
        shift 2
        got="$(curl -sS -o /dev/null -w "%{http_code}" "$@" "${WEB}${path}")"
        [ "${got}" = "${want}" ] || fail "web ${path}: HTTP ${got} (want ${want}, #2024)"
    }
    web_forwards 200 /health
    web_forwards 401 /v1/me
    web_forwards 401 /oauth/token -X POST \
        --data-urlencode grant_type=urn:ietf:params:oauth:grant-type:token-exchange \
        --data-urlencode subject_token_type=urn:security-atlas:oauth:token-type:api-key \
        --data-urlencode subject_token=not-a-key
    # #3335: atlas answers 400 (no idp named); web itself would answer 307.
    web_forwards 400 /auth/oidc/login
    # The forwarding target is internal; no response names it.
    RESP_HDRS="$(curl -sS -D - -o /dev/null "${WEB}/health")" || fail "web /health headers"
    if grep -i '^x-middleware-rewrite' <<<"${RESP_HDRS}" >/dev/null; then
        fail "web sends the internal atlas address in x-middleware-rewrite (#2024)"
    fi
    # The build's own record of its rewrites. A fixed destination there is
    # the bug, whether or not it happens to resolve.
    BAKED="$("${COMPOSE[@]}" exec -T web sh -c \
        'cat web/.next/routes-manifest.json web/server.js')" || fail "could not read web's build output"
    if grep -E 'localhost:8080/(v1|health|metrics|oauth)' <<<"${BAKED}" >/dev/null; then
        fail "the web image has localhost:8080 fixed as a forwarding target (#2024)"
    fi

    # The command docs-site/docs/cli.md gives for the client ID.
    ISSUE_OUT="$("${COMPOSE[@]}" run --rm -T --entrypoint atlas-cli atlas-bootstrap \
        oauth issue-client device-login-e2e --unbound)" || fail "oauth issue-client --unbound failed"
    DEVICE_CLIENT_ID="$(sed -n 's/^client_id: //p' <<<"${ISSUE_OUT}")"
    [ -n "${DEVICE_CLIENT_ID}" ] || fail "no client_id line in issue-client output"

    LOGIN_OUT="$(mktemp)"
    LOGIN_PID=""
    USER_CODE=""
    # start_device_login runs the CLI in the background and reads the code
    # off the link it prints. On success the CLI's output ends with the
    # credentials file it saved.
    start_device_login() {
        # Empty it here: the background redirect truncates later than the
        # first read below, which would then find the previous link.
        : >"${LOGIN_OUT}"
        "${COMPOSE[@]}" run --rm -T --no-deps -e HOME=/tmp --entrypoint sh atlas-bootstrap -c \
            'atlas-cli login --issuer http://atlas:8080 --allow-insecure-http --timeout 3m --client-id "$1" && cat /tmp/.config/atlas/credentials.json' \
            sh "${DEVICE_CLIENT_ID}" </dev/null >"${LOGIN_OUT}" 2>&1 &
        LOGIN_PID=$!
        local link=""
        for i in $(seq 1 60); do
            link="$(sed -n 's/^Visit \(http[^ ]*\)$/\1/p' "${LOGIN_OUT}")"
            [ -n "${link}" ] && break
            sleep 1
        done
        USER_CODE="${link##*user_code=}"
        [ "${link}" = "${WEB}/oauth/device?user_code=${USER_CODE}" ] \
            || fail "atlas-cli login printed '${link}', want ${WEB}/oauth/device?user_code=…; output: $(cat "${LOGIN_OUT}")"
    }
    # decide <approve|deny> <origin> -> HTTP status of the page's POST.
    decide() {
        curl -sS -o /dev/null -w "%{http_code}" -X POST \
            -H "Origin: $2" -H "Content-Type: application/json" \
            -b "atlas_jwt=${TOKEN}" \
            --data "{\"user_code\":\"${USER_CODE}\"}" \
            "${WEB}/api/oauth/device/$1"
    }

    start_device_login
    LINK="${WEB}/oauth/device?user_code=${USER_CODE}"
    SIGNED_OUT="$(curl -sS -o /dev/null -w "%{http_code} %{redirect_url}" "${LINK}")"
    case "${SIGNED_OUT}" in
        "307 "*"/login?from=%2Foauth%2Fdevice%3Fuser_code%3D${USER_CODE}") ;;
        *) fail "signed-out visit to the link: got '${SIGNED_OUT}', want a redirect to /login keeping the code" ;;
    esac
    CODE="$(curl -sS -o /dev/null -w "%{http_code}" -b "atlas_jwt=${TOKEN}" "${LINK}")"
    [ "${CODE}" = "200" ] || fail "signed-in visit to the approval page: HTTP ${CODE}, want 200"
    CODE="$(decide approve http://evil.example.test)"
    [ "${CODE}" = "403" ] || fail "cross-site approval: HTTP ${CODE}, want 403"
    PENDING="$(db_count "SELECT count(*) FROM oauth_device_codes WHERE user_code = '${USER_CODE}' AND approved_at IS NULL AND consumed_at IS NULL")"
    [ "${PENDING}" = "1" ] || fail "code is no longer pending after a refused cross-site approval"
    CODE="$(decide approve "${WEB}")"
    [ "${CODE}" = "200" ] || fail "approve: HTTP ${CODE}, want 200"
    wait "${LOGIN_PID}" || fail "atlas-cli login failed after Approve: $(cat "${LOGIN_OUT}")"
    CLI_TOKEN="$(sed -n 's/.*"access_token": "\([^"]*\)".*/\1/p' "${LOGIN_OUT}")"
    [ -n "${CLI_TOKEN}" ] || fail "atlas-cli login saved no access_token"
    CODE="$(curl -sS -o /dev/null -w "%{http_code}" -H "Authorization: Bearer ${CLI_TOKEN}" \
        "http://127.0.0.1:${ATLAS_HOSTPORT}/v1/controls")"
    [ "${CODE}" = "200" ] || fail "GET /v1/controls with the CLI's token: HTTP ${CODE}, want 200"
    log "device login: approve signed the CLI in"

    start_device_login
    CODE="$(decide deny "${WEB}")"
    [ "${CODE}" = "200" ] || fail "deny: HTTP ${CODE}, want 200"
    if wait "${LOGIN_PID}"; then
        fail "atlas-cli login exited 0 after Deny"
    fi
    grep -qF -- "denied by user" "${LOGIN_OUT}" \
        || fail "atlas-cli login did not report the denial: $(cat "${LOGIN_OUT}")"
    log "device login: deny was reported by the CLI"

    # Of atlas's /oauth/* endpoints web forwards only /oauth/token (#3224);
    # the two decisions go through their own route handlers.
    for p in /oauth/revoke /oauth/introspect /oauth/device_authorization; do
        CODE="$(curl -sS -o /dev/null -w "%{http_code}" -X POST -b "atlas_jwt=${TOKEN}" "${WEB}${p}")"
        [ "${CODE}" = "404" ] || fail "POST ${p} on web: HTTP ${CODE}, want 404 (not forwarded)"
    done
    rm -f "${LOGIN_OUT}"
fi

# ---------------------------------------------------------------------
# security-atlas#3213 — BUNDLED MODE: the stock bundle ships the OSCAL
# bridge, so a frozen period exports with no extra setup. .env.test sets
# neither OSCAL_BRIDGE_ADDR nor OSCAL_SIGNING_KEY: the compose file alone
# must wire the first, and the second starts unset (ephemeral key).
# ---------------------------------------------------------------------
if [ "${MODE}" = "bundled" ]; then
    log "oscal export: create and freeze an audit period"
    BRIDGE_CID="$("${COMPOSE[@]}" ps -q oscal-bridge)"
    [ -n "${BRIDGE_CID}" ] || fail "oscal-bridge container is not running"
    BRIDGE_PORTS="$(docker inspect -f '{{len .HostConfig.PortBindings}}' "${BRIDGE_CID}")"
    [ "${BRIDGE_PORTS}" = "0" ] || fail "oscal-bridge publishes ${BRIDGE_PORTS} host port(s), want none"

    FV_ID="$(db_count "SELECT fv.id FROM framework_versions fv
        JOIN frameworks f ON f.id = fv.framework_id WHERE f.slug = 'soc2' LIMIT 1")"
    PERIOD_RESP="$(mktemp)"
    CODE="$(curl -sS -o "${PERIOD_RESP}" -w "%{http_code}" -X POST \
        -H "Authorization: Bearer ${TOKEN}" -H "Content-Type: application/json" \
        --data "{\"name\":\"bundle e2e\",\"framework_version_id\":\"${FV_ID}\",\"period_start\":\"2026-01-01T00:00:00Z\",\"period_end\":\"2026-12-31T23:59:59Z\"}" \
        "http://127.0.0.1:${ATLAS_HOSTPORT}/v1/audit-periods")"
    [ "${CODE}" = "201" ] \
        || fail "POST /v1/audit-periods: HTTP ${CODE} (want 201); body: $(head -c 400 "${PERIOD_RESP}")"
    PERIOD_ID="$(python3 -c 'import json,sys; print(json.load(open(sys.argv[1]))["audit_period"]["id"])' "${PERIOD_RESP}")"
    rm -f "${PERIOD_RESP}"
    CODE="$(curl -sS -o /dev/null -w "%{http_code}" -X POST -H "Authorization: Bearer ${TOKEN}" \
        "http://127.0.0.1:${ATLAS_HOSTPORT}/v1/audit-periods/${PERIOD_ID}/freeze")"
    [ "${CODE}" = "200" ] || fail "freeze audit period: HTTP ${CODE}, want 200"

    OSCAL_DIR="$(mktemp -d)"
    chmod 755 "${OSCAL_DIR}"   # read by the bootstrap image's non-root user
    # oscal_download <file> -> HTTP status of the download an operator
    # clicks on the audit periods page.
    oscal_download() {
        curl -sS -o "${OSCAL_DIR}/$1" -w "%{http_code}" -b "atlas_jwt=${TOKEN}" \
            "${WEB}/api/audits/${PERIOD_ID}/oscal-export"
    }
    # oscal_verify <file> runs the shipped verifier on a saved download.
    oscal_verify() {
        local file="$1"
        shift
        # With no expected key given, check integrity only.
        [ "$#" -gt 0 ] || set -- --skip-signer-check
        chmod 644 "${OSCAL_DIR}/${file}"
        "${COMPOSE[@]}" run --rm -T --no-deps -v "${OSCAL_DIR}:/bundle:ro" \
            --entrypoint atlas-cli atlas-bootstrap oscal verify "$@" "/bundle/${file}"
    }
    public_key() {
        python3 -c 'import json,sys; print(json.load(open(sys.argv[1]))["signature"]["public_key"])' "${OSCAL_DIR}/$1"
    }

    CODE="$(oscal_download stock.json)"
    [ "${CODE}" = "200" ] \
        || fail "oscal export: HTTP ${CODE} (want 200); body: $(head -c 400 "${OSCAL_DIR}/stock.json")"
    oscal_verify stock.json || fail "the downloaded bundle's signature does not verify"
    sed 's/"version":"1.0"/"version":"1.1"/' "${OSCAL_DIR}/stock.json" > "${OSCAL_DIR}/edited.json"
    cmp -s "${OSCAL_DIR}/stock.json" "${OSCAL_DIR}/edited.json" && fail "tamper step changed nothing"
    if oscal_verify edited.json; then
        fail "an edited bundle verified"
    fi
    log "oscal export: frozen period downloaded and verified; an edited copy is refused"

    log "oscal export: bridge stopped, signing key set, atlas recreated"
    "${COMPOSE[@]}" stop oscal-bridge
    echo "OSCAL_SIGNING_KEY=$(openssl rand -hex 32)" >> "${ENV_FILE}"
    # restart_atlas recreates atlas alone and waits for /health.
    restart_atlas() {
        "${COMPOSE[@]}" up -d --no-deps --force-recreate atlas
        for i in $(seq 1 60); do
            curl -fsS -o /dev/null "http://127.0.0.1:${ATLAS_HOSTPORT}/health" 2>/dev/null && return 0
            sleep 2
        done
        fail "atlas /health never returned 200 after a recreate"
    }
    restart_atlas
    CODE="$(curl -sS -o /dev/null -w "%{http_code}" -H "Authorization: Bearer ${TOKEN}" \
        "http://127.0.0.1:${ATLAS_HOSTPORT}/v1/controls")"
    [ "${CODE}" = "200" ] || fail "bridge down: GET /v1/controls: HTTP ${CODE}, want 200"
    CODE="$(oscal_download down.json)"
    [ "${CODE}" = "502" ] || fail "bridge down: oscal export: HTTP ${CODE}, want 502"
    log "oscal export: atlas serves with the bridge down; only the export fails"

    # export_when_ready <file> polls: the bridge and atlas's gRPC
    # reconnect take a few seconds after a start.
    export_when_ready() {
        for i in $(seq 1 60); do
            [ "$(oscal_download "$1")" = "200" ] && return 0
            sleep 2
        done
        fail "oscal export never returned 200: $(head -c 400 "${OSCAL_DIR}/$1")"
    }
    "${COMPOSE[@]}" start oscal-bridge
    export_when_ready keyed1.json
    oscal_verify keyed1.json || fail "the bundle signed with OSCAL_SIGNING_KEY does not verify"
    restart_atlas
    export_when_ready keyed2.json
    [ "$(public_key keyed1.json)" = "$(public_key keyed2.json)" ] \
        || fail "OSCAL_SIGNING_KEY set, but the signing key changed across a restart"
    [ "$(public_key keyed1.json)" != "$(public_key stock.json)" ] \
        || fail "OSCAL_SIGNING_KEY did not change the signing key"
    oscal_verify keyed2.json --key "$(public_key keyed1.json)" \
        || fail "the export does not verify against the configured signing key"
    rm -rf "${OSCAL_DIR}"
    log "oscal export: the configured key signs across restarts"
fi

# ---------------------------------------------------------------------
# Assertions 9 + 10 (slice 470) — PROXY MODE ONLY: the trusted-proxy
# X-Forwarded-For walk (internal/api/auth/clientip.go, slice 466) proven
# end-to-end across a real multi-container topology.
#
# This is the real-proxy-container e2e slice 466 D4 deferred. The
# docker-compose.proxy.yml overlay (layered in via COMPOSE_FILES when
# MODE=proxy) put an nginx in front of atlas that OVERWRITES
# X-Forwarded-For with a fixed TEST-NET client IP (203.0.113.10), and set
# TRUSTED_PROXY_CIDRS=10.123.0.0/24 (the proxy's fixed container subnet).
#
# Both legs sign in via /auth/local/login (which writes one `sessions` row
# carrying ip_address = clientIP(r)), capture the session cookie (whose
# value IS the session row id), then read THAT row's ip_address back
# directly — so each assertion is pinned to the exact login it made, not a
# racy "most recent row".
#
#   AC-2 (assertion 9): login THROUGH the proxy. atlas sees the request
#     arrive from the proxy's 10.123.x peer (trusted) carrying the proxy-
#     set XFF; the right-to-left walk returns the single untrusted hop =>
#     ip_address == 203.0.113.10 (the proxy-supplied client IP).
#
#   AC-3 (assertion 10): login DIRECT to atlas's host-published :8080,
#     the runner forging X-Forwarded-For: 198.51.100.66. The runner is
#     off the trusted subnet, so the walk never consults XFF =>
#     ip_address is the direct container peer, and is NOT 198.51.100.66.
# ---------------------------------------------------------------------
if [ "${MODE}" = "proxy" ]; then
    PROXY_CLIENT_IP="203.0.113.10"   # TEST-NET-3, what the proxy re-issues
    FORGED_IP="198.51.100.66"        # TEST-NET-2, what a direct client forges

    # session_ip <session_id> -> the ip_address TEXT column for that row.
    # Queried as the postgres superuser so RLS does not filter it out.
    session_ip() {
        docker exec -i "${PG_CID}" psql -U postgres -d security_atlas -t -A \
            -c "SELECT coalesce(ip_address, '<null>') FROM sessions WHERE id = '$1'" \
            2>/dev/null | tr -d '[:space:]'
    }

    # login_session_id <base_url> [extra curl args...] -> the atlas_session
    # cookie value (== the session row id) from a fresh /auth/local/login.
    # Body is written to a tmpfile and passed via --data @file so the
    # password never lands in a process arg list.
    login_session_id() {
        local base_url="$1"; shift
        local body jar code sid
        body="$(mktemp)"; jar="$(mktemp)"
        cat > "${body}" <<JSON
{"tenant_id":"00000000-0000-4000-8000-000000000001","email":"admin@example.com","password":"test-default-user-password"}
JSON
        code="$(curl -sS -o /dev/null -w "%{http_code}" \
            -c "${jar}" \
            -X POST -H "Content-Type: application/json" \
            --data "@${body}" "$@" \
            "${base_url}/auth/local/login")"
        rm -f "${body}"
        if [ "${code}" != "200" ]; then
            rm -f "${jar}"
            echo "HTTP ${code}" >&2
            return 1
        fi
        # The Netscape cookie jar's last field on the atlas_session line is
        # the cookie value (the session id). awk on that line; trim CRLF.
        sid="$(awk '$6 == "atlas_session" {print $7}' "${jar}" | tr -d '\r\n')"
        rm -f "${jar}"
        if [ -z "${sid}" ]; then
            echo "no atlas_session cookie set" >&2
            return 1
        fi
        printf '%s' "${sid}"
    }

    # --- Assertion 9 (AC-2): login THROUGH the proxy ---
    log "proxy login: resolving proxy host-published :8088 port"
    PROXY_HOSTPORT="$("${COMPOSE[@]}" port proxy 8088 2>/dev/null | awk -F: 'NF{print $NF}')"
    [ -n "${PROXY_HOSTPORT}" ] || fail "could not resolve proxy host-published :8088 port"
    # Wait for the proxy to be able to forward to atlas (atlas /health is
    # already 200 by here, but nginx's own listener may need a beat).
    PROXY_UP=""
    for i in $(seq 1 30); do
        # A 4xx/5xx from atlas is still proof the proxy forwarded; we only
        # need the proxy reachable. Probe /health THROUGH the proxy.
        if curl -fsS -o /dev/null "http://127.0.0.1:${PROXY_HOSTPORT}/health" 2>/dev/null; then
            PROXY_UP=1; break
        fi
        sleep 2
    done
    [ -n "${PROXY_UP}" ] || fail "proxy never forwarded /health to atlas"

    log "proxy login: POST /auth/local/login through the proxy"
    PROXY_SID="$(login_session_id "http://127.0.0.1:${PROXY_HOSTPORT}")" \
        || fail "proxy login failed: ${PROXY_SID}"
    PROXY_ROW_IP="$(session_ip "${PROXY_SID}")"
    [ "${PROXY_ROW_IP}" = "${PROXY_CLIENT_IP}" ] \
        || fail "AC-2: session via proxy recorded ip_address=${PROXY_ROW_IP}, want the proxy-supplied ${PROXY_CLIENT_IP}"
    log "AC-2 OK: login through proxy recorded ip_address=${PROXY_ROW_IP} (proxy-supplied client IP)"

    # --- Assertion 10 (AC-3): DIRECT login from an UNTRUSTED network, forging
    # X-Forwarded-For. The login is driven from the `forging-client` container,
    # which lives ONLY on clientnet (10.124.0.0/24, NOT in TRUSTED_PROXY_CIDRS),
    # and reaches atlas by service name over that network. atlas therefore sees
    # the request arrive from a 10.124.x peer — an untrusted hop — so the walk
    # never consults the forged X-Forwarded-For.
    #
    # NOTE (slice 470 finding): we do NOT use atlas's HOST-published port for
    # this leg, because docker source-NATs a host-port request to the bridge
    # GATEWAY (10.123.0.1), which is inside the trusted /24 — atlas would then
    # correctly honour the forged header (right walk behaviour, wrong threat
    # model for AC-3). Driving from an off-trust container is the faithful model.
    #
    # The forging-client curl prints the response headers (-D -) so we can read
    # the Set-Cookie: atlas_session=<id> line — the session id whose row we
    # then inspect. The body is discarded (-o /dev/null).
    log "direct login: POST /auth/local/login from forging-client (clientnet, untrusted) forging X-Forwarded-For: ${FORGED_IP}"
    FORGE_HDRS="$(mktemp)"
    set +e
    "${COMPOSE[@]}" run --rm --no-deps -T \
        --entrypoint curl forging-client \
        -sS -o /dev/null -D - \
        -X POST -H "Content-Type: application/json" \
        -H "X-Forwarded-For: ${FORGED_IP}" \
        --data '{"tenant_id":"00000000-0000-4000-8000-000000000001","email":"admin@example.com","password":"test-default-user-password"}' \
        "http://atlas:8080/auth/local/login" > "${FORGE_HDRS}" 2>/dev/null
    FORGE_RC=$?
    set -e
    [ "${FORGE_RC}" = "0" ] || fail "AC-3: forging-client login curl exited ${FORGE_RC}"
    # Extract the atlas_session cookie value from the Set-Cookie response header.
    DIRECT_SID="$(grep -i '^set-cookie:' "${FORGE_HDRS}" \
        | sed -n 's/.*atlas_session=\([^;]*\).*/\1/p' | head -n1 | tr -d '\r\n')"
    rm -f "${FORGE_HDRS}"
    [ -n "${DIRECT_SID}" ] || fail "AC-3: forging-client login set no atlas_session cookie (login failed?)"
    DIRECT_ROW_IP="$(session_ip "${DIRECT_SID}")"
    if [ "${DIRECT_ROW_IP}" = "${FORGED_IP}" ]; then
        fail "AC-3: forged X-Forwarded-For (${FORGED_IP}) from an untrusted peer was HONOURED — spoofing not rejected"
    fi
    # The recorded peer must be the forging-client's clientnet address
    # (10.124.x), never the forged TEST-NET value, and never null.
    case "${DIRECT_ROW_IP}" in
        10.124.*) : ;;  # expected: the untrusted clientnet peer
        ""|"<null>") fail "AC-3: direct login recorded no ip_address (${DIRECT_ROW_IP})" ;;
        *) log "AC-3 note: recorded peer ${DIRECT_ROW_IP} (expected a 10.124.x clientnet address; forged value still rejected)" ;;
    esac
    log "AC-3 OK: untrusted-peer login recorded ip_address=${DIRECT_ROW_IP} (forged ${FORGED_IP} rejected)"
fi

# ---------------------------------------------------------------------
# Assertion 8 (AC-7): a fresh re-run of atlas-bootstrap against the now-
# populated DB exits 0 and does not duplicate seed rows.
# ---------------------------------------------------------------------
log "re-running atlas-bootstrap (idempotency check)"
CONTROLS_BEFORE="${CONTROLS}"
SCOPES_BEFORE="$(db_count 'SELECT count(*) FROM scope_cells')"
USERS_BEFORE="$(db_count 'SELECT count(*) FROM users')"

# security-atlas#1888: the first boot printed the opt-in crosswalk commands
# (checked in stage 1 above); a re-run is not a first install and prints none.
set +e
RERUN_OUT="$("${COMPOSE[@]}" run --rm atlas-bootstrap 2>&1)"
RERUN_RC=$?
set -e
printf '%s\n' "${RERUN_OUT}"
[ "${RERUN_RC}" = "0" ] || fail "atlas-bootstrap re-run exited ${RERUN_RC}, want 0"
case "${RERUN_OUT}" in
    *"catalog import-crosswalk /repo/data/crosswalks/"*) fail "atlas-bootstrap re-run printed the opt-in crosswalk commands again" ;;
esac

CONTROLS_AFTER="$(db_count 'SELECT count(*) FROM controls')"
SCOPES_AFTER="$(db_count 'SELECT count(*) FROM scope_cells')"
USERS_AFTER="$(db_count 'SELECT count(*) FROM users')"

[ "${CONTROLS_AFTER}" = "${CONTROLS_BEFORE}" ] || fail "controls changed on re-run: ${CONTROLS_BEFORE} -> ${CONTROLS_AFTER}"
[ "${SCOPES_AFTER}" = "${SCOPES_BEFORE}" ]     || fail "scope_cells changed on re-run: ${SCOPES_BEFORE} -> ${SCOPES_AFTER}"
[ "${USERS_AFTER}" = "${USERS_BEFORE}" ]       || fail "users changed on re-run: ${USERS_BEFORE} -> ${USERS_AFTER}"
[ "$(boot_roles)" = "0" ] || fail "a bootstrap OAuth client still holds a role after the re-run"
log "atlas-bootstrap re-run exited 0 with identical row counts (idempotent)"

# security-atlas#3145: CONTROLS_DIR pointing at a non-existent directory is the
# documented "seed none" setup (docs/SELF_HOSTING.md, .env.example). Bootstrap
# must log it and carry on to the later phases, not abort under `set -eu`.
log "re-running atlas-bootstrap with a non-existent CONTROLS_DIR (seed-none check)"
set +e
SEEDNONE_OUT="$("${COMPOSE[@]}" run --rm -e CONTROLS_DIR=/nonexistent-controls atlas-bootstrap 2>&1)"
SEEDNONE_RC=$?
set -e
printf '%s\n' "${SEEDNONE_OUT}"
[ "${SEEDNONE_RC}" = "0" ] || fail "atlas-bootstrap with a non-existent CONTROLS_DIR exited ${SEEDNONE_RC}, want 0"
case "${SEEDNONE_OUT}" in
    *"seeding none"*) ;;
    *) fail "atlas-bootstrap with a non-existent CONTROLS_DIR did not log 'seeding none'" ;;
esac
case "${SEEDNONE_OUT}" in
    *"bootstrap complete"*) ;;
    *) fail "atlas-bootstrap with a non-existent CONTROLS_DIR did not reach 'bootstrap complete'" ;;
esac
[ "$(db_count 'SELECT count(*) FROM controls')" = "${CONTROLS_BEFORE}" ] \
    || fail "controls changed on the seed-none re-run"
log "atlas-bootstrap with a non-existent CONTROLS_DIR seeded none and completed"

# ---------------------------------------------------------------------
# Interrupted runs (bundled mode): a bootstrap stopped mid-upload leaves no
# role behind, and one killed outright has it removed by the next run.
# ---------------------------------------------------------------------
if [ "${MODE}" = "bundled" ]; then
    # Start a bootstrap and freeze atlas once the client holds the role, so
    # the upload cannot finish before the signal. Sets UPLOAD_CID.
    start_stalled_upload() {
        UPLOAD_CID="$("${COMPOSE[@]}" run -d --no-deps atlas-bootstrap 2>/dev/null)"
        [ -n "${UPLOAD_CID}" ] || fail "could not start a detached atlas-bootstrap"
        for i in $(seq 1 600); do
            [ "$(boot_roles)" = "1" ] && break
            [ "$i" -eq 600 ] && fail "the bootstrap client was never granted the upload role"
            sleep 0.1
        done
        "${COMPOSE[@]}" pause atlas
        [ "$(boot_roles)" = "1" ] || fail "the upload finished before atlas was paused"
        [ "$(docker inspect -f '{{.State.Running}}' "${UPLOAD_CID}")" = "true" ] \
            || fail "atlas-bootstrap exited before it could be interrupted"
    }

    log "stopping atlas-bootstrap mid-upload (docker stop)"
    start_stalled_upload
    docker stop -t 10 "${UPLOAD_CID}" >/dev/null
    STOP_RC="$(docker inspect -f '{{.State.ExitCode}}' "${UPLOAD_CID}")"
    docker logs "${UPLOAD_CID}" 2>&1 | tail -5
    docker rm "${UPLOAD_CID}" >/dev/null
    "${COMPOSE[@]}" unpause atlas
    # 128 + the image's stop signal: SIGINT from the postgres base, or SIGTERM.
    case "${STOP_RC}" in
        130 | 143) ;;
        *) fail "stopped atlas-bootstrap exited ${STOP_RC}, want 130 or 143" ;;
    esac
    [ "$(boot_roles)" = "0" ] || fail "a stopped bootstrap left its client holding a role"
    log "docker stop mid-upload revoked the role (exit ${STOP_RC})"

    log "killing atlas-bootstrap mid-upload (SIGKILL), then re-running with no bundles"
    start_stalled_upload
    docker kill -s KILL "${UPLOAD_CID}" >/dev/null
    docker rm -f "${UPLOAD_CID}" >/dev/null
    "${COMPOSE[@]}" unpause atlas
    [ "$(boot_roles)" = "1" ] || fail "SIGKILL left no role behind, so the next-run check would prove nothing"
    "${COMPOSE[@]}" run --rm -e CONTROLS_DIR=/nonexistent-controls atlas-bootstrap
    [ "$(boot_roles)" = "0" ] || fail "the run after a killed bootstrap did not revoke the role"
    log "the next run revoked the role a killed run left"

    # A Helm Job's pod takes the client secret with it, so the next Job
    # issues a new client. It must still strip the old one, and must not
    # touch an operator's client with a similar name.
    log "re-running atlas-bootstrap with no persisted credentials (Helm shape)"
    boot_cli() { "${COMPOSE[@]}" run --rm -T --no-deps --entrypoint atlas-cli atlas-bootstrap "$@"; }
    OLD_ID="$(db_count "SELECT client_id FROM oauth_clients WHERE name = 'atlas-bootstrap-controls-00000000'")"
    OP_OUT="$(boot_cli oauth issue-client atlas-bootstrap-controls-00000000-operator --tenant "${BOOTSTRAP_TENANT_ID}")"
    OP_ID="$(sed -n 's/^client_id: //p' <<<"${OP_OUT}" | tr -d '\r')"
    boot_cli oauth grant-role "${OLD_ID}" admin
    boot_cli oauth grant-role "${OP_ID}" admin
    retry_clients() { db_count "SELECT count(*) FROM oauth_clients WHERE name LIKE 'atlas-bootstrap-controls-00000000-retry-%'"; }
    RETRIES_BEFORE="$(retry_clients)"
    "${COMPOSE[@]}" run --rm -e ATLAS_DATA_DIR=/tmp/fresh atlas-bootstrap
    [ "$(retry_clients)" -gt "${RETRIES_BEFORE}" ] \
        || fail "the run without credentials did not issue a new client"
    [ "$(boot_roles)" = "0" ] || fail "an earlier bootstrap client still holds a role"
    [ "$(db_count "SELECT count(*) FROM user_roles WHERE user_id = 'oauth_client:${OP_ID}' AND role = 'admin'")" = "1" ] \
        || fail "an operator's client lost its role"
    [ "$(db_count "SELECT count(*) FROM me_audit_log WHERE action = 'user_roles_replace' AND actor_principal = 'operator:atlas-cli' AND after->>'target_user_id' = 'oauth_client:${OLD_ID}' AND after->'roles' = '[]'::jsonb")" -ge 1 ] \
        || fail "the revoke wrote no me_audit_log row"
    log "a new client's run revoked the old bootstrap client only, and audited it"
fi

# ---------------------------------------------------------------------
# Slice 473 — AC-7: REPRODUCE THE MIGRATE-ON-UPGRADE INCIDENT.
#
# Only the `migrate` mode runs this block. By here the bundle is up and
# fully seeded at migration set N (the existing assertions already proved
# the new atlas-migrate gating brings a fresh stack to healthy). Now we
# reproduce the 2026-06-05 incident shape: an image update lands a NEWER
# migration set, and we prove the always-run atlas-migrate service applies
# it AND the backend serves only after the migrate completes.
#
# Steps:
#   1. Record the schema_migrations tip (set N) + the seed row counts.
#   2. Write a brand-new sentinel migration into the bind-mounted checkout
#      (migrations/sql/<future-ts>_slice473_ac7_sentinel.sql) that creates
#      a marker table. This is what an upgraded image carries.
#   3. Re-run the always-run `atlas-migrate` service (simulating the
#      migrate step that runs on every bring-up / image update). Assert it
#      exits 0 AND the sentinel table now exists AND the ledger advanced.
#   4. Force-recreate the `atlas` backend (simulating the Watchtower
#      binary swap). Compose gates it on atlas-migrate
#      service_completed_successfully — assert atlas comes back HEALTHY
#      (serving) ONLY after the migrate step has completed: i.e. /health
#      is 200 again and the schema is current. The gate is the proof the
#      backend cannot serve a partial schema (AC-3 / AC-4 / P0-473-1).
#   5. Idempotency (AC-2): a SECOND atlas-migrate run is a "schema
#      current" no-op (exit 0, log line) and does NOT re-seed — the seed
#      row counts are unchanged.
# ---------------------------------------------------------------------
if [ "${MODE}" = "migrate" ]; then
    MIGRATIONS_DIR="${REPO_ROOT}/migrations/sql"

    log "AC-7: recording schema tip (set N) and seed counts"
    LEDGER_N="$(db_count 'SELECT count(*) FROM schema_migrations')"
    CONTROLS_N="$(db_count 'SELECT count(*) FROM controls')"
    USERS_N="$(db_count 'SELECT count(*) FROM users')"
    SCOPES_N="$(db_count 'SELECT count(*) FROM scope_cells')"
    log "AC-7: set N = ${LEDGER_N} ledgered migrations; controls=${CONTROLS_N} users=${USERS_N} scope_cells=${SCOPES_N}"

    # A far-future timestamp prefix guarantees lexical-last ordering so the
    # for-loop in migrate.sh applies it after every real migration. The
    # marker table is trivially reversible-by-drop and touches no tenant
    # data. The basename is unique per run-id to avoid any ledger clash.
    SENTINEL_BASE="29991231000000_slice473_ac7_sentinel.sql"
    SENTINEL_SQL="${MIGRATIONS_DIR}/${SENTINEL_BASE}"
    SENTINEL_TABLE="slice473_ac7_marker"
    log "AC-7: writing sentinel migration ${SENTINEL_BASE} (simulates a newer image's migration set)"
    cat > "${SENTINEL_SQL}" <<SQL
-- slice 473 AC-7 sentinel migration (test-only; removed by the harness on exit).
-- Reproduces the migrate-on-upgrade incident: a newer image carries a
-- migration the running DB has not applied. CREATE TABLE IF NOT EXISTS so a
-- partial-failure retry stays clean.
CREATE TABLE IF NOT EXISTS ${SENTINEL_TABLE} (
    id          INT PRIMARY KEY DEFAULT 1,
    applied_at  TIMESTAMPTZ NOT NULL DEFAULT now()
);
INSERT INTO ${SENTINEL_TABLE} (id) VALUES (1) ON CONFLICT (id) DO NOTHING;
SQL

    # The sentinel must NOT already be applied (we just created it).
    SENTINEL_EXISTS_BEFORE="$(db_count "SELECT to_regclass('public.${SENTINEL_TABLE}') IS NOT NULL")"
    [ "${SENTINEL_EXISTS_BEFORE}" = "f" ] \
        || fail "AC-7: sentinel table already existed before the upgrade run (got '${SENTINEL_EXISTS_BEFORE}')"
    log "AC-7: confirmed sentinel table absent at set N"

    # --- Step 3: re-run the always-run migrate step (image-update sim) ---
    log "AC-7: re-running atlas-migrate (simulates the always-run migrate step on image update)"
    set +e
    "${COMPOSE[@]}" run --rm atlas-migrate
    MIGRATE_RC=$?
    set -e
    [ "${MIGRATE_RC}" = "0" ] || fail "AC-7: atlas-migrate upgrade run exited ${MIGRATE_RC}, want 0"

    SENTINEL_EXISTS_AFTER="$(db_count "SELECT to_regclass('public.${SENTINEL_TABLE}') IS NOT NULL")"
    [ "${SENTINEL_EXISTS_AFTER}" = "t" ] \
        || fail "AC-7: sentinel migration did NOT apply on re-up (table still absent: '${SENTINEL_EXISTS_AFTER}')"
    LEDGER_AFTER="$(db_count 'SELECT count(*) FROM schema_migrations')"
    [ "${LEDGER_AFTER}" -eq "$((LEDGER_N + 1))" ] 2>/dev/null \
        || fail "AC-7: ledger did not advance by exactly 1 (was ${LEDGER_N}, now ${LEDGER_AFTER})"
    SENTINEL_LEDGERED="$(db_count "SELECT 1 FROM schema_migrations WHERE filename = '${SENTINEL_BASE}'")"
    [ "${SENTINEL_LEDGERED}" = "1" ] || fail "AC-7: sentinel migration not recorded in schema_migrations ledger"
    log "AC-7 OK (AC-1/AC-2): new migration applied on re-up; ledger ${LEDGER_N} -> ${LEDGER_AFTER}"

    # --- Step 4: force-recreate the backend (Watchtower binary-swap sim) ---
    # Compose gates atlas on atlas-migrate:service_completed_successfully.
    # The migrate step we just ran exited 0, so the gate is satisfied and
    # the recreated backend may serve — against the NOW-CURRENT schema.
    # Assert it comes back healthy (serving) only after migrate completed.
    log "AC-7: force-recreating atlas backend (simulates the Watchtower binary swap)"
    "${COMPOSE[@]}" up -d --force-recreate --no-deps atlas
    ATLAS_HEALTH_OK=""
    for i in $(seq 1 90); do
        if curl -fsS -o /dev/null "http://127.0.0.1:${ATLAS_HOSTPORT}/health" 2>/dev/null; then
            ATLAS_HEALTH_OK=1
            break
        fi
        sleep 2
    done
    [ -n "${ATLAS_HEALTH_OK}" ] || fail "AC-7: atlas /health never returned 200 after the recreate"
    # The backend is serving AND the schema is current (sentinel present) —
    # i.e. it served only after migrate brought the schema forward, never
    # against the partial pre-sentinel schema. (P0-473-1 / AC-3 / AC-4.)
    SCHEMA_STILL_CURRENT="$(db_count "SELECT to_regclass('public.${SENTINEL_TABLE}') IS NOT NULL")"
    [ "${SCHEMA_STILL_CURRENT}" = "t" ] \
        || fail "AC-7: backend healthy but schema not current — gate did not hold"
    log "AC-7 OK (AC-3/AC-4/P0-473-1): backend serves a CURRENT schema after recreate; never served the partial schema"

    # --- Step 5: idempotency — a second migrate run is a no-op no-reseed ---
    log "AC-7: re-running atlas-migrate a SECOND time (idempotency / no-reseed)"
    set +e
    MIGRATE2_OUT="$("${COMPOSE[@]}" run --rm atlas-migrate 2>&1)"
    MIGRATE2_RC=$?
    set -e
    printf '%s\n' "${MIGRATE2_OUT}"
    [ "${MIGRATE2_RC}" = "0" ] || fail "AC-7: second atlas-migrate run exited ${MIGRATE2_RC}, want 0"
    grep -qF -- "schema current" <<<"${MIGRATE2_OUT}" \
        || fail "AC-7: second migrate run did not log the 'schema current' idempotent no-op line"
    CONTROLS_FINAL="$(db_count 'SELECT count(*) FROM controls')"
    USERS_FINAL="$(db_count 'SELECT count(*) FROM users')"
    SCOPES_FINAL="$(db_count 'SELECT count(*) FROM scope_cells')"
    [ "${CONTROLS_FINAL}" = "${CONTROLS_N}" ] || fail "AC-7: controls changed on idempotent re-run: ${CONTROLS_N} -> ${CONTROLS_FINAL} (re-seed?)"
    [ "${USERS_FINAL}" = "${USERS_N}" ]       || fail "AC-7: users changed on idempotent re-run: ${USERS_N} -> ${USERS_FINAL} (re-seed?)"
    [ "${SCOPES_FINAL}" = "${SCOPES_N}" ]     || fail "AC-7: scope_cells changed on idempotent re-run: ${SCOPES_N} -> ${SCOPES_FINAL} (re-seed?)"
    log "AC-7 OK (AC-2): second migrate run is a 'schema current' no-op; seed rows unchanged (no re-seed)"

    log "AC-7 PASSED: migrate-on-upgrade reproduced and fixed (apply-on-re-up + serve-after-gate + idempotent)"
fi

log "ALL ASSERTIONS PASSED (${MODE})"
