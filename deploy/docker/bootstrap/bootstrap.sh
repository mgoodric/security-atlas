#!/bin/sh
# security-atlas — docker-compose self-host first-boot bootstrap (slice 037).
#
# Runs as the one-shot `atlas-bootstrap` compose service. It is the
# integration glue that makes the bundle "installable + seeded": it turns
# a freshly-migrated Postgres into a usable security-atlas deployment.
#
# Slice 473: SQL migrations are NO LONGER applied here. They moved to the
# dedicated always-run `atlas-migrate[-edge]` service (migrate.sh), which
# both this bootstrap and the atlas backend `depends_on` with
# `condition: service_completed_successfully`. So by the time this script
# runs, the schema is already current AND the atlas_app password is set.
# This script does ONLY the first-boot-only steps:
#
#   1. wait for Postgres to accept connections
#   2. seed: default tenant + builtin scope dimension + default scope cell
#      + default local user (argon2id password hash)
#   3. import the SCF catalog + the bundled SOC 2 crosswalk (or SOC2_CROSSWALK), and re-import
#      every other bundled crosswalk already imported (#2014)
#   4. wait for the atlas server's /health to return 200
#   5. ensure an OAuth client + upload the 65 stock control bundles
#
# With SCF_CATALOG set to an operator's own release, step 3 also loads the
# bundled sample as a legacy release, and step 5 ends by re-importing the
# operator's catalog to move the stock content onto it (#3061).
#
# Why the split (confirmed production incident, 2026-06-05): the old
# bootstrap was the ONLY migrate path AND was one-shot/un-labelled, so
# Watchtower advanced the binary while the migrate step never re-ran —
# the binary served against a stale schema and a masked HTTP 500 surfaced
# hours later. migrate.sh's header documents the incident in full.
#
# Idempotent: every phase is safe to re-run. seed.sql uses ON CONFLICT
# DO NOTHING; SCF import and control upload both upsert. So
# `docker compose up` after a restart re-runs this container and it
# exits 0 without duplicating anything (the migrate-on-upgrade footgun
# this slice fixed lived in the MIGRATE step, which is now its own
# always-run service — re-running THIS bootstrap stays a one-shot seed
# no-op).
#
# Required env (set by docker-compose.yml from .env / .env.example):
#   DATABASE_URL                 atlas_migrate connection string (BYPASSRLS)
#   ATLAS_HTTP_URL               e.g. http://atlas:8080
#   ATLAS_BOOTSTRAP_TENANT       default tenant UUID
#   ATLAS_DEFAULT_USER_EMAIL     default local sign-in email
#   ATLAS_DEFAULT_USER_PASSWORD  default local sign-in password
#
# Slice 473: ATLAS_APP_PASSWORD is consumed by migrate.sh (it sets the
# atlas_app role password as part of the DDL-role migrate step), not here.
#
# Slice 196: ATLAS_BOOTSTRAP_TOKEN is no longer consumed by this script.
# Phase 5 issues an OAuth client at runtime via `atlas-cli oauth
# issue-client --tenant $ATLAS_BOOTSTRAP_TENANT`, persists credentials to
# ${ATLAS_DATA_DIR}/oauth-bootstrap-credentials.json (mode 0600), and
# drives `atlas-cli controls upload --client-id ... --client-secret ...`.
# The atlas service still consumes ATLAS_BOOTSTRAP_TOKEN to mint the
# slice-037 fixed-token admin credential (AC-4 transitional — keeps
# the legacy operator path warm; spillover slice will retire it).
#
# This script connects to Postgres as atlas_migrate (BYPASSRLS) — the only
# context allowed to write across the RLS boundary during bootstrap.

set -eu

BOOTSTRAP_DIR="$(dirname "$0")"
REPO_ROOT="${REPO_ROOT:-/repo}"
SCF_SAMPLE="$REPO_ROOT/migrations/fixtures/scf-sample.json"
SCF_CATALOG="${SCF_CATALOG:-$SCF_SAMPLE}"
CONTROLS_DIR="${CONTROLS_DIR:-$REPO_ROOT/controls/soc2}"
CROSSWALKS_DIR="${CROSSWALKS_DIR:-$REPO_ROOT/data/crosswalks}"
# security-atlas#3125: a crosswalk file to import in place of the bundled SOC 2
# one, or `none` to import none. Empty = the bundled file.
SOC2_CROSSWALK="${SOC2_CROSSWALK:-}"

log() { echo "[bootstrap] $*"; }

