# security-atlas — task runner
# Run `just` (no args) to list available recipes.

set shell := ["bash", "-cu"]

# -trimpath for every Go command a recipe, or a script it calls, runs (#3389).
# Without it Go puts the checkout path into compiled packages, so each worktree
# fills the build cache with its own copy. Set here rather than on each command
# so a new recipe cannot forget it. The GOFLAGS environment variable is kept; a
# value set with `go env -w GOFLAGS=...` is overridden.
export GOFLAGS := trim(env_var_or_default("GOFLAGS", "") + " -trimpath")

default: list

# List all recipes
list:
    @just --list

# Build all components (Go + frontend)
build: build-go build-frontend

# Build Go binaries (atlas, atlas-cli, atlas-oscal). CGO_ENABLED=0 matches the
# release and image builds (.goreleaser.yaml, deploy/docker): nothing we ship
# needs C, and it keeps a broken system C toolchain from blocking the build.
build-go:
    CGO_ENABLED=0 go build ./...

# Build frontend workspaces (web, sdk/typescript)
build-frontend:
    npm run build --workspaces --if-present

# Run all tests
test: test-go test-frontend

# Run Go tests (unit only — integration tests behind the `integration` build tag)
test-go:
    go test ./...

# Run integration tests. Fails without DATABASE_URL and DATABASE_URL_APP rather
# than skipping (#3433). Optional packages; default ./internal/db/...
# -count=1: with -trimpath worktrees build identical test binaries, so a cached
# pass could come from a worktree with other migrations (#3389).
test-integration *pkgs:
    bash scripts/integration-test.sh {{pkgs}}

# Run frontend tests
test-frontend:
    cd web && npm test --if-present

# Run all linters (Go + frontend + Python)
lint: lint-go lint-errleak lint-duphelper lint-soc2-coverage lint-frontend lint-python

# Pinned golangci-lint version. Mirrors the `version:` pin on the
# golangci-lint-action in .github/workflows/ci.yml (the required `Go · lint`
# check) so local `just lint-go` and CI enforce the SAME analyzer set. A
# floating version would let an upstream release red-wall every open PR with
# no review (slice 416; same class as slice 090's govulncheck@latest). Bump
# this AND the ci.yml pin together in a dedicated `chore(golangci):` slice so
# the new analyzer set lands as an auditable diff (mirrors SQLC_VERSION).
GOLANGCI_VERSION := "v2.15.0"

# Verify the installed golangci-lint matches the pin. `golangci-lint version`
# prints e.g. "golangci-lint has version 2.15.0 built with ..." — extract the
# bare X.Y.Z and compare against the pin (sans leading `v`).
golangci-version-check:
    @installed=$(golangci-lint version 2>/dev/null | sed -nE 's/.*has version ([0-9]+\.[0-9]+\.[0-9]+).*/\1/p'); \
    pinned=$(echo "{{GOLANGCI_VERSION}}" | sed 's/^v//'); \
    if [ "$installed" != "$pinned" ]; then \
        echo "golangci-lint version mismatch: installed=${installed:-missing} pinned=$pinned"; \
        echo "Install the pinned version: 'brew install golangci-lint' on macOS, or download from https://github.com/golangci/golangci-lint/releases/tag/{{GOLANGCI_VERSION}}"; \
        exit 1; \
    fi

# Lint Go (golangci-lint). The version check ensures local lint enforces the
# same analyzer set as CI's required `Go · lint` gate.
lint-go: golangci-version-check
    golangci-lint run ./...

# Slice 367 — CWE-209 errleak check.
# Rejects new code that reflects err.Error() into a 5xx JSON response body.
# Background: docs/audits/327-...-report.md finding M-2.
lint-errleak:
    go run ./cmd/scripts/errleak-lint ./internal/api/...

# Slice 369 — duplicate-helper check.
# Rejects new package-local writeJSON/writeError/writeServerErr declarations
# in internal/api/* that duplicate the shared httpresp/httperr helpers.
# Background: docs/audits/328-code-review-comprehensive-report.md finding H-1.
lint-duphelper:
    go run ./cmd/scripts/duphelper-lint ./internal/api/...

# #2426 — the SOC 2 stock control kit covers >= 80% of the crosswalked TSC codes.
lint-soc2-coverage:
    go run ./cmd/scripts/coverage-check

# Lint frontend (eslint)
lint-frontend:
    cd web && npm run lint --if-present