# security-atlas#2005: psql gets PSQL_URL (no password) and reads the
# password from PGPASSWORD, so it never appears in the process list.
# atlas-cli still reads DATABASE_URL from its environment, not argv.
# shellcheck source=deploy/docker/bootstrap/pg-conn.sh
. "$BOOTSTRAP_DIR/pg-conn.sh"
pg_conn_split

# security-atlas#2353: decide up front whether ATLAS_HTTP_URL may take the
# client secret and bearer over plain http://, so a remote http:// URL
# fails before seeding rather than after a credential has been sent.
# shellcheck source=deploy/docker/bootstrap/http-endpoint.sh
. "$BOOTSTRAP_DIR/http-endpoint.sh"
atlas_http_flag "$ATLAS_HTTP_URL" || exit 1

# security-atlas#1723: the script also runs outside the bundled image (an
# adopter running it by hand on macOS), so it must not assume busybox wget
# or a compose stack. in_container gates every `docker compose` hint;
# http_ok uses curl when present (macOS, most Linux) and wget otherwise
# (the postgres:alpine image ships busybox wget, not curl). Both carry a
# request timeout (#1902): curl has none by default and busybox wget waits
# ~900s, so a server that accepts but never answers would stall the poll.
in_container() { [ -f /.dockerenv ] || [ -f /run/.containerenv ]; }

if command -v curl >/dev/null 2>&1; then
    http_ok() { curl -fsS --connect-timeout 2 --max-time 5 -o /dev/null "$1" 2>/dev/null; }
elif command -v wget >/dev/null 2>&1; then
    http_ok() { wget -q -T 5 -O /dev/null "$1" 2>/dev/null; }
else
    log "ERROR: neither curl nor wget is installed; one is needed to poll atlas /health"
    exit 1
fi

# ----- Phase 1: wait for Postgres -----
#
# Slice 473: this bootstrap is gated on `atlas-migrate` via
# `service_completed_successfully`, so by the time it runs the schema is
# already current (roles created, all forward migrations applied,
# atlas_app password set). We still wait for Postgres to accept our own
# connection before seeding — the migrate gate guarantees the schema, the
# wait-loop just covers the (brief) window between migrate exiting and
# Postgres accepting this fresh connection.
log "waiting for Postgres..."
i=0
until psql "$PSQL_URL" -c 'SELECT 1' >/dev/null 2>&1; do
    i=$((i + 1))
    if [ "$i" -ge 60 ]; then
        log "ERROR: Postgres not reachable after 60 attempts"
        exit 1
    fi
    sleep 2
done
log "Postgres reachable"

# Slice 473: migrations + roles + atlas_app password moved to migrate.sh
# (the always-run, fail-closed `atlas-migrate` service). They are NOT
# re-applied here — the `service_completed_successfully` gate guarantees
# the schema is current before this seed step runs.

# ----- Phase 2: seed default tenant / scope / user -----
log "generating argon2id hash for the default user password..."
DEFAULT_USER_HASH="$(printf '%s\n' "$ATLAS_DEFAULT_USER_PASSWORD" | atlas-cli bootstrap hash-password)"

log "seeding default tenant + scope + user..."
psql "$PSQL_URL" -v ON_ERROR_STOP=1 \
    -v default_tenant_id="$ATLAS_BOOTSTRAP_TENANT" \
    -v default_user_email="$ATLAS_DEFAULT_USER_EMAIL" \
    -v default_user_password_hash="$DEFAULT_USER_HASH" \
    -f "$BOOTSTRAP_DIR/seed.sql"

# An upload takes the admin role, which a bootstrap client holds only while
# phase 5b uploads. A run killed outright in that window (SIGKILL, a lost
# node) cannot revoke it, so take it from every client a bootstrap made for
# this tenant, here, before any later phase can fail. That includes clients
# whose secret went with a Helm Job's pod, and disabled clients, whose role
# would come back if the row were enabled again. Only the names phase 5a
# issues are matched.
TENANT_SHORT="$(printf '%s' "$ATLAS_BOOTSTRAP_TENANT" | tr -d -- '-' | cut -c1-8)"
OAUTH_CLIENT_NAME="atlas-bootstrap-controls-${TENANT_SHORT}"
LEFT_ADMIN="$(psql "$PSQL_URL" -v ON_ERROR_STOP=1 -tA \
    -v tenant="$ATLAS_BOOTSTRAP_TENANT" -v name="$OAUTH_CLIENT_NAME" <<'SQL'
SELECT c.client_id
  FROM oauth_clients c
  JOIN user_roles r ON r.tenant_id = c.bound_tenant_id
                   AND r.user_id = 'oauth_client:' || c.client_id
                   AND r.role = 'admin'
 WHERE c.bound_tenant_id = :'tenant'
   AND c.name ~ ('^' || :'name' || '(-retry-[0-9]+)?$');
SQL
)"
for client_id in $LEFT_ADMIN; do
    log "revoking the admin role an earlier bootstrap left on client $client_id"
    atlas-cli oauth revoke-role "$client_id" admin >/dev/null
done

# ----- Phase 3: import the SCF catalog -----
log "importing SCF catalog from $SCF_CATALOG ..."
atlas-cli catalog import-scf "$SCF_CATALOG"

# security-atlas#3061: the stock controls, crosswalks and policies declare
# the sample's release (scf_release: test-2026.3, #1773 / #3033), so an
# install on its own SCF release loads the sample too. --keep-current loads
# it as legacy: the operator's release stays current, and a sample already
# loaded is a frozen no-op (#1768). After the stock uploads, the operator's
# catalog is imported again (below) so the stock controls and SOC 2 edges
# move onto its anchors wherever the code and title match.
#
# security-atlas#3126: the sample loads only when something bootstrap seeds
# pins to it (sample_release_needed, crosswalks.sh). Otherwise it would be a
# permanent legacy release, removable only with SQL.
# shellcheck source=deploy/docker/bootstrap/crosswalks.sh
. "$BOOTSTRAP_DIR/crosswalks.sh"
BYO_CATALOG=0
if [ "$SCF_CATALOG" != "$SCF_SAMPLE" ]; then
    BYO_CATALOG=1
    if _sample_reason="$(sample_release_needed)"; then
        log "loading the bundled SCF sample beside it, for the pin of $_sample_reason ..."
        atlas-cli catalog import-scf --keep-current "$SCF_SAMPLE"
    else
        log "not loading the bundled SCF sample: no stock controls and no bundled SOC 2 crosswalk to pin to it"
    fi
fi

# security-atlas#1721: without a crosswalk the stock SOC 2 controls map to
# zero framework requirements and /v1/frameworks lists only SCF. The SOC 2
# crosswalk's anchors all exist in the SCF sample imported above, so it is
# the one imported by default. Upsert, so re-runs are no-ops. Other
# frameworks stay opt-in: the command for each is printed on first install.
#
# security-atlas#1888: the printed command must run from the repo root on
# the stack that printed it, so the compose arguments and the service name
# come from the compose file (ATLAS_COMPOSE_ARGS, ATLAS_BOOTSTRAP_SERVICE).
# First install = the SOC 2 framework row did not exist before this import.
COMPOSE_ARGS="${ATLAS_COMPOSE_ARGS:--f deploy/docker/docker-compose.yml}"
BOOTSTRAP_SERVICE="${ATLAS_BOOTSTRAP_SERVICE:-atlas-bootstrap}"
#
# security-atlas#3125: SOC2_CROSSWALK replaces the bundled file or, as
# `none`, skips the import; see crosswalks.sh.
import_soc2_crosswalk

# security-atlas#2014: converge every other bundled crosswalk this install
# already imported to the bundled file, so an upgrade moves HIPAA, ISO, PCI
# DSS and NIST CSF edges off retired SCF anchors the way it moves SOC 2's.
# Frameworks never imported are skipped. The import retires edges the
# bundled file no longer lists (every one is printed) and keeps edges other
# sources wrote. A failure is a warning: it never blocks boot.
log "converging the other imported bundled crosswalks in $CROSSWALKS_DIR ..."
if ! atlas-cli catalog converge-crosswalks --exclude "$SOC2_BUNDLED_NAME" "$CROSSWALKS_DIR"; then
    log "WARNING: a bundled crosswalk did not converge (see above); boot continues, re-run it with atlas-cli catalog import-crosswalk"
fi

# ----- Phase 4: wait for the atlas server /health -----
log "waiting for atlas /health at $ATLAS_HTTP_URL/health ..."
i=0
until http_ok "$ATLAS_HTTP_URL/health"; do
    i=$((i + 1))
    if [ "$i" -ge 90 ]; then
        log "ERROR: atlas /health not 200 after 90 attempts"
        exit 1
    fi
    sleep 2
done
log "atlas /health is up"