# Lint Python (ruff)
lint-python:
    ruff check .

# Format all code (in-place)
fmt: fmt-go fmt-frontend fmt-python

# Format Go (gofmt + goimports). Module path resolved from go.mod so renames don't drift.
fmt-go:
    gofmt -w .
    goimports -w -local "$(go list -m)" .

# Format frontend (prettier). Runs the pre-commit prettier hook, so web/ is
# formatted by the one pinned prettier (.pre-commit-config.yaml rev). web/
# pins no prettier of its own, and an ad-hoc `npx prettier` is the latest
# release, which lays out unions and empty for-clauses differently and
# would undo the hook's output (#2583). pre-commit exits 1 when it rewrites
# files, so a second run decides: 0 once the tree is formatted.
fmt-frontend:
    pre-commit run prettier --files $(git ls-files web) >/dev/null || pre-commit run prettier --files $(git ls-files web)

# Format Python (ruff format)
fmt-python:
    ruff format .

# Install pre-commit hooks (commit + push stages)
install-hooks:
    pre-commit install --install-hooks
    pre-commit install --hook-type pre-push --install-hooks
    @echo "pre-commit hooks installed (commit + push). Bad-format commits and pushes will be rejected locally."

# Run pre-commit against the whole tree
hooks-run:
    pre-commit run --all-files

# What CI runs (lint + test + build)
ci: lint test build

# Regenerate every derived logo asset from the canonical candidate-04
# SVG. On-demand, NOT a CI gate (slice 075 P0-A5 — generated assets are
# committed; freshness is a maintainer act tied to logo updates).
#
# Reads:
#   docs/design/logo-candidates/candidate-04/mark.svg          (canonical, full mark)
#   docs/design/logo-candidates/candidate-04/mark-favicon.svg  (simplified favicon variant)
#
# Writes (overwrites in place):
#   web/public/{logo-light,logo-dark}.{svg,png}
#   web/public/{favicon.ico,apple-touch-icon.png,icon-192.png,icon-512.png}
#   web/public/{og-image.png,twitter-card.png}
#   docs-site/docs/assets/{logo-light.svg,logo-dark.svg,favicon.png}
#   docs/images/{logo-light.png,logo-dark.png}
#
# Toolchain: Sharp (transitive of next@^16; npm install must have run
# at the workspace root). No new image-processing dependency added per
# slice 075 AC-10 + P0.
regen-logo:
    node scripts/regen-logo-variants.mjs

# Tidy Go modules and verify no diff
tidy:
    go mod tidy
    git diff --exit-code -- go.mod || (echo "go.mod changed; commit the diff" && exit 1)
    @if [ -f go.sum ]; then git diff --exit-code -- go.sum || (echo "go.sum changed; commit the diff" && exit 1); fi

# ----- Database / migrations -----
#
# DATABASE_URL points at the migration role (superuser-or-BYPASSRLS). Atlas
# uses it for DDL.
# DATABASE_URL_APP points at the application role (NOSUPERUSER NOBYPASSRLS).
# Integration tests use it.
# ATLAS_DEV_URL is a separate ephemeral Postgres for `atlas migrate diff`.

# Apply bootstrap roles, then every forward SQL migration not yet recorded in
# the `schema_migrations` ledger. This is the same script the compose
# `atlas-migrate` service runs, so it is safe to re-run: files already in the
# ledger are skipped, and a failing file exits non-zero with no ledger row.
# A database migrated before this recipe used the ledger has no
# `schema_migrations` rows; drop and recreate it (`just db-down && just db-up`).
migrate-up:
    REPO_ROOT="$PWD" sh deploy/docker/bootstrap/migrate.sh

# There is no `migrate-down`. The ledger is forward-only (as is the compose
# `atlas-migrate` service), and the `.down.sql` files do not cover every
# forward migration, so a rollback could not keep `schema_migrations` in step
# with the schema. For a clean local reset, recreate the database:
# `just db-down && just db-up && just migrate-up`.