# ----- Phase 5a: ensure an OAuth client for bundle upload -----
#
# Slice 196 migrates this bootstrap step off the pre-shared
# ATLAS_BOOTSTRAP_TOKEN onto OAuth client_credentials. The client is
# issued ONCE per deployment + persisted to a 0600 file under
# ${ATLAS_DATA_DIR}; subsequent re-runs of this container reuse the
# persisted credentials.
#
# Uniqueness (P0-196-3): the client name carries an 8-hex-char
# fingerprint derived from ATLAS_BOOTSTRAP_TENANT so multi-instance
# docker-compose runs with distinct tenants get distinct client names
# (avoiding ErrDuplicateName collisions across deployments).
# Single-deployment re-runs reuse the persisted file before ever
# calling oauth issue-client.
ATLAS_DATA_DIR="${ATLAS_DATA_DIR:-/var/lib/atlas-bootstrap}"
OAUTH_CREDS_FILE="${ATLAS_DATA_DIR}/oauth-bootstrap-credentials.json"

mkdir -p "$ATLAS_DATA_DIR"
chmod 0700 "$ATLAS_DATA_DIR" 2>/dev/null || true

if [ -s "$OAUTH_CREDS_FILE" ]; then
    log "reusing persisted OAuth bootstrap credentials at $OAUTH_CREDS_FILE"
else
    log "issuing OAuth bootstrap client '$OAUTH_CLIENT_NAME' ..."
    # `oauth issue-client` prints two lines to stdout:
    #   client_id: <uuid>
    #   client_secret: <plaintext>
    # Capture, parse, persist. If the client already exists in the DB
    # (ErrDuplicateName — credentials file was wiped but DB row remains),
    # fall back to a unix-second-suffixed retry name so bootstrap stays
    # idempotent against operator volume wipes.
    set +e
    #
    # security-atlas#1739: the client is bound to ATLAS_BOOTSTRAP_TENANT so
    # the controls it uploads land in the tenant the default user signs in
    # to. An unbound client's writes are refused.
    ISSUE_OUT="$(atlas-cli oauth issue-client "$OAUTH_CLIENT_NAME" --tenant "$ATLAS_BOOTSTRAP_TENANT" 2>&1)"
    ISSUE_RC=$?
    set -e
    if [ "$ISSUE_RC" -ne 0 ]; then
        case "$ISSUE_OUT" in
            *"already exists"*)
                RETRY_NAME="${OAUTH_CLIENT_NAME}-retry-$(date -u +%s)"
                log "  '$OAUTH_CLIENT_NAME' already exists — issuing '$RETRY_NAME' instead"
                ISSUE_OUT="$(atlas-cli oauth issue-client "$RETRY_NAME" --tenant "$ATLAS_BOOTSTRAP_TENANT")"
                OAUTH_CLIENT_NAME="$RETRY_NAME"
                ;;
            *)
                log "ERROR: oauth issue-client failed: $ISSUE_OUT"
                exit 1
                ;;
        esac
    fi
    OAUTH_CLIENT_ID="$(printf '%s\n' "$ISSUE_OUT" | sed -n 's/^client_id: //p')"
    OAUTH_CLIENT_SECRET="$(printf '%s\n' "$ISSUE_OUT" | sed -n 's/^client_secret: //p')"
    if [ -z "$OAUTH_CLIENT_ID" ] || [ -z "$OAUTH_CLIENT_SECRET" ]; then
        log "ERROR: failed to parse client_id / client_secret from issue-client output"
        exit 1
    fi
    # Persist with mode 0600 BEFORE writing content so the secret never
    # lives in a world-readable file for any window.
    (umask 0177 && printf '{"client_id":"%s","client_secret":"%s","name":"%s"}\n' \
        "$OAUTH_CLIENT_ID" "$OAUTH_CLIENT_SECRET" "$OAUTH_CLIENT_NAME" \
        > "$OAUTH_CREDS_FILE")
    chmod 0600 "$OAUTH_CREDS_FILE"
    log "persisted OAuth bootstrap credentials to $OAUTH_CREDS_FILE (mode 0600)"
fi