# The roles come from 01-roles.sql at cluster init, as in the compose bundle.
# atlas_migrate gets the local-only password `atlas_migrate`; `migrate-up` sets
# atlas_app's from $ATLAS_APP_PASSWORD. The waits use TCP because the image's
# init server answers on the socket only.
# A container made before the loopback binding keeps its old one: `just db-down` first.
# Start a local Postgres 16 in Docker for development
db-up:
    docker run -d --name security-atlas-pg \
        -e POSTGRES_PASSWORD=postgres \
        -e POSTGRES_DB=security_atlas \
        -p 127.0.0.1:5432:5432 \
        -v "$PWD/migrations/bootstrap/01-roles.sql:/docker-entrypoint-initdb.d/01-roles.sql:ro" \
        postgres:16-alpine
    i=0; until docker exec security-atlas-pg pg_isready -q -h 127.0.0.1 -U postgres; do i=$((i+1)); [ "$i" -lt 60 ] || exit 1; sleep 1; done
    docker exec security-atlas-pg psql -h 127.0.0.1 -U postgres -d security_atlas -v ON_ERROR_STOP=1 \
        -c "ALTER ROLE atlas_migrate PASSWORD 'atlas_migrate'"

# Tear down the local Postgres
db-down:
    docker rm -f security-atlas-pg

# No Docker; needs initdb/pg_ctl/psql, on PATH or from Homebrew's keg-only
# postgresql@16. Safe beside other worktrees'
# clusters: it refuses to run SQL against a server whose data_directory is
# not its own (#2033). Load the URLs with: eval "$(scripts/scratch-pg.sh env)"
# Per-worktree scratch Postgres on a free port, migrated
scratch-pg-up:
    bash scripts/scratch-pg.sh up

# Stop and delete this worktree's scratch cluster
scratch-pg-down:
    bash scripts/scratch-pg.sh down

# Self-test: scratch-pg.sh refuses a foreign cluster and drops nothing
scratch-pg-test:
    bash scripts/scratch-pg_test.sh

# Pinned sqlc version. The committed `internal/db/dbx/*.go` files were
# emitted by sqlc v1.31.1; running `sqlc generate` with any other version
# will produce drift that no committer intended. The pin lives here as the
# single source of truth; CONTRIBUTING.md and CLAUDE.md reference it.
# Bump via a dedicated `chore(sqlc):` slice so the regen diff is auditable
# (slice 109 was the first such regen reset).
SQLC_VERSION := "v1.31.1"

# Verify the installed sqlc matches the pin. Used by `sqlc-generate` and
# the CI drift-check job. Fails with an actionable message when the
# binary version doesn't match the SQLC_VERSION pin.
sqlc-version-check:
    @installed=$(sqlc version 2>/dev/null || echo "missing"); \
    if [ "$installed" != "{{SQLC_VERSION}}" ]; then \
        echo "sqlc version mismatch: installed=$installed pinned={{SQLC_VERSION}}"; \
        echo "Install the pinned version: 'brew install sqlc' on macOS, or download from https://github.com/sqlc-dev/sqlc/releases/tag/{{SQLC_VERSION}}"; \
        exit 1; \
    fi

# Generate sqlc code from the migration schema + queries. The version
# check ensures byte-stable generation across contributors — without it,
# each contributor's local sqlc emits subtly different bytes (typed enums
# vs `interface{}`, alphabetization, comment hoisting) and PRs spuriously
# touch the whole `internal/db/dbx/` tree.
sqlc-generate: sqlc-version-check
    sqlc generate

# Generate the metrics-reference docs page from catalogs/metrics/*.yaml.
# Slice 076 AC-18 — the reference page is auto-generated so it never
# drifts from the YAML catalog. Run before `mkdocs build --strict`.
metrics-reference:
    ./scripts/gen-metrics-reference.sh

# Generate the OpenAPI 3.1 spec at docs/openapi.yaml from the canonical
# RouteSpecs slice in internal/api/openapi/routes.go. Slice 140 —
# deterministic + offline; two runs produce byte-identical output. The
# BLOCKING openapi-drift-check CI job (slice 140 D3 / P0-A2) asserts
# this committed file is in lockstep with the generator + the chi
# route registrations under internal/api/*/. Local repro of the CI
# check: `bash scripts/check-openapi-drift.sh`.
openapi-generate:
    go run ./cmd/atlas-openapi --out docs/openapi.yaml

# Reproduce the BLOCKING openapi-drift-check CI guard locally. Exits
# non-zero on drift between docs/openapi.yaml and either the generator
# output or the chi registrations under internal/api/*/. Slice 140.
openapi-drift-check:
    bash scripts/check-openapi-drift.sh