# Read credentials (always — both first-run and reuse paths land here).
OAUTH_CLIENT_ID="$(sed -n 's/.*"client_id":"\([^"]*\)".*/\1/p' "$OAUTH_CREDS_FILE")"
OAUTH_CLIENT_SECRET="$(sed -n 's/.*"client_secret":"\([^"]*\)".*/\1/p' "$OAUTH_CREDS_FILE")"
if [ -z "$OAUTH_CLIENT_ID" ] || [ -z "$OAUTH_CLIENT_SECRET" ]; then
    log "ERROR: persisted credentials file at $OAUTH_CREDS_FILE missing client_id/secret"
    exit 1
fi

# security-atlas#1739: a client persisted by an older bootstrap was issued
# unbound. Bind it to the bootstrap tenant; for a client already bound
# there this is a no-op, and a client bound elsewhere fails loudly here
# rather than uploading into the wrong tenant.
atlas-cli oauth bind-client "$OAUTH_CLIENT_ID" --tenant "$ATLAS_BOOTSTRAP_TENANT" >/dev/null
# Whatever this boot goes on to do, the client starts it without the role.
atlas-cli oauth revoke-role "$OAUTH_CLIENT_ID" admin >/dev/null

# ----- Phase 5b: upload the 65 stock control bundles -----
log "uploading control bundles from $CONTROLS_DIR ..."
# #3145: the folder form tries every bundle, prints one line per bundle and
# an `uploaded N, skipped N, failed N` summary, then exits non-zero if any
# failed (set -eu stops bootstrap there). One run names every bad bundle
# instead of stopping at the first. Directories without a control.yaml are
# skipped, as the old per-directory loop did.
# atlas-cli refuses plain http:// to a non-loopback host (#2257).
# INSECURE_HTTP_FLAG is --allow-insecure-http only for the compose
# service http://atlas:<port>, which never leaves the host, and empty
# otherwise (#2353, http-endpoint.sh). Unquoted so empty adds no arg.
# An empty or non-existent CONTROLS_DIR is the documented "seed none" setup
# (docs/SELF_HOSTING.md, .env.example); the CLI errors on an empty folder, so
# guard here and carry on to the later phases.
if ls "$CONTROLS_DIR"/*/control.yaml >/dev/null 2>&1; then
    # An upload takes the admin role. The client holds it for this step
    # only, so the secret left on the volume does not carry it: every exit
    # from here, a failure or a HUP, INT or TERM included, revokes it. The
    # upload runs in the background because sh defers a trap until a
    # foreground command ends, which can outlast a stop's grace period.
    upload_pid=""
    upload_status=0
    drop_upload_role() {
        exit_status=$?
        # A further signal must not cut the revoke short; atlas-cli inherits
        # the ignored HUP and INT, so Ctrl-C does not reach it either.
        trap '' HUP INT TERM
        trap - EXIT
        if [ -n "$upload_pid" ]; then
            kill "$upload_pid" 2>/dev/null || true
            wait "$upload_pid" 2>/dev/null || true
        fi
        atlas-cli oauth revoke-role "$OAUTH_CLIENT_ID" admin >/dev/null || exit_status=1
        exit "$exit_status"
    }
    trap drop_upload_role EXIT
    trap 'exit 129' HUP
    trap 'exit 130' INT
    trap 'exit 143' TERM
    atlas-cli oauth grant-role "$OAUTH_CLIENT_ID" admin >/dev/null
    # shellcheck disable=SC2086
    atlas-cli controls upload "$CONTROLS_DIR" \
        $INSECURE_HTTP_FLAG \
        --endpoint "$ATLAS_HTTP_URL" \
        --issuer "$ATLAS_HTTP_URL" \
        --client-id "$OAUTH_CLIENT_ID" \
        --client-secret "$OAUTH_CLIENT_SECRET" &
    upload_pid=$!
    wait "$upload_pid" || upload_status=$?
    upload_pid=""
    atlas-cli oauth revoke-role "$OAUTH_CLIENT_ID" admin >/dev/null
    trap - EXIT HUP INT TERM
    [ "$upload_status" -eq 0 ] || exit "$upload_status"
else
    log "no control bundles under $CONTROLS_DIR; seeding none"
fi

# security-atlas#3061: the stock controls and the SOC 2 edges just bound in
# the sample's legacy release. Re-importing the operator's catalog is a
# frozen no-op that runs the re-bind (#1971) and the edge carry (#2315):
# each moves onto the current release where the anchor keeps its code and
# title, and the rest are queued for review.
#
# security-atlas#3126: keyed on the sample being in the database, not on this
# boot's decision, so a boot that skipped the load still re-binds on an
# install whose sample an earlier boot loaded (converge, above, re-imports
# into it every boot). With no sample there is nothing to re-bind.
if [ "$BYO_CATALOG" = "1" ] && sample_release_loaded; then
    log "re-binding stock content onto $SCF_CATALOG ..."
    atlas-cli catalog import-scf "$SCF_CATALOG"
fi

# security-atlas#3360: one freshness refresh now that every control version
# this run creates exists, so the dashboard does not count new versions as
# stale until the next scheduled refresh. A failure is a warning: that
# refresh still runs.
log "refreshing evidence freshness..."
if ! atlas-cli catalog refresh-freshness --tenant "$ATLAS_BOOTSTRAP_TENANT"; then
    log "WARNING: evidence freshness was not refreshed (see above); boot continues, the next scheduled refresh covers it"
fi

log "bootstrap complete — security-atlas is seeded and ready"