# Export every declared lifecycle transition table (#2146) as JSON, one
# document per lifecycle, to docs/lifecycles/. The in-app help's diagram
# check (#2148) reads them. cmd/atlas-lifecycles' TestExport_MatchesCommitted
# fails `just test` when the committed documents drift from the tables.
lifecycles-export:
    go run ./cmd/atlas-lifecycles --out docs/lifecycles

# Pre-render the lifecycle diagrams in web/help/modules/*.md to light and
# dark SVGs under web/public/help/diagrams/ (#2148), with the pinned Mermaid
# devDependency in the Playwright Chromium (`npx playwright install
# chromium` once). Commit the SVGs. web/lib/help/diagrams.test.ts fails
# `just test` when one is stale or draws something docs/lifecycles/ does not.
help-diagrams:
    cd web && node --no-warnings=MODULE_TYPELESS_PACKAGE_JSON scripts/render-help-diagrams.mjs

# Reproduce the config-reference drift guard locally. Slice 430 — exits
# non-zero when docs-site/docs/configuration.md and
# deploy/docker/.env.example disagree (a key in the template missing from
# the page, or a page row for a variable the template does not define).
# The config-reference-drift-check job in docs-publish.yml runs the same
# script on every PR that touches the page or the template.
config-reference-drift-check:
    bash scripts/check-config-reference-drift.sh

# Audit every public-schema table with a `tenant_id` column. Fails if any
# such table lacks an RLS policy or FORCE ROW LEVEL SECURITY. Constitutional
# invariant 6 enforcement — see docs/architecture/rls.md. Requires
# DATABASE_URL to point at a role with full pg_catalog visibility
# (atlas_migrate is the canonical choice).
audit-rls:
    ./scripts/audit-rls.sh

# Assert every Go package carrying a `//go:build integration` build tag is
# enrolled in the integration job's explicit package list in
# .github/workflows/ci.yml. Fails (naming the missing package) when a
# tagged package is neither listed nor on the slice-345 KNOWN_UNENROLLED
# allowlist. Slice 334 framework-audit finding I-1; slice 345.
audit-integration-enrolment:
    ./scripts/audit-integration-enrolment.sh

# Assert every audit-log-family table created by migrations carries the
# slice-180 subject_module marker, except the three pre-slice-180 tables
# deliberately scoped out. OE-451 / PRIV-7.
check-audit-log-subject-module:
    bash scripts/check-audit-log-subject-module.sh

# Assert every integration test that builds api.New attaches the authz
# engine (liveroletest.Attach), opts out with a reason, or is on the
# shrinking backlog in scripts/harness-engine-backlog.txt. #3016.
# Self-test: scripts/check-harness-engine_test.sh
check-harness-engine:
    bash scripts/check-harness-engine.sh

# Assert the sharded integration matrix (scripts/integration-shards.txt) is
# COMPLETE + DISJOINT + correctly pinned: the union of all legs == the
# integration-tagged package set EXACTLY (no package dropped — T-1), no
# package on two legs (T-2), and the SCF-catalog seed cluster pinned to
# Leg A (P0-2). Slice 417. Self-test: scripts/check-integration-shard-coverage_test.sh
check-integration-shard-coverage:
    bash scripts/check-integration-shard-coverage.sh

# Assert every prefix in coverage-thresholds.json `excludes` carries a written
# `$exclude_justifications` entry (and no orphan justifications exist). Slice 333
# QA-audit finding Q-5; slice 353. Self-test: scripts/check-coverage-excludes_test.sh
check-coverage-excludes:
    bash scripts/check-coverage-excludes.sh

# Render the Helm ConfigMap under several value sets and assert the artifact
# store keys (public endpoint, path-style). Needs helm. #1939.
test-helm-artifacts:
    bash scripts/test-helm-artifacts.sh

# Install, upgrade and scale the chart on a throwaway kind cluster, with images
# built from this checkout. Needs docker, kind, kubectl and helm. #3295.
test-helm-kind:
    bash scripts/test-helm-kind.sh

# Refuse a migration whose timestamp prefix another migration already uses;
# the prefixes that collided before the check are grandfathered. #1880.
# Self-test: scripts/check-migration-timestamps_test.sh
check-migration-timestamps:
    bash scripts/check-migration-timestamps.sh

# Refuse a migration that re-creates a CHECK constraint without a value an
# earlier definition had. #3265. Self-test:
# go test ./cmd/scripts/migration-check-lists
check-migration-check-lists:
    go run ./cmd/scripts/migration-check-lists

# Fail when a ci.yml job with no `if:` is missing from merge-gate's needs
# (#1887). Self-test: scripts/check-merge-gate-needs_test.sh
check-merge-gate-needs:
    bash scripts/check-merge-gate-needs.sh

# Assert every path-filtered job in ci.yml has a stub twin with an identical
# `name:` and the complementary `if:` on the same changes output (code, go,
# web). #2099. Self-test: scripts/check-stub-twins_test.sh
check-stub-twins:
    bash scripts/check-stub-twins.sh

# Count assertions per Go test file and warn where assertion density is below
# threshold (cheap mutation-testing proxy). Slice 333 Q-6; slice 353. ADVISORY
# only — never fails. Self-test: scripts/assertion-density_test.sh
assertion-density:
    bash scripts/assertion-density.sh

# Record the integration job's wall-clock to a watermark file and warn when it
# crosses the 20-min Phase-A/B-split trigger. Slice 333 Q-8; slice 353.
# Self-test: scripts/measure-integration-wallclock_test.sh
measure-integration-wallclock:
    bash scripts/measure-integration-wallclock.sh

# Import an SCF catalog JSON release into Postgres. DATABASE_URL must point
# at a role with INSERT on scf_anchors (atlas_migrate by default).
import-scf path:
    go run ./cmd/atlas-cli catalog import-scf "{{path}}"

# Import a SOC 2 v2017 TSC crosswalk YAML into Postgres (slice 007).
# DATABASE_URL must point at atlas_migrate. The shipped DRAFT mapping file
# is at data/crosswalks/soc2-tsc-2017.yaml — every row is community_draft
# attribution pending HITL spot-check.
import-soc2 path:
    go run ./cmd/atlas-cli catalog import-soc2 "{{path}}"

# ----- Connectors -----

# Build all connector binaries
connector-build:
    CGO_ENABLED=0 go build -o ./bin/aws-connector ./connectors/aws/cmd/aws-connector

# Build the Slack connector binary (slice 443).
connector-build-slack:
    CGO_ENABLED=0 go build -o ./bin/slack-connector ./connectors/slack/cmd/slack-connector

# Build the GCP connector binary (slice 442).
connector-build-gcp:
    CGO_ENABLED=0 go build -o ./bin/gcp-connector ./connectors/gcp/cmd/gcp-connector

# Trigger a connector run. Args: <vendor> <kind>. Required env vars:
#   SECURITY_ATLAS_ENDPOINT  platform gRPC endpoint
#   SECURITY_ATLAS_TOKEN     bearer token (issued via `atlas-cli credentials issue`)
#   AWS_ROLE_ARN             IAM role to assume in the target account
#   AWS_REGION               primary AWS region
#   AWS_ENVIRONMENT          environment tag fallback when Organizations is unavailable
connector-run vendor kind:
    just connector-build
    ./bin/{{vendor}}-connector run \
        --endpoint="$SECURITY_ATLAS_ENDPOINT" \
        --token="$SECURITY_ATLAS_TOKEN" \
        --kind="{{kind}}" \
        --role-arn="$AWS_ROLE_ARN" \
        --region="$AWS_REGION" \
        --environment="$AWS_ENVIRONMENT"

# ----- Protobuf / gRPC -----

# Lint the proto sources (buf STANDARD ruleset)
proto-lint:
    buf lint

# Format proto sources in-place
proto-format:
    buf format -w

# Generate Go bindings into gen/proto/. Commit the diff.
proto-generate:
    buf generate

# What CI does: lint + generate + assert no diff against committed gen/
proto-ci:
    buf lint
    buf generate
    git diff --exit-code -- gen/proto || (echo "gen/proto changed; run 'just proto-generate' and commit" && exit 1)

# ----- OSCAL bridge (slice 030) -----

# Sync the oscal-bridge Python env (uv) with test extras.
oscal-bridge-sync:
    cd oscal-bridge && uv sync --extra test

# Regenerate the oscal-bridge Python gRPC stubs from proto/oscal/v1.
oscal-bridge-gen:
    bash oscal-bridge/scripts/gen_proto.sh

# Run the oscal-bridge pytest suite (unit + in-process gRPC server).
oscal-bridge-test:
    cd oscal-bridge && PYTHONPATH=. uv run --extra test python -m pytest tests/ -q

# Lint + format-check the oscal-bridge Python sources (ruff).
oscal-bridge-lint:
    ruff check oscal-bridge
    ruff format --check oscal-bridge

# Run the OSCAL serialization service locally (sidecar to `atlas`).
oscal-bridge-serve address="127.0.0.1:50070":
    cd oscal-bridge && PYTHONPATH=. uv run python -m atlas_oscal_bridge.server --address {{address}}

# ----- Release -----
#
# The release pipeline (.github/workflows/release.yml) runs on tag push.
# These recipes are for local validation; they never push tags or assets.

# Validate the GoReleaser config without building.
release-check:
    goreleaser check

# Snapshot build into ./dist/ — no publish, no sign. Use to smoke-test
# that all 5 OS/arch targets cross-compile on the current Go toolchain.
release-snapshot:
    goreleaser release --snapshot --clean --skip=publish,sign

# Smoke test the installer script (offline, no network).
install-script-test:
    bash scripts/install_test.sh

# Print the version embedded in a locally-built atlas-cli binary.
# Useful for verifying ldflags wiring before cutting a tag.
print-version version:
    CGO_ENABLED=0 go build -ldflags "-X main.version={{version}}" -o /tmp/security-atlas-cli ./cmd/atlas-cli
    /tmp/security-atlas-cli --version
    /tmp/security-atlas-cli version
    rm /tmp/security-atlas-cli

# ----- Self-host (docker-compose single-VM bundle, slice 037) -----
#
# The bundle lives in deploy/docker/. It brings up Postgres + NATS +
# MinIO + the atlas server + the Next.js frontend on one VM, and on
# first boot runs migrations + seeds the default tenant/scope/user +
# imports the SCF catalog + uploads the 50 SOC 2 control bundles.
#
# Before the first `self-host-up`, copy the env template and edit it:
#   cp deploy/docker/.env.example deploy/docker/.env
# See docs/SELF_HOSTING.md and docs-site/docs/getting-started.md.

_self_host_compose := "docker compose -f deploy/docker/docker-compose.yml --env-file deploy/docker/.env"

# Validate the self-host compose file parses (no containers started).
self-host-config:
    docker compose -f deploy/docker/docker-compose.yml --env-file deploy/docker/.env.example config -q
    @echo "deploy/docker/docker-compose.yml is valid"

# Build the self-host images (atlas, bootstrap, web, oscal-bridge).
self-host-build:
    {{_self_host_compose}} build

# Bring the self-host bundle up in the background. Requires
# deploy/docker/.env (copy it from .env.example first).
self-host-up:
    {{_self_host_compose}} up -d --build

# Tail logs from the running self-host bundle.
self-host-logs:
    {{_self_host_compose}} logs -f

# Stop the self-host bundle (keeps volumes — data survives).
self-host-down:
    {{_self_host_compose}} down

# Stop the self-host bundle AND delete its volumes (full wipe).
self-host-wipe:
    {{_self_host_compose}} down -v

# Show the status of every self-host service.
self-host-ps:
    {{_self_host_compose}} ps

# ----- Documentation site (mkdocs Material, slice 058) -----
#
# The user-facing docs live at docs-site/. We invoke mkdocs in isolation
# via `uv tool run --with-requirements` so it never pollutes the
# monorepo's uv workspace. Dependency pins are in docs-site/requirements.txt.

_docs_uv := "uv tool run --with-requirements docs-site/requirements.txt --with mkdocs-material"

# Serve the docs site locally with live reload at http://127.0.0.1:8000/.
docs-serve:
    {{_docs_uv}} --from mkdocs mkdocs serve --config-file docs-site/mkdocs.yml

# Strict build — fails on broken links, missing nav entries, dead pages.
# .github/workflows/docs-publish.yml runs this same recipe on every PR.
docs-build:
    {{_docs_uv}} --from mkdocs mkdocs build --strict --config-file docs-site/mkdocs.yml

# ----- README screenshots (slice 057 + slice 132) -----
#
# Refreshes the eight PNG screenshots embedded in README.md from the
# actually-running app. This is an on-demand recipe — CI does NOT block
# on screenshot freshness (anti-criterion P0-A4 from slice 057,
# preserved by slice 132). Run it when the captured views drift visibly
# from the merged frontend, or after the platform version baseline
# bumps (e.g. v1.10.0+).
#
# Slice 132 changes:
#   * Static PNG only — the animated flow GIF was dropped (slice 132
#     scope: static PNG only; the previous 1.8 MB flow-create-control.gif
#     blew through slice 132's 2 MB total-README image budget).
#   * Safety gate — ATLAS_DEMO_SEED=1 is exported into the script's
#     env so the capture-script's AC-2 safety gate sees the operator
#     affirmation. The script will REFUSE to run if this variable is
#     absent or the upstream HTTP target is not loopback / private.
#   * Per-image budget gate — after capture + pngquant, a check
#     enforces the 200 KB / page · 350 KB hero · 2 MB total budget.
#
# Prerequisites (one-time):
#   - `just build-frontend` succeeds (Next.js builds without error)
#   - `npx playwright install chromium` (Playwright browser binaries)
#   - `pngquant` on PATH (Homebrew: `brew install pngquant`) — REQUIRED,
#     was optional in slice 057, promoted to required here because the
#     2 MB total budget makes compression non-negotiable.
#
# What it does:
#   1. Builds the web/ workspace (`npm run build` in web/) — produces
#      the production-mode bundle that the captures render against.
#   2. Copies static assets into the standalone bundle directory so
#      the Next 16 standalone server can find them.
#   3. Bundles the capture script via esbuild.
#   4. Runs the capture (boots production Next server + stub platform
#      on :3300/:8787, writes 8 PNGs to docs/images/).
#   5. pngquant compresses the PNGs in place (lossy palette
#      quantization) to meet the 200 KB / 350 KB / 2 MB budget.
#   6. Asserts the budget; exits non-zero with per-file diagnostic
#      on violation.
#
# Determinism: the stub server replays static JSON fixtures from
# `fixtures/readme-demo/**`, so every run produces the same captured
# pixels modulo font rasterization. Fixture content is neutral — no
# maintainer references, no real tenant data (anti-criterion P0-A2
# from slice 057, P0-A1/A3 from slice 132).
refresh-screenshots:
    @echo "[1/5] Building web/ (production mode — standalone output)…"
    cd web && npm run build
    @echo "[2/5] Copying static assets into the standalone bundle…"
    cp -R web/.next/static web/.next/standalone/web/.next/static
    @echo "[3/5] Bundling capture script via esbuild…"
    ./node_modules/.bin/esbuild \
        web/scripts/capture-readme-screenshots.ts \
        --bundle \
        --platform=node \
        --target=node20 \
        --external:playwright \
        --external:@playwright/test \
        --outfile=web/scripts/.capture-readme-screenshots.bundled.js
    @echo "[4/5] Running capture (boots production Next server + stub platform)…"
    cd web && ATLAS_DEMO_SEED=1 node scripts/.capture-readme-screenshots.bundled.js
    @echo "[5/5] Compressing PNGs via pngquant (REQUIRED for slice 132 budget)…"
    if ! command -v pngquant >/dev/null 2>&1; then \
        echo "pngquant not on PATH — install via 'brew install pngquant'"; \
        exit 1; \
    fi
    find docs/images -name '*.png' -exec pngquant --quality=60-85 --speed=1 --force --ext .png {} \;
    @echo "Refresh complete. Per-image sizes (slice 132 budget: page≤200K, hero≤350K, total≤2M):"
    @du -k docs/images/*.png 2>/dev/null | awk '{print "    " $1 "K  " $2}'
    @total=$(du -k docs/images/*.png 2>/dev/null | awk '{s+=$1} END {print s}'); \
        echo "  TOTAL: ${total}K"; \
        if [ "$total" -gt 2048 ]; then \
            echo "  BUDGET VIOLATION: total ${total}K exceeds 2048K (2 MB) cap"; \
            exit 1; \
        fi

# ----- Onboarding walkthroughs (slice 070) -----
#
# Regenerates the five executable onboarding walkthroughs under
# docs/walkthroughs/ from a fresh slice-037 docker-compose self-host
# bundle. Like refresh-screenshots, this is on-demand only — CI does
# NOT block on walkthrough freshness (anti-criterion P0-A2 / AC-9). Run
# it when the underlying surface materially drifts.
#
# Walkthrough vs slice 027: the walkthroughs this recipe generates are
# PAI Walkthrough skill documents (`uvx showboat` driven). They are
# UNRELATED to slice 027's `internal/audit/walkthrough` package — that
# one is auditor evidence capture against controls. See each
# walkthrough doc's header for the full disambiguation.
#
# Prerequisites (one-time):
#   - `uvx` on PATH (Homebrew: `brew install uv`). Showboat installs
#     via `uvx showboat` at first use.
#   - `just self-host-up` succeeds. The recipe assumes a running stack
#     at the canonical ports (Postgres on 5432, atlas-server on 8080).
#     For the dev fast-path the recipe can also be pointed at any
#     migrated Postgres via the PG_CONTAINER env var (defaults to the
#     self-host bundle's postgres container).
#
# What it does:
#   1. Verifies the local stack is reachable via `just self-host-ps`.
#   2. Applies `fixtures/walkthroughs/00-seed.sql` (base seed) then each
#      per-walkthrough SQL in the order the walkthroughs run them.
#   3. Replays each walkthrough's `uvx showboat init/note/exec` sequence
#      (the canonical pattern is captured in each .md file; the recipe
#      is the operator's re-execution harness).
#   4. Rewrites the docs-site/docs/walkthroughs/ copies' relative paths
#      to GitHub URLs so `mkdocs build --strict` passes.
#   5. Runs `just docs-build` to confirm the walkthroughs render.
#
# Determinism: the fixtures are static SQL with deterministic UUIDs, so
# every run produces byte-identical output (modulo the showboat
# timestamp + UUID header per file). A large diff on the output blocks
# is a real drift signal — the underlying surface changed and the
# walkthrough needs review.
PG_CONTAINER := env_var_or_default("PG_CONTAINER", "security-atlas-pg-030")

walkthroughs-refresh:
    @echo "[1/4] Verifying local Postgres reachable via docker exec…"
    docker exec {{PG_CONTAINER}} pg_isready -U postgres > /dev/null \
        || (echo "Postgres container {{PG_CONTAINER}} not reachable. Run 'just self-host-up' or set PG_CONTAINER." && exit 1)
    @echo "[2/4] Applying fixtures…"
    @for f in fixtures/walkthroughs/00-seed.sql \
              fixtures/walkthroughs/rls-isolation.sql \
              fixtures/walkthroughs/schema-registry.sql \
              fixtures/walkthroughs/audit-period.sql \
              fixtures/walkthroughs/evaluation-pipeline.sql \
              fixtures/walkthroughs/oscal-export.sql; do \
        docker cp "$f" {{PG_CONTAINER}}:/tmp/$(basename $f); \
        docker exec {{PG_CONTAINER}} psql -U postgres -d security_atlas -v ON_ERROR_STOP=1 -f /tmp/$(basename $f); \
    done
    @echo "[3/4] Walkthrough re-capture is a manual operator workflow."
    @echo "      For each docs/walkthroughs/*.md file, replay its bash blocks"
    @echo "      via the canonical showboat shape:"
    @echo "        uvx showboat init <file> '<title>'"
    @echo "        uvx showboat note <file> '<prose>'"
    @echo "        uvx showboat exec <file> bash '<cmd>'"
    @echo "      The fixtures in step 2 establish the data preconditions."
    @echo "      See CONTRIBUTING.md 'Refreshing walkthroughs' for the full workflow."
    @echo "[4/4] Sync docs-site/docs/walkthroughs/ from docs/walkthroughs/…"
    @cp docs/walkthroughs/*.md docs-site/docs/walkthroughs/
    @for f in docs-site/docs/walkthroughs/audit-period-freezing.md \
              docs-site/docs/walkthroughs/evaluation-pipeline.md \
              docs-site/docs/walkthroughs/oscal-ssp-export.md \
              docs-site/docs/walkthroughs/rls-tenant-isolation.md \
              docs-site/docs/walkthroughs/schema-registry-seed-and-validate.md; do \
        sed -i.bak -E 's|\(\.\./\.\./([^)]+)\)|(https://github.com/mgoodric/security-atlas/blob/main/\1)|g; s|\(\.\./issues/([^)]+)\)|(https://github.com/mgoodric/security-atlas/blob/main/docs/issues/\1)|g; s|\(\.\./adr/([^)]+)\)|(https://github.com/mgoodric/security-atlas/blob/main/docs/adr/\1)|g' "$f"; \
        rm -f "$f.bak"; \
    done
    @echo "Refresh complete. Verify via 'just docs-build'."
