# Self-hosting security-atlas

This guide covers the most common self-host path: one Docker host running the platform, Postgres, and an artifact store, with optional Watchtower-driven auto-update from GHCR on every tagged release.

The target is the same primary persona as the platform itself — the solo security leader at a 50–150-person security-product startup. The deployment should fit on one mid-size VM (4 vCPU, 16 GB RAM, 200 GB SSD), survive a reboot, and require no consulting hours.

---

## Prerequisites

- A Docker host with Docker Engine 24+ and `docker compose` plugin
- Outbound HTTPS to `ghcr.io` (for image pulls) and to any cloud provider whose APIs you connect (AWS, GitHub, etc.)
- A DNS name pointing at the host if you intend to expose the UI publicly

### Required and optional services

Only Postgres is required. The `atlas` server starts and serves without
every other backing service; each one it lacks switches a feature off
rather than stopping the boot. The full bundle below runs Postgres, NATS,
MinIO and the OSCAL bridge for you. A pilot on the slim server-only bundle can start with
Postgres alone.

| Service                                      | Needed?                | Turned on by                                    | Without it                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                 |
| -------------------------------------------- | ---------------------- | ----------------------------------------------- | ------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------ |
| Postgres 16+                                 | **Required**           | `DATABASE_URL` (+ `DATABASE_URL_APP`)           | Not a supported deployment. Every tenant-scoped store, the evidence ledger and authentication live here.                                                                                                                                                                                                                                                                                                                                                                                                                                   |
| NATS JetStream                               | Optional (recommended) | `NATS_URL`                                      | Evidence push writes straight to the ledger in-process, with no durable buffer to absorb bursts or replay from. The on-ingest reactions are off: control re-evaluation, freshness/drift refresh, residual-risk recompute, and HRIS joiner/leaver checklists. The hourly evaluation recompute and the daily freshness/drift tick still run, so dashboards lag by up to an hour. If `NATS_URL` is set but unreachable, `atlas` exits at boot.                                                                                                |
| S3-compatible artifact store (MinIO, B2, S3) | Optional               | `ARTIFACTS_BUCKET` (+ `ARTIFACTS_S3_ENDPOINT`)  | File uploads are unavailable: `POST /v1/artifacts:upload` and `GET /v1/artifacts/{id}` are not mounted, attestation files cannot be attached (the attestation itself still records), and walkthrough attachments answer `503 artifact store not configured`. Inline evidence payloads over 1 MiB are rejected either way. If `ARTIFACTS_BUCKET` is set but the bucket is unreachable, `atlas` exits at boot. Set `ARTIFACTS_S3_PUBLIC_ENDPOINT` to the MinIO address browsers reach, or download links point at the internal `minio:9000`. |
| S3-compatible backup bucket                  | Optional               | `ATLAS_BACKUP_TARGET=s3`                        | Backups go to the local volume (the default). See [Backups](#backups).                                                                                                                                                                                                                                                                                                                                                                                                                                                                     |
| OSCAL bridge (`oscal-bridge`)                | Optional               | `OSCAL_BRIDGE_ADDR` (set by the compose bundle) | OSCAL export is disabled: the route is not mounted when the address is unset, and returns 502 while the bridge is down. Everything else keeps working.                                                                                                                                                                                                                                                                                                                                                                                     |
| OTLP collector                               | Optional               | `OTEL_EXPORTER_OTLP_ENDPOINT`                   | Traces and metrics are not exported (no-op SDK). See [Monitoring](#monitoring).                                                                                                                                                                                                                                                                                                                                                                                                                                                            |

For an artifact store, **MinIO** on the same host is the simplest option;
**Backblaze B2 / Wasabi / AWS S3** are managed and cheap if your evidence
volume is modest.

---

## Quick start — the full self-host bundle (recommended)

The `deploy/docker/docker-compose.yml` bundle brings up the **whole
platform** on one host — Postgres, NATS JetStream, MinIO, the `atlas`
server, and the Next.js frontend — and seeds it on first boot
(migrations, default tenant/scope/user, the SCF catalog, and the 65 stock
control bundles). It is the bundle behind the "installable + first
evidence in 4 hours" acceptance criterion; the end-to-end walkthrough
lives in the [Getting started guide](../docs-site/docs/getting-started.md).

```sh
# 1. Clone the repo (the bundle bind-mounts migrations/ + controls/ from it).
git clone https://github.com/mgoodric/security-atlas.git
cd security-atlas

# 2. Create your env file from the template and edit every CHANGE_ME value.
cp deploy/docker/.env.example deploy/docker/.env
${EDITOR:-vi} deploy/docker/.env
#    Generate strong values:  openssl rand -hex 32

# 3. Bring the whole stack up (builds images on first run).
just self-host-up
#    or, without `just`:
#    docker compose -f deploy/docker/docker-compose.yml \
#      --env-file deploy/docker/.env up -d --build

# 4. Watch the one-shot bootstrap finish (migrations + seed + SCF + controls).
just self-host-logs            # Ctrl-C once you see "bootstrap complete"

# 5. Confirm the platform is alive.
curl -fsS http://localhost:8080/health        # {"status":"ok","db":"ok"}

# 6. Open the UI and sign in with ATLAS_DEFAULT_USER_EMAIL / _PASSWORD.
open http://localhost:3000
```

Services in the bundle (`docker compose ps` / `just self-host-ps`):

| Service           | Role                                                                                                                  |
| ----------------- | --------------------------------------------------------------------------------------------------------------------- |
| `postgres`        | Postgres 16 — primary store (`pg-data` volume)                                                                        |
| `nats`            | NATS JetStream — evidence-ingest buffer (`nats-data` volume)                                                          |
| `minio`           | S3-compatible artifact store (`minio-data` volume)                                                                    |
| `minio-mc`        | one-shot — creates the artifacts bucket, then exits                                                                   |
| `atlas-migrate`   | **always-run** one-shot — applies pending migrations on every bring-up, idempotent + fail-closed, exits 0 (slice 473) |
| `atlas-bootstrap` | first-boot one-shot — seed + SCF import + control upload, exits                                                       |
| `atlas`           | platform server — gRPC `:50051`, HTTP `:8080` (`/health`)                                                             |
| `oscal-bridge`    | builds OSCAL audit exports — no host port, reachable only inside the compose network                                  |
| `web`             | Next.js frontend — `:3000`                                                                                            |

`just` recipes for the bundle: `self-host-up`, `self-host-down`
(keeps data), `self-host-wipe` (`down -v` — deletes volumes),
`self-host-logs`, `self-host-ps`, `self-host-build`, `self-host-config`
(validates the compose file without starting anything).

### When a subsystem fails, `atlas` exits

The `atlas` process runs several subsystems side by side. If one that serves
requests or keeps control state current fails, the process stops and exits 1
with every collected error on stderr, so a supervisor restarts it. Those
subsystems are the gRPC and HTTP servers, the NATS evidence consumer, the
event subscribers (evaluation, freshness/drift, risk residual, personnel
security) and the evaluation, freshness/drift, metrics and staleness
schedulers. A port that will not bind is the usual cause. Before #2781 the
process kept running without the failed subsystem, and `/health` still
answered.

The notification and housekeeping loops do not stop the process: the
exception expirer, the decision and personnel overdue notifiers, the
security-awareness roster sync, the control-import sweeper, the exception
Idempotency-Key sweeper and the digest scheduler. Each logs a failed sweep and tries again on its next tick.

Run `atlas` under something that restarts it. The compose bundles set
`restart: unless-stopped` on the `atlas` service. A bare-binary deploy needs
the equivalent, such as systemd `Restart=on-failure`. Decisions:
[`docs/audit-log/2781-fatal-subsystems-decisions.md`](audit-log/2781-fatal-subsystems-decisions.md).

On SIGTERM, or when a subsystem fails, the gRPC and HTTP servers each get
5 seconds to drain in-flight requests and streams. Past that, gRPC closes
the connections that are still open and HTTP returns with its handlers
still running, so a stuck stream cannot keep the process from exiting
(#2805). A supervisor's stop timeout should allow at least that long;
Docker's default of 10 seconds does.

### Manual smoke test

CI validates that `docker-compose.yml` parses (`just self-host-config`);
it does not run a full stack bring-up (the MinIO / NATS service-container
startup is too flaky for a fast CI gate). To smoke-test the bundle
yourself on a host with Docker:

```sh
cp deploy/docker/.env.example deploy/docker/.env   # edit the CHANGE_ME values
just self-host-up
# wait for the bootstrap one-shot to exit 0:
docker compose -f deploy/docker/docker-compose.yml ps atlas-bootstrap
curl -fsS http://localhost:8080/health             # expect HTTP 200
curl -fsS http://localhost:3000 -o /dev/null -w '%{http_code}\n'   # expect 200
just self-host-wipe                                # tear down + delete volumes
```

### Signing in from a script

`POST /auth/local/login` takes a JSON body of `email`, `password` and, on a
multi-tenant install only, `tenant_id`. It answers with the session cookie and, when the in-app
authorization server is configured, an `atlas_jwt` in `token`:

```sh
curl -fsS -X POST http://localhost:8080/auth/local/login \
  -H 'Content-Type: application/json' \
  -d '{"email":"admin@example.com","password":"..."}'
```

- **One tenant (the self-host default):** `tenant_id` may be omitted; the
  login uses the install's only tenant.
- **Several tenants:** `tenant_id` is required. Without it the endpoint
  answers `400 {"error":"tenant_id is required"}`. The tenant ids are on
  `GET /v1/admin/tenants`.
- The all-zeros tenant id is never accepted. Wrong passwords and unknown
  emails both answer `401 invalid credentials`.

### Signing the CLI in

`atlas-cli login` prints a link to the web app's approval page. The link is
`http://localhost:3000/...` by default; set `ATLAS_PUBLIC_BASE_URL` in `.env`
when you browse from another machine or through a TLS proxy. See the
[CLI guide](../docs-site/docs/cli.md#login) for how to get the client ID.

### Bootstrap credential — rotate it

`ATLAS_BOOTSTRAP_TOKEN` is a pre-shared admin API key with no expiry. The
atlas server registers it from its environment at every start, and the CLI
and SDKs present it on the gRPC port. It is a convenience credential for
first boot: once you have issued your own API keys, replace it or turn it
off. `credentials revoke` and `credentials rotate` are not enough, because
the next start registers the configured value again.

Set a new value (`openssl rand -hex 32`), or `none` to turn it off, then
restart every replica. Releases up to 2.1.0 take "none" as a real token, so
upgrade before you set it, and set a random value before any rollback.

- **docker-compose:** edit `deploy/docker/.env`, then
  `docker compose -f deploy/docker/docker-compose.yml up -d`.
  `docker compose restart` does not re-read `.env`.
- **Helm, inline Secret:** `helm upgrade` with `secrets.bootstrapToken` set.
  Leaving it unset keeps the current value.
- **Helm, your own Secret:** edit the Secret, then
  `kubectl rollout restart deployment/security-atlas-atlas`.
- **Native:** change the variable and restart the server.

Then, under Admin > API keys, revoke any key you do not recognise: keys
issued with the old token outlive it. With the token off,
`--reset-bootstrap` needs another admin API key or a super_admin JWT.

### Bring your own SCF release

By default the bootstrap seeds two things you may not want in a real
deployment:

- **`migrations/fixtures/scf-sample.json`** — a small SCF sample, enough
  for the bundled SOC 2 crosswalk and the stock controls, not the full
  ~1,400-anchor catalog.
- **`controls/soc2/`** — the 65 stock control bundles.

Variables in `deploy/docker/.env` override them. The paths are
**inside the bootstrap container**, where your clone is mounted
read-only at `/repo`, so a file at `<clone>/local/scf.xlsx` is
`/repo/local/scf.xlsx`.

| Variable       | Default                                     | Set it to                                                                    |
| -------------- | ------------------------------------------- | ---------------------------------------------------------------------------- |
| `SCF_CATALOG`  | `/repo/migrations/fixtures/scf-sample.json` | your SCF release: the published `.xlsx` workbook, or a JSON catalog (below)  |
| `CONTROLS_DIR` | `/repo/controls/soc2`                       | your own control bundles, or an empty or non-existent directory to seed none |

A third variable, `SOC2_CROSSWALK`, picks the SOC 2 crosswalk (below).

The importer reads SCF's published Excel workbook
(`secure-controls-framework-scf-<release>.xlsx`) directly; there is no
conversion step. It takes either format, chosen by the file extension
(`.xlsx`, case-insensitive; anything else is read as JSON):

- **The published `.xlsx` workbook (recommended).** The importer reads
  the `SCF <release>` sheet and its `SCF #`, `SCF Control` and
  `Secure Controls Framework (SCF) Control Description` columns
  (`internal/api/scfimport/workbook.go`). **The release label comes from
  that sheet's name**: a sheet named `SCF 2026.3` imports as
  `release_version=2026.3`. The family is the prefix of the `SCF #`
  (`IAC` for `IAC-37`). The workbook carries no release date, so the
  release's `effective_from` stays empty. If the workbook has several
  `SCF <release>` sheets, the first in sheet order is read. The bootstrap
  imports `SCF_CATALOG` with no flags, on every boot, so a workbook used
  as `SCF_CATALOG` must name its release in that sheet name (otherwise it
  is refused), or you use a JSON catalog. To override the label or set a
  date (`YYYY-MM-DD`) for a manual import, run `atlas-cli catalog
import-scf` yourself with `--release-version` / `--release-date`, which
  apply to `.xlsx` only. The
  workbook's `Legacy SCF #` column is **not** read, so anchors imported
  this way carry no `legacy_scf_id`.
- **A JSON catalog.** The older shape, still accepted; the bundled sample
  is one. Use it when you need `legacy_scf_id`, or want to set the
  release label and date in the file. The contract is
  `internal/api/scfimport/catalog.go`; `scf_id`, `family` and `title` are
  required per control:

```json
{
  "schema_version": "1.0",
  "release_version": "2025.4",
  "release_date": "2025-12-01",
  "controls": [
    {
      "scf_id": "IAC-37",
      "family": "IAC",
      "title": "Multi-Factor Authentication (MFA)",
      "description": "Mechanisms exist to ...",
      "legacy_scf_id": "IAC-06"
    }
  ]
}
```

`legacy_scf_id` is optional and JSON-only: the control's code in the
previous SCF release, as the workbook's `Legacy SCF #` column gives it.
Leave it out when the control is new or you don't have it. Anchors store it, and the
anchor API returns it (`GET /v1/anchors`, `GET /v1/anchors/{id}`). An
imported release is frozen, with one exception: re-importing the same
`release_version` with `legacy_scf_id` filled in sets it on anchors stored
without one. A re-import that gives a different value from the stored one
is refused.

**`SOC2_CROSSWALK`** (#3125). The bundled SOC 2 crosswalk is
agent-drafted (`community_draft`) and claims `soc2:2017`. If you want a
different one (say, the SCF Council's own mappings for your release), say
so before the first boot: the bootstrap would otherwise import the bundled
edges first, and a later import does not take them back (below).

- Unset or empty: the bundled file, as before.
- A path (inside the container, like the others): that file is imported
  instead, and the bundled one is not.
- `none`: no SOC 2 crosswalk is imported, so no `soc2` framework row exists
  until you import one yourself with `atlas-cli catalog import-crosswalk`.
  The stock SOC 2 controls then map to no framework requirements. The
  bootstrap's "other bundled crosswalks are not imported" hint repeats on
  every boot in this mode, because it prints whenever no `soc2` row exists.

A BYO `SCF_CATALOG` does not change this default: the bundled crosswalk
is still imported, so the choice stays explicit (decision:
`docs/audit-log/3125-soc2-crosswalk-switch-decisions.md`). A missing file
named by `SOC2_CROSSWALK` stops the bootstrap with an error. So does a file
whose framework slug is `scf`, which is reserved (#3333; the check ignores
case and surrounding spaces, so `SCF` counts), including one that imported
before the upgrade: the later bootstrap steps (crosswalk converge,
control upload) are skipped until you give the file its own `framework_slug`
(`soc2` if it is your SOC 2 crosswalk) or unset the variable, and run the
bootstrap again. If it imported before, see
[The `scf` slug is reserved](operator/scf-crosswalk-import.md#the-scf-slug-is-reserved).
Whatever you
choose, the bootstrap never re-imports the bundled SOC 2 file over it on a
later boot, as long as `SOC2_CROSSWALK` stays set.

Changing it after the first boot doesn't take back what earlier boots
imported. An import retires only the edges its own file wrote, matched by
file name (#1971). So a differently named file updates the `soc2` edges it
shares with the earlier file (unless its `source_attribution` ranks lower
than the stored edge's; those edges are skipped) and adds its own, and the
earlier file's other edges stay. A file named `soc2-tsc-2017.yaml` counts as the bundled one.
A different `version:` creates a new framework version and demotes the old
one to legacy.

Then, **before the first `just self-host-up`**:

```bash
# 1. Put the workbook somewhere in the clone (don't commit it; check the
#    SCF license terms before redistributing it).
mkdir -p local && cp ~/Downloads/secure-controls-framework-scf-2025-4.xlsx local/scf.xlsx

# 2. Point the bootstrap at it, and seed no stock controls.
cat >> deploy/docker/.env <<'EOF'
SCF_CATALOG=/repo/local/scf.xlsx
CONTROLS_DIR=/repo/local/no-controls
EOF

# 3. Bring the stack up as usual, and check the import line in the logs.
just self-host-up
docker compose -f deploy/docker/docker-compose.yml logs atlas-bootstrap \
  | grep -E 'release_version=|uploaded [0-9]+, skipped|seeding none'
#   release_version=2025.4 framework_version_id=... new_version=true status=current
#   release_version=test-2026.3 framework_version_id=... new_version=true status=legacy
#   [bootstrap] no control bundles under /repo/local/no-controls; seeding none
#   release_version=2025.4 framework_version_id=... new_version=false status=current
```

**When the sample loads (#3126).** With your own `SCF_CATALOG`, the bootstrap
loads `test-2026.3` only if something it seeds pins to it:

- stock controls: `CONTROLS_DIR` holds at least one `*/control.yaml`; or
- the bundled SOC 2 crosswalk: `SOC2_CROSSWALK` is unset or empty; or
- your own `SOC2_CROSSWALK` file, if `atlas-cli catalog crosswalk-release
<file>` exits 0 and prints exactly `test-2026.3`. That command loads the
  file with the same loader `import-crosswalk` uses, so a file the loader
  rejects, or reads differently than it looks (an unterminated or mismatched
  quote, a duplicate key, trailing text after the value, a value continued
  onto the next line), does not count. A `.xlsx` workbook counts when its
  `SCF <release>` sheet names `test-2026.3`. Run the command yourself to see
  what the bootstrap sees. An image built before this command existed prints
  its help text and exits 0; that is not exactly the release, so the
  bootstrap skips the sample (rebuild the image to pick the command up).

`SOC2_CROSSWALK=none`, and a file that declares your release, do not count.
When neither applies, the bootstrap logs `not loading the bundled SCF sample`
and your release is the only SCF release. The example above seeds no controls
but keeps the default crosswalk, so it still loads the sample; add
`SOC2_CROSSWALK=none` to `.env` as well to skip it. When the gate cannot
tell, it skips: a sample loaded in error is permanent (only SQL removes it),
while one skipped in error fails loudly and is a one-command fix, below.
Decide before the first boot.

The bootstrap does not seed the stock policies (you run
`atlas-cli policy seed-stock` yourself), so they do not trigger the load. The
stock policies, and the bundled crosswalks the bootstrap prints commands for,
declare `test-2026.3`, and a declared release that is not loaded is refused.
On an install that skipped the sample, load it first, as legacy, from the
repo root:

```bash
docker compose -f deploy/docker/docker-compose.yml run --rm --entrypoint atlas-cli \
  atlas-bootstrap catalog import-scf --keep-current /repo/migrations/fixtures/scf-sample.json
```

Then run `seed-stock` or the `import-crosswalk` command again, and restart the
bootstrap so it re-binds any new crosswalk edges onto your release. Without
`--keep-current` the sample would become the current release. When the
sample is not loaded the bootstrap prints this command beside the
`import-crosswalk` hints.

What the bootstrap does with your release (#3061):

1. It imports your catalog. Your release is the current SCF release.
2. When something pins to it (above), it also loads the bundled sample,
   `test-2026.3`, with `atlas-cli catalog import-scf --keep-current`. That flag loads a new
   release as **legacy** and leaves the current one alone, so your release
   stays current. The stock controls, the bundled crosswalks and the stock
   policies all declare `scf_release: test-2026.3`, and a declared release
   resolves whether it is current or legacy.
3. It imports the SOC 2 crosswalk and uploads the stock controls. Both
   bind in `test-2026.3`.
4. It imports your catalog again. That import is a no-op, but it runs the
   re-bind and the crosswalk-edge carry that follow every SCF import.
   Each stock control and each SOC 2 edge whose SCF code has the same
   title in your release moves onto your release's anchor. Every sample
   title is the SCF 2026.3 title, so on a 2026.3 release everything moves.
   On another release, only an exact code and title match moves. A stock
   control whose code is missing or whose title differs, even by wording
   alone, stays on its `test-2026.3` anchor and is listed at
   `GET /v1/controls/needs-reanchoring`. (A later import of a newer SCF
   release does move a stock control whose title alone changed; moves off
   the sample do not.) Such an edge waits in the crosswalk-edge remap
   queue for a super-admin.

Every later boot repeats these steps, and each one is a no-op. The final
re-import runs whenever `test-2026.3` is in the database, whether or not this
boot loaded it.

Things to know:

- **A loaded sample stays loaded.** `GET /v1/frameworks?include=versions` lists
  `test-2026.3` as a legacy SCF release beside yours. Default coverage reads
  the current release, so the sample's anchors don't count toward it.
- **`--keep-current` is one-way.** A release loaded with it stays legacy:
  re-importing it is a no-op that never promotes it, and only SQL can.
  Use the flag only for a release that must stay legacy, as the bootstrap
  does for the sample. Load your own release without it.
- **Re-import your catalog after adding a crosswalk by hand.** The other
  bundled crosswalks (the `import-crosswalk` commands the bootstrap
  prints) also bind in `test-2026.3`. After importing one, import your
  catalog again so its edges move onto your release, with the path the
  container sees:
  `docker compose -f deploy/docker/docker-compose.yml run --rm --entrypoint atlas-cli atlas-bootstrap catalog import-scf /repo/local/scf.xlsx`.
  The next boot does the same.
- **Stock policies link through your release, by code and title.**
  `atlas-cli policy seed-stock` resolves the policies' declared release
  (`test-2026.3`). After step 4 the stock controls are on your release,
  so a code with no control in `test-2026.3` links the control bound to
  your release's anchor with the same code and the same title, and the
  seed prints a `warning:` line naming your release. A code whose title
  differs in your release stays unlinked, with a `warning:` line naming
  it. Link those by hand once you have reviewed them.
- **Set these before first boot.** Control upload and SCF import both
  upsert; neither deletes. Changing `CONTROLS_DIR` after the stock
  controls are uploaded does not remove them.
- **A newer release later is a re-run.** Update `SCF_CATALOG` and run
  `docker compose -f deploy/docker/docker-compose.yml run --rm atlas-bootstrap`.
  A new `release_version` becomes the current SCF version; the previous
  one is kept as `legacy` for audit replay.
- These variables apply to `deploy/docker/docker-compose.yml`. The
  edge compose file runs a published image with its own copy of the
  repo and no bind mount, so it does not take them.

---

### Removing a stray framework

A workbook import without the right `--framework-slug` commits a parallel
framework beside the bundled one, and prints a warning naming it (#3132).
Re-import onto the right slug, then remove the stray with
`atlas-cli catalog delete-framework <slug>` (#3147). It needs the
`atlas_migrate` DSN (`--dsn` or `DATABASE_URL`). With no `--confirm-digest` it
is a dry run that prints every table and row count it would remove, and a
digest of them; a delete restates that digest. The digest is the row total
plus a hash of each table's count, so a plan whose rows moved between tables
since the dry run is refused even when the total is unchanged:

```bash
atlas-cli catalog delete-framework general-aicpa-tsc-2017                                         # dry run: lists tables and rows, prints the digest
atlas-cli catalog delete-framework general-aicpa-tsc-2017 --confirm-digest 123-0123456789ab       # removes exactly that, in one transaction
```

What goes with the framework is read from the database's foreign keys at run
time, not from a fixed list: its versions, requirements, crosswalk edges and
their tier and remap history, its promote and revert history, and any tenant
row that cascades from them. Each deleted row is counted, the rows are locked
for the transaction so a concurrent write cannot add a referencer
mid-delete, and a committed delete leaves a `tenant_data_purges` row
(`kind = framework_delete`) with the tenant rows per table and the tenants
they belonged to (`tenant_purged`), the catalog rows (`catalog_purged`), and
the rows that were only changed (`nulled`). Rows outside the framework that
merely point at it are set to NULL and listed: `frameworks.latest_version_id`
is catalog data, but a tenant's `framework_scopes.superseded_by` is a tenant
row that is changed, so it is counted as tenant data and needs
`--delete-tenant-data` like a deleted one. A lock another transaction holds
for more than 5 seconds stops the command with a "busy, retry" error and
changes nothing; run it again.

It refuses, and changes nothing, when (one run names every reason that
applies):

- the slug is `scf`, or any version of the framework owns SCF anchors (checked
  again on the locked plan, in case one was added after the first check);
- a tenant has rows in an append-only or delete-guarded table that cascades
  from it (an audit period, a posture target, an overlay remap proposal), or
  that would only have a reference to it cleared. No flag overrides this;
  retire those first;
- a tenant has an active overlay edge on one of the framework's
  requirements. The dry run lists it as a blocker, before any write, and no
  flag overrides it; retire the edge first (an active edge is a live mapping,
  and the #2240 guard refuses the delete under it);
- a tenant has rows in a deletable table that cascades from it (its own
  versions and requirements under the framework, framework
  scopes and their applicability, CSF ratings, profiles and selections,
  retired overlay edges, import batches and their rows, rejected rows and
  candidates, decision scope predicates). An import batch that points at the
  stray only through `scf_framework_version_id` is deleted with consent too.
  The refusal names each count; pass `--delete-tenant-data` to remove them
  with the framework;
- `--confirm-digest` is not the digest the dry run printed.

Do not `DELETE FROM frameworks` by hand.

An import never edits a stored version's lifecycle either: re-importing a
version keeps its status (a `legacy` version stays legacy) and keeps its
release date when the import carries none. A malformed `--release-date` (not
`YYYY-MM-DD`) is refused. An import cannot add a requirement titled with only
its code (`--allow-code-titles`) to a version that already exists; import into
a new `--framework-version` or supply `--titles`.

## One organisation by default

A fresh install is a **single-tenant install**: one tenant, the bootstrap
tenant (`ATLAS_BOOTSTRAP_TENANT`), which the UI calls your organisation. No
sign-in form, CLI command, OAuth client or doc step asks you for a tenant ID;
each resolves to that tenant on its own. Row-level security still isolates
the tenant at the database layer
([ADR 0023](adr/0023-single-tenant-experience-by-default.md)).

**OAuth clients are bound to a tenant.** A `client_credentials` client's
tokens act in the tenant it is bound to, and its writes land there.
`bootstrap.sh` issues its upload client bound to your organisation, and
`atlas-cli oauth issue-client <name>` does the same by default. A token from
an unbound client can read but every write is refused with
`403 tenant_unbound`. Upgrading binds existing clients for you on a
single-tenant install. On a multi-tenant install, bind each one:

```sh
DATABASE_URL=postgres://atlas_migrate:...@localhost:5432/atlas \
  atlas-cli oauth bind-client <client_id> --tenant <tenant id>
```

**Multi-tenant is an opt-in, and one-way.** A second tenant can be created
only by a super-admin, and only while `ATLAS_ALLOW_MULTI_TENANT=true` is set
on the `atlas` service (in `deploy/docker/.env` for the compose bundle). Once
a second tenant exists the tenant chrome appears, sign-in and the CLI ask
which tenant you mean, and there is no supported path back to one tenant
(tenants are not merged). Existing
multi-tenant installs keep working without the setting; it gates only the
creation of tenants. See
[Tenant membership](../docs-site/docs/tenant-membership.md#opting-in-to-multi-tenant).

**Demo data respects the same line.** On a fresh single-tenant install,
`atlas-cli demo seed` loads into your organisation and `demo teardown`
removes exactly what it added. Once the organisation holds its own
evidence, risks, framework versions, controls or policies, the seed refuses, rather than mix demo and real data; a separate demo tenant
needs the multi-tenant opt-in. See
[demo seed](getting-started/demo-seed.md).

## Quick start — the Watchtower auto-update example (server-only)

The example compose file at [`deploy/watchtower/docker-compose.example.yml`](../deploy/watchtower/docker-compose.example.yml)
is a slimmer, server-only deployment (no bundled frontend / NATS / MinIO)
focused on auto-update from GHCR:

```sh
# 1. Pick a deploy dir.
mkdir -p /opt/security-atlas && cd /opt/security-atlas

# 2. Pull the example compose file (or copy it from this repo).
curl -fsSL \
  https://raw.githubusercontent.com/mgoodric/security-atlas/main/deploy/watchtower/docker-compose.example.yml \
  -o docker-compose.yml

# 3. Write the four secrets and the version into .env (keep this file; the API
#    keys depend on BEARER_HASH_KEY). Replace X.Y with the major.minor of the
#    release you install: https://github.com/mgoodric/security-atlas/releases
umask 077
for name in POSTGRES_PASSWORD ATLAS_MIGRATE_PASSWORD ATLAS_APP_PASSWORD BEARER_HASH_KEY; do
  echo "$name=$(openssl rand -hex 32)"
done > .env
echo "ATLAS_VERSION=X.Y" >> .env

# 4. Bring it up. The one-shot `atlas-roles` creates the database roles,
#    `atlas-migrate` applies the migrations, and the server starts after both.
docker compose up -d

# 5. Apply a patch release, including one Watchtower has already installed.
#    Watchtower only updates running containers, so it never runs
#    `atlas-migrate`; these two commands do. For a new minor or major version,
#    read "Moving to a new minor or major version" below first.
docker compose pull atlas atlas-roles atlas-migrate && docker compose up -d

# 6. Confirm the platform is alive.
curl -fsSL http://localhost:8080/health
```

The example compose file brings up two one-shots (`atlas-roles` and
`atlas-migrate`) and three containers:

- `security-atlas` — the platform server
- `security-atlas-postgres` — Postgres 16 (data persisted in the `atlas-pg-data` volume)
- `watchtower` — opt-in auto-updater (see below)

Backups go to the `atlas-data` volume at `/var/lib/atlas`.

### Moving to a new minor or major version

`ATLAS_VERSION` is a minor tag, so Watchtower installs that minor's patch
releases only. A new minor or major version is a deliberate step:

1. Back up the database and read the
   [upgrade guide](../docs-site/docs/upgrade.md) and the release notes.
2. Coming from 2.x, check for
   [duplicate email addresses](../docs-site/docs/upgrade.md#duplicate-email-addresses)
   while the old version still serves. Run the check with the new version
   (replace `X.Y`; the old version does not have the command):

   ```sh
   ATLAS_VERSION=X.Y docker compose run --rm --no-deps \
     --entrypoint atlas-cli atlas-migrate users duplicate-emails
   ```

   If it lists accounts, resolve them as the guide says, but leave out each
   `atlas_compose() { … }` definition and type `docker compose` where the guide
   has `atlas_compose`. Where the guide stops `atlas web`, stop only `atlas`:
   this example has no web app. This example has no bootstrap step, so skip the
   `ATLAS_DEFAULT_USER_EMAIL` paragraph. To run the list again, use the command
   above, not the guide's.

3. Set `ATLAS_VERSION` in `.env` to the new version. Then pull, stop the old
   server and start the new one. The old server must not serve while the
   migrations run:

   ```sh
   docker compose pull atlas atlas-roles atlas-migrate &&
     docker compose stop atlas &&
     docker compose up -d
   ```

4. If you changed duplicate accounts, finish with steps 4 and 5 of the guide,
   which end the changed account's access. This example has no web app, so use
   the admin API, as below, or a web app connected to this server.

#### Finishing duplicate accounts with the admin API

The example does not set `ATLAS_ISSUER_URL`, so the admin API accepts no
sign-in as shipped. Turn it on for this task with a second Compose file (if you
have a `docker-compose.override.yml`, name it with another `-f` before this
one). Once you have started these steps, always run the last block, which turns
the sign-in off again, even if an earlier step failed.

While the setting is on, the command below also publishes the port to this
machine only, so other machines cannot reach the server until the last block has
run. A reverse proxy on this host still reaches it, and a `ports:` list in your
own override file is added to this one, so in either case close that route
yourself for the duration. If something else on this host uses port 8080, use a
free port in that command and in every `localhost:8080` URL here.

```sh
cat > admin-api.yml <<'EOF'
services:
  atlas:
    environment:
      ATLAS_ISSUER_URL: http://localhost:8080
      ATLAS_KEYSTORE_PATH: /var/lib/atlas/keys
EOF
ATLAS_PORT=127.0.0.1:8080 \
  docker compose -f docker-compose.yml -f admin-api.yml up -d atlas
curl -fsS --retry 30 --retry-delay 2 --retry-all-errors http://localhost:8080/ready
```

Sign in with a password, as an administrator of the tenant who is also a super
admin if you need to grant super admin. If that administrator is the account
you renamed, `ADMIN` is its new address. The commands need `jq` and bash or
zsh. `TENANT`, `KEPT` and `CHANGED` are the tenant and user IDs from the
duplicate list, and `ROLE` is a role the kept account needs, for example
`admin` (the others are `grc_engineer`, `control_owner`, `auditor` and
`viewer`). Paste this, then type the password:

```sh
TENANT='<tenant ID>' KEPT='<user ID you kept>' CHANGED='<user ID you renamed>'
export TENANT ROLE='<role>' ADMIN='<administrator email>'
printf 'Password: '; read -rs PW; echo; export PW
```

Then step 4, giving the kept account its role (expect `[200]`):

```sh
TOKEN=$(jq -n '{tenant_id: env.TENANT, email: env.ADMIN, password: env.PW}' |
  curl -fsS -H 'Content-Type: application/json' -d @- \
    http://localhost:8080/auth/local/login | jq -r .token)
unset PW

api() {
  curl -sS -w ' [%{http_code}]\n' \
    -H @<(printf 'Authorization: Bearer %s\n' "$TOKEN") \
    -H 'Content-Type: application/json' -d "$2" "http://localhost:8080$1"
}

api /v1/admin/users/assign \
  "{\"tenant_id\":\"$TENANT\",\"user_id\":\"$KEPT\",\"roles\":[\"$ROLE\"]}"
```

For each further role the kept account needs, set `ROLE` (for example
`ROLE=grc_engineer`) and run that `api` command again.

Only if the changed account was a super admin, make the kept one a super admin
too (expect `[200]`):

```sh
api /v1/admin/super-admins "{\"user_id\":\"$KEPT\"}"
```

Then step 5, which disables the changed account and revokes its sessions and
API keys (expect `[204]`, or `[200]` if it was a super admin):

```sh
api /v1/admin/users/revoke \
  "{\"tenant_id\":\"$TENANT\",\"user_id\":\"$CHANGED\",\"remove_membership\":true}"
```

Then turn the sign-in off again. Run this block even if an earlier step failed:

```sh
unset PW TOKEN
docker compose up -d atlas && rm admin-api.yml
```

If this fails, the sign-in may still be on. Fix the error and run the block
again; `admin-api.yml` is gone when it has worked.

The signing key stays in `/var/lib/atlas/keys` on the data volume. The server
does not use it while `ATLAS_ISSUER_URL` is unset.

This works only with an account that has a password on this server. If no
administrator has one (all sign in with SSO), do steps 4 and 5 from a web app
connected to this server.

### Upgrading from an earlier copy of the example

An earlier copy of this file could not start as shipped (no `BEARER_HASH_KEY`,
no role creation, no migrate step). If you made yours run:

- The application connection is `DATABASE_URL_APP`, not `DATABASE_URL`, and it
  must log in as `atlas_app`. `DATABASE_URL` is now the `atlas_migrate`
  connection.
- Back up the database first, then check the migration ledger:
  `docker compose exec postgres psql -U postgres -d security_atlas -c 'SELECT count(*), max(filename) FROM schema_migrations'`.
  If the table is missing or empty but the database is in use, it was migrated
  by hand, and `atlas-migrate` would replay every file and fail. Record the
  applied files first (see [Recovery](#recovery)) and make sure `atlas_migrate`
  owns the tables.
- Pin the version now. An earlier copy followed `latest`, so Watchtower
  installs 3.0.0 by itself, without its migrations. If you still run 2.x, do
  this now: set `ATLAS_VERSION=2.1` in `.env`. The new file requires it; if you
  keep your own file, change its `security-atlas` image tag to `2.1`.
  Watchtower follows the tag of the running container, so the pin takes effect
  only after `docker compose up -d`.
- Take the new file, and put your existing `POSTGRES_PASSWORD` and
  `BEARER_HASH_KEY` in `.env`. A new `BEARER_HASH_KEY` invalidates every API
  key. The file also needs `ATLAS_MIGRATE_PASSWORD` and `ATLAS_APP_PASSWORD`:
  add each with its own value from `openssl rand -hex 32`. Do not rerun step 3
  of the quick start, because it overwrites `.env`.
- If Watchtower has already installed 3.0.0, do not go back to 2.1. Back up,
  set `ATLAS_VERSION=3.0` in `.env`, and before the next step stop the server,
  create the roles and run the duplicate email check:

  ```sh
  docker compose stop atlas &&
    docker compose run --rm atlas-roles &&
    docker compose run --rm --no-deps \
      --entrypoint atlas-cli atlas-migrate users duplicate-emails
  ```

  If it lists accounts, resolve them as in step 2 of
  [Moving to a new minor or major version](#moving-to-a-new-minor-or-major-version),
  and do its step 4 once the server is up.

- Run `docker compose up -d`. Watchtower does not re-read the file, so the
  rename and the pin take effect only when you do this.

---

## Watchtower (opt-in auto-update from GHCR)

security-atlas publishes a new container image to `ghcr.io/mgoodric/security-atlas` on every release tag. Watchtower can pull and restart the platform automatically when a new tag lands.

**The pattern is label-based opt-in.** Only containers carrying the label `com.centurylinklabs.watchtower.enable=true` are touched. Postgres is deliberately NOT labelled — major upgrades require manual dump+restore.

```yaml
services:
  atlas:
    image: ghcr.io/mgoodric/security-atlas:${ATLAS_VERSION:?} # a minor tag
    labels:
      com.centurylinklabs.watchtower.enable: "true"

  watchtower:
    image: containrrr/watchtower:latest
    environment:
      WATCHTOWER_LABEL_ENABLE: "true"
      WATCHTOWER_POLL_INTERVAL: "86400" # poll daily
      WATCHTOWER_CLEANUP: "true" # remove old images after upgrade
      WATCHTOWER_ROLLING_RESTART: "true" # don't take everything down at once
```

### Verifying an auto-update worked

```sh
# Capture the image SHA before.
docker inspect security-atlas | jq -r '.[0].Image'

# Wait for a release tag and the next poll cycle (≤24h with the default).

# Compare.
docker inspect security-atlas | jq -r '.[0].Image'

# Different SHA = auto-update applied. Watchtower also logs each
# restart to its own container logs:
docker logs watchtower --tail=50
```

### What to pin

| Tag pattern       | Behavior                                                 | Use when                                            |
| ----------------- | -------------------------------------------------------- | --------------------------------------------------- |
| `:latest`         | A breaking release installs itself, without migrations   | Never on a server that Watchtower updates           |
| `:1.18` (minor)   | Auto-updates within `1.18.x`, never auto-jumps to `1.19` | You want patches but explicit opt-in for new minors |
| `:1.18.0` (patch) | No auto-updates; Watchtower is effectively a no-op       | You want fully manual upgrade control               |

For production self-hosters, **pin to a minor**, and move to a new minor or
major version deliberately.

---

## Worked example — Unraid

[Unraid](https://unraid.net) is a popular self-host substrate for small teams and homelabs. The compose example above runs unchanged via the [Unraid Compose Manager plugin](https://forums.unraid.net/topic/114415-plugin-docker-compose-manager/).

```sh
# On the Unraid host:
ssh root@unraid.local

# Make a deploy dir on the array (not on /tmp).
mkdir -p /mnt/user/appdata/security-atlas
cd /mnt/user/appdata/security-atlas

# Pull the compose file.
curl -fsSL \
  https://raw.githubusercontent.com/mgoodric/security-atlas/main/deploy/watchtower/docker-compose.example.yml \
  -o docker-compose.yml

# Write .env as in step 3 of the quick start above.
nano .env

# Bring it up.
docker compose up -d
```

In the Unraid web UI:

1. **Settings → Compose Manager → Add Stack**
2. Point it at `/mnt/user/appdata/security-atlas`
3. Save — Unraid will surface the stack in the **Docker** tab and the containers' health/logs will live there alongside everything else on the host.

Watchtower polls hourly by default in Unraid examples; the 86400s (24h) interval in our compose file is more conservative and friendlier on cloud-provider rate limits if the host wakes up multiple containers at once.

---

## Database migrations across upgrades

**Migrations run automatically, on every bring-up, fail-closed (slice
473).** The bundle ships a dedicated `atlas-migrate` service that applies
any pending `migrations/sql/*.sql` not yet recorded in the
`schema_migrations` ledger — as the `atlas_migrate` role (`BYPASSRLS`, no
superuser), one transaction per file. It runs on **every** `docker
compose up`, not only first boot, and it is:

- **idempotent** — an already-current database applies nothing and exits
  0 with a `schema current — no migrations to apply` log line (no
  re-seed);
- **fail-closed** — a failing migration exits the migrate step non-zero
  with a `FATAL: migration '<filename>' failed` line, and the `atlas`
  backend (gated on `atlas-migrate` via
  `service_completed_successfully`) **does not start**. The platform
  never serves against a partially-migrated schema.

A [Watchtower](#watchtower-opt-in-auto-update-from-ghcr) auto-update does not
run this step. Watchtower only updates running containers unless
`WATCHTOWER_INCLUDE_STOPPED` is set
([its arguments](https://containrrr.dev/watchtower/arguments/#include_stopped)),
and `atlas-migrate` has exited, so a server it updates can be newer than the
schema. After an update, run the upgrade commands below yourself (for the
Watchtower example, step 5 of its
[quick start](#quick-start--the-watchtower-auto-update-example-server-only)).

<!-- prettier-ignore-start -->
!!! note "Why this is a dedicated service (the 2026-06-05 incident)"
    Earlier bundles applied migrations only inside the **first-boot**
    `atlas-bootstrap` one-shot, which Watchtower never re-ran. An image
    update advanced the binary while the migrate step stayed pinned — the
    binary served against a stale schema and a downstream action failed
    with a masked HTTP 500. Splitting migrations into an always-run,
    backend-gating `atlas-migrate` service closes that gap. See the
    [Upgrade runbook](https://mgoodric.github.io/security-atlas/upgrade/).
<!-- prettier-ignore-end -->

### Upgrading: pull the compose, not just the image

**The rule:** upgrading the stack means pulling the updated compose file
**and** the `.env.example` deltas, then re-running `up -d` — not just
letting Watchtower pull new images.

Take a
[backup checkpoint](../docs-site/docs/upgrade.md#2-take-a-pre-upgrade-backup-checkpoint)
first, and read the [upgrade guide](../docs-site/docs/upgrade.md) before a new
minor or major version. Run this inside your `security-atlas` checkout. If a
command fails, the ones after it do not run: fix the error and run the block
again.

```sh
git pull &&
  docker compose -f deploy/docker/docker-compose.yml pull &&
  docker compose -f deploy/docker/docker-compose.yml build &&
  docker compose -f deploy/docker/docker-compose.yml stop atlas web &&
  docker compose -f deploy/docker/docker-compose.yml up -d
```

The bundle builds the security-atlas images from your checkout, so without
`build` an existing install keeps running the images it built last time. Stop
the old server before the migrations run; 3.0.0 requires it.

**Why this matters.** Watchtower advances container **images**; it never
re-pulls the **compose file**. Services, labels, gating, volumes, and env
are operator-managed. A service added in a release — like slice 473's
`atlas-migrate` migrate-on-upgrade one-shot — only appears when you pull
the file. A box that has only ever let Watchtower update images is still
running its **first-boot compose**, where migrations ran once (via the
first-boot bootstrap) and never again. Every image bump that ships a new
migration then drifts the schema.

| What advances?         | Watchtower (image pull) | `git pull` + `up -d` |
| ---------------------- | :---------------------: | :------------------: |
| `atlas` binary         |           yes           |         yes          |
| new compose service    |           no            |         yes          |
| `atlas-migrate` gating |           no            |         yes          |
| new migrations applied |           no            |         yes          |

#### Symptom of drift

An HTTP 500 shortly after an image bump — where the **backend log** shows
either:

- a CHECK-constraint violation, e.g. `violates check constraint
"..._action_check" (SQLSTATE 23514)` — a new allowed value the migration
  would have added is missing; or
- a missing relation or column, `SQLSTATE 42P01` (undefined table) /
  `42703` (undefined column) — the binary expects schema the migration
  would have created.

means the running binary is ahead of the schema: **migration drift** from
an image-only upgrade.

#### Recovery

**Preferred — adopt the slice-473 migrate service (one-time fix that also
prevents recurrence):**

Take a
[backup checkpoint](../docs-site/docs/upgrade.md#2-take-a-pre-upgrade-backup-checkpoint)
first. `git pull` can also bring a new minor or major version. If you come from
2.x, follow the [upgrade guide](../docs-site/docs/upgrade.md) instead: 3.0.0
needs every old server stopped before its migrations run. Otherwise, inside your
`security-atlas` checkout:

```sh
git pull &&
  docker compose -f deploy/docker/docker-compose.yml pull &&
  docker compose -f deploy/docker/docker-compose.yml build &&
  docker compose -f deploy/docker/docker-compose.yml stop atlas web &&
  docker compose -f deploy/docker/docker-compose.yml up -d
```

The now-present `atlas-migrate` service applies every pending migration
before `atlas` serves, and does so again on every later `up -d`.

**Stop-gap — hand-apply pending migrations** (only if you cannot pull the
compose right now). Do not use this to move from 2.x to 3.0.0; follow the
[upgrade guide](../docs-site/docs/upgrade.md).

1. **Take a backup checkpoint FIRST.** Follow the
   [Backup and restore runbook](https://mgoodric.github.io/security-atlas/backup-restore/)
   (slice 432) — a `pg_dump` you have proven restores. Do not skip this:
   a hand-applied migration that goes wrong has no undo without it. Then stop
   the application:
   `docker compose -f deploy/docker/docker-compose.yml stop atlas web`.
2. **Find the gap.** List `migrations/sql/*.sql` (ignore the `.down.sql`
   companions) and compare against the `schema_migrations` ledger
   (columns `filename`, `applied_at`); apply only the files not yet
   recorded, **in filename order** (the timestamp prefix is the order).
3. **Apply each pending migration and record it in the ledger** so the
   migrate service does not later double-apply it. Illustrative form
   (substitute your DB/role names; never paste real credentials into a
   shell history):

   ```sh
   { echo 'SET ROLE atlas_migrate;'; cat migrations/sql/<file>.sql; } \
     | psql -U postgres -d security_atlas -v ON_ERROR_STOP=1
   psql -U postgres -d security_atlas -c \
     "INSERT INTO schema_migrations (filename, applied_at) \
      VALUES ('<file>.sql', now()) ON CONFLICT DO NOTHING;"
   ```

4. Start `atlas` and `web` again:
   `docker compose -f deploy/docker/docker-compose.yml start atlas web`.
   Re-confirm `/health`. Then schedule the compose-pull above so the box is
   permanently on a slice-473 compose.

> The stop-gap is a recovery escape hatch, not the upgrade path. The
> supported, repeatable upgrade is always **pull the compose + `up -d`**.

For production, you can still apply migrations **explicitly before** the
new server takes traffic — run just the migrate step, which is the same
idempotent runner the stack uses automatically. Take a
[backup checkpoint](../docs-site/docs/upgrade.md#2-take-a-pre-upgrade-backup-checkpoint)
first, read the [upgrade guide](../docs-site/docs/upgrade.md), and run this
inside your `security-atlas` checkout. If a command fails, the ones after it do
not run:

```sh
git pull &&
  docker compose -f deploy/docker/docker-compose.yml pull &&
  docker compose -f deploy/docker/docker-compose.yml build &&
  docker compose -f deploy/docker/docker-compose.yml stop atlas web &&
  docker compose -f deploy/docker/docker-compose.yml run --rm atlas-migrate &&
  docker compose -f deploy/docker/docker-compose.yml up -d
```

See the [Upgrade runbook](https://mgoodric.github.io/security-atlas/upgrade/)
for the version-pinning table, the verify checks, the rollback path, and
the major-Postgres-upgrade dump-and-restore.

---

## Backups

The full operator procedure — Postgres dump **and restore**, MinIO
`mc mirror` both directions, signing-key and bootstrap-token handling,
backup encryption at rest, and a **tested restore drill** — is the
canonical, published
**[Backup and restore runbook](https://mgoodric.github.io/security-atlas/backup-restore/)**.

The summary:

- **Postgres** — `pg_dump` to an encrypted, access-controlled,
  off-host S3-compatible store. The `pg-data` Docker volume is the
  on-disk state; the dump is the recoverable artifact.
- **Artifact store** — `mc mirror` to the offsite store, with versioning
  - lifecycle rules and server-side encryption at the bucket level.
- **Signing keys + secrets** — the OAuth keystore, `OSCAL_SIGNING_KEY`,
  and the bootstrap token are backed up **separately, with stricter
  access control** than the data dump. Rotate the bootstrap token after
  every restore.
- **Configuration** — keep `docker-compose.yml` + `.env` in a private,
  access-controlled repo.

Do not stop at "I have a dump." Run the
[restore drill](https://mgoodric.github.io/security-atlas/backup-restore/#tested-restore-drill)
to prove the dump restores and the restored evidence is intact.

### Automated backups + scheduled restore-verification

The manual procedure above is the belt-and-suspenders, full-fidelity path.
For day-to-day continuity, the `atlas` binary also runs an **in-process
automated backup** + a **scheduled restore-verification** — so your recovery
posture matches the
[BCP/DR plan](https://github.com/mgoodric/security-atlas/blob/main/docs/governance/business-continuity.md)
without depending on remembering to run the runbook. This operationalizes the
runbook above; it does not replace it.

What it does, each cycle (defaults: daily):

- **Backs up** the database as a logical SQL dump and writes it through a
  pluggable target — a local volume (default) or an S3-compatible bucket.
- **Rotates** old backups out (default: keep 7 daily + 4 weekly) so storage
  does not grow unbounded.
- **Verifies** the latest backup by restoring it into a throwaway ephemeral
  database, recomputing its sha256, running a smoke check, then destroying the
  ephemeral database. A backup you have never restored is not a backup.
- **Alerts** on failure: a failed backup or verification writes a durable
  status record and raises an in-app notification (delivered by the email
  channel when `ATLAS_SMTP_*` is configured), so a silently broken backup is
  loud, not discovered at recovery time.

It runs as a **deployment-privileged operation** — no tenant or user-facing
role can trigger or read a backup. The dump is a full cross-tenant copy; treat
the backup destination as crown-jewel-sensitive and encrypt it at rest (S3 SSE
or volume encryption) exactly as the runbook describes.

#### The restore check needs `CREATEDB`

The restore check creates a scratch database, so the `DATABASE_URL` role
(`atlas_migrate`) needs `CREATEDB`. A new bundle gets it. An install created
before this change does not: its restore checks fail, and the failed run in
`backup_runs.detail` names this statement. Run it once as a superuser, or an
admin role with `CREATEDB` that may alter `atlas_migrate`:

```sh
docker compose -f deploy/docker/docker-compose.yml --env-file deploy/docker/.env \
  exec postgres psql -U postgres -c 'ALTER ROLE atlas_migrate CREATEDB;'
```

On your own Postgres, run the `ALTER ROLE` statement there. Then restart atlas
to run the check now rather than at the next interval. A recent backup taken by
a build of `main` from before this change is in the old format: a check of it
fails with `restore+smoke` until the next backup replaces it.

Configuration (all optional; sensible defaults for the single-VM bundle):

| Env var                        | Default                   | Meaning                                                                                               |
| ------------------------------ | ------------------------- | ----------------------------------------------------------------------------------------------------- |
| `ATLAS_BACKUP_TARGET`          | `local`                   | `local` (volume) or `s3`                                                                              |
| `ATLAS_BACKUP_DIR`             | `$ATLAS_DATA_DIR/backups` | local-target directory (mount a volume here); `/var/lib/atlas/backups` when `ATLAS_DATA_DIR` is unset |
| `ATLAS_BACKUP_S3_BUCKET`       | —                         | bucket for the `s3` target                                                                            |
| `ATLAS_BACKUP_S3_PREFIX`       | —                         | key prefix within the bucket                                                                          |
| `ATLAS_BACKUP_S3_ENDPOINT`     | —                         | S3-compatible endpoint (e.g. MinIO); uses standard `AWS_*` creds                                      |
| `ATLAS_BACKUP_INTERVAL`        | `24h`                     | backup cadence                                                                                        |
| `ATLAS_BACKUP_VERIFY_INTERVAL` | `24h`                     | restore-verification cadence                                                                          |
| `ATLAS_BACKUP_MAX_DURATION`    | `1h`                      | a backup running longer than this fails and alerts                                                    |
| `ATLAS_BACKUP_KEEP_DAILY`      | `7`                       | dailies to retain                                                                                     |
| `ATLAS_BACKUP_KEEP_WEEKLY`     | `4`                       | weeklies to retain                                                                                    |
| `ATLAS_BACKUP_ALERT_RECIPIENT` | —                         | user id that receives failure notifications                                                           |

The dump streams straight to the target and the restore check streams it back, so
memory use does not grow with the database. It is bounded by the largest single
row plus small fixed buffers (16 MiB of them for `s3`). A dump that fails partway
is discarded and never appears as a backup.

The dump reads every table in one transaction, so a backup shows the database at
one moment. While it runs, vacuum cannot reclaim rows that died after it started,
and a schema change waits for it. Later queries on that table queue behind the
waiting change, so **the app can stall until the backup ends: do not upgrade
while a backup is running.** atlas checks when it starts and then every
`ATLAS_BACKUP_INTERVAL`, and backs up unless the same target already has a
backup from the last three quarters of that interval; restore checks follow
`ATLAS_BACKUP_VERIFY_INTERVAL` the same way. So a restart does not by itself
make a new backup: the next one comes one interval after the last. The log says `backup succeeded` or `backup failed` when one
ends. A backup that cannot lock the tables, because a schema change holds
one, gives way to it and keeps trying for about 45 seconds before it fails. It
gives way only if Postgres's `deadlock_timeout` is above 500 ms (the default is
1 s); at or below that, a migration can be aborted as a deadlock.
`ATLAS_BACKUP_MAX_DURATION` bounds how long a backup runs. A restore check is limited to four times that.

Any number of replicas may have backups on. They take turns through a Postgres
advisory lock: one at a time backs up, rotates or runs the restore check.

- Replicas that share a target (one `s3` bucket and prefix, or one mounted
  volume) make one backup per interval between them, and any of them checks it.
- Replicas with their own target each make and check their own.
- A replica that stops partway releases the lock. Postgres may take about two
  minutes to notice a lost node. The next backup at that target marks the
  stopped run failed; an artifact it had published stays until rotation.
- A replica that hangs without stopping (a dead network mount) keeps the lock.
  A replica that has waited for it longer than any backup or restore check may
  take (four times `ATLAS_BACKUP_MAX_DURATION`, plus five minutes) records a
  failed run, raises the backup alert and goes on waiting, and does so again
  once per interval. Restart the hung one: until then **no replica backs up or
  runs restore checks**, including those with healthy targets. A lone replica
  hung in its first backup is reported only after about 8 h at the default
  settings.
- In a shared `s3` bucket, give each install (each database) its own
  `ATLAS_BACKUP_S3_PREFIX`: installs do not take turns with one another, and
  each would rotate the other's backups.
- atlas tells targets apart by a small `.atlas-backup-location` file or object
  in each. Do not copy it from one target to another.
- Releases up to 2.1.0 do not take the lock. With more than one replica, turn
  backups on only once all of them run a newer release.
- The lock is held by a database session, so `DATABASE_URL` must not go through
  a pooler in transaction mode.

With the `s3` target:

- the identity needs to get, put and delete objects under the prefix
  (`s3:GetObject`, `s3:PutObject`, `s3:DeleteObject`), and to list it
  (`s3:ListBucket`) for rotation. Without listing, backups still run where the
  store supports conditional writes (AWS does) and nothing is rotated. Where it
  does not, and it also refuses a read of a missing object, **backups fail**:
  grant `s3:ListBucket`, or create the object
  `<prefix>/.atlas-backup-location` by hand, holding any unique id;
- uploads are multipart, so the identity also needs `s3:AbortMultipartUpload`
  to clean up a failed one. Add a lifecycle rule that expires incomplete
  multipart uploads, for the case where the process dies mid-upload;
- the restore check downloads the artifact twice (once to check its sha256, once
  to replay it);
- one artifact can be at most about 156 GiB.

> **Scope note.** The automated dump is a logical (data + minimal-schema)
> dump tuned for continuity + restore-verification. For exact catalog fidelity
> (extensions, indexes, constraints, RLS policies) the manual `pg_dump` path in
> the runbook above remains the reference. Point-in-time recovery (WAL
> archiving) is out of scope for v1 — the logical-dump + off-host target is the
> v1 RPO mechanism.

---

## Evidence-staleness alerts (slice 439)

The platform watches evidence freshness and tells the operator when a control's
evidence crosses its freshness threshold — so you never have to keep a
side-spreadsheet of "what's about to expire." Two surfaces, both written to the
in-app notifications store and both delivered through any configured channel
(email / Slack / webhook):

| Surface           | What it is                                                              | Honest cadence (named, not "continuous")                            |
| ----------------- | ----------------------------------------------------------------------- | ------------------------------------------------------------------- |
| Per-control alert | One notification per person when a control's evidence becomes **stale** | Staleness is **recomputed every 6 hours**                           |
| Weekly digest     | A summary of stale + approaching-stale controls with a top-10 list      | Generated **weekly, after Monday 09:00 UTC** (first check after it) |

A control alerts again only after it has been fresh again; uploading a new
version of it does not count. A new version that has no evidence yet still alerts
if an earlier one had some. Each staleness run refreshes freshness first, so a
new version that already has its evidence is not alerted; a version uploaded
while the run is under way is alerted, if it needs it, by the next one. If that
refresh fails, the run sends nothing for that tenant and tries again next time.
The server log names it `staleness scheduler: freshness refresh`; a refresh
that keeps failing means no staleness notifications, so watch for that line.

The bootstrap refreshes freshness once when it finishes, and so does approving
clear rows of a control import (**Approve clear rows** on the review page). After any
other upload or import, until the next refresh (the next evidence push,
staleness run or daily sweep, so at most about 6 hours while refreshes succeed)
the dashboard counts the new version as stale even when its evidence is already
there. To refresh at once, run
`atlas-cli catalog refresh-freshness --tenant <tenant-uuid>` with
`DATABASE_URL` set. Generating a board brief refreshes first; if that fails, the
brief says its freshness rate may be out of date. One known limit: if a version is
replaced before any refresh saw its evidence, the new version leads to a digest
line, not an alert. A control that never had evidence does not alert: it never went from fresh to stale, and a newly
imported catalog would otherwise raise one alert per control. It is counted in
the digest. A person's first run (a new install or user, or the upgrade to this
behaviour) sends no per-control alerts: the digest is the one summary of what is
already stale. If that week's digest already went out before the upgrade, no
extra summary is sent.

These are **scheduled, named-interval** signals — deliberately **not** framed
as real-time/continuous monitoring. The recompute interval is stated in every
alert; the digest names the week it covers and the Monday-09:00-UTC cadence.

**Tuning the cadence.**

| Variable                   | Default | Meaning                                                             |
| -------------------------- | ------- | ------------------------------------------------------------------- |
| `ATLAS_STALENESS_INTERVAL` | `6h`    | How often the rollup recomputes staleness (e.g. `1h` for dev loops) |

The weekly digest goes out on the first recompute after Monday 09:00 UTC, so up
to one interval later, or on the first one after a restart if the server was
down then. A week with nothing to report sends none. What has been sent is
stored in the database, so restarts and several replicas never double-deliver.
The "approaching-stale" early-warning band is **14 days** before a control's
`valid_until` horizon.

**Opting out.** Each user is opted **in** by default. To stop receiving the
in-app staleness surface, set the per-kind preference for the
`evidence_staleness` event on the `in_app` channel to off
(`PATCH /v1/me/preferences`, or the notification preferences UI). The opt-out is
honored by the producer — an opted-out user receives no staleness alert or
digest. Per-control custom thresholds and a dedicated preferences page are
follow-on work; v1 reuses the per-control freshness class as the threshold.

**Recipients.** All active users of a tenant receive the tenant's staleness
notifications (for the v1 solo-operator deployment, that is the operator).

---

## Monitoring

OTEL export is **off by default** — when `OTEL_EXPORTER_OTLP_ENDPOINT` is unset the SDK initializes in no-op mode and nothing is exported. Set it to your collector's OTLP endpoint to turn traces and metrics on. The companion bundle at [`deploy/observability/docker-compose.yml`](../deploy/observability/docker-compose.yml) brings up the receive side — OTel Collector + Prometheus + Tempo — for evaluation. It expects an existing Grafana (and Loki, for logs) on the same Docker network; see that bundle's [`README.md`](../deploy/observability/README.md) for how to connect the `atlas` container to it and for the data-source wiring.

Once telemetry is enabled, see [`docs/operator/observability-tuning.md`](operator/observability-tuning.md) for keeping trace-emission overhead bounded under load — in particular the `OTEL_TRACES_SAMPLER` recipe for high database query rates.

---

## Data Protection & Privacy Governance

If you are standing up security-atlas in an EU, UK, or California regulatory context (GDPR / UK GDPR / CCPA / CPRA), your Data Protection Officer (DPO) or compliance team can review the [Personal Data Inventory](governance/personal-data-inventory.md) for a full accounting of data categories collected, controller/processor determinations, and database table/column anchors.

Related governance documents for operators:

- [Personal Data Inventory](governance/personal-data-inventory.md) — complete catalog of personal data fields and schema locations
- [Data Retention and Disposal Policy](governance/data-retention.md) — retention windows and disposal procedures
- [Access Review Cadence](governance/access-review.md) — logical access review schedule
- [Business Continuity Plan](governance/business-continuity.md) — backup and DR posture

---

## Upgrading from an older release

See [`CHANGELOG.md`](../CHANGELOG.md) for breaking-change notes per release. When a release notes a breaking change, the upgrade path is documented in that release's notes.

Coming from 2.x to 3.0.0? Read the
[upgrade guide](../docs-site/docs/upgrade.md) first: 3.0.0 has breaking changes,
and every running server must be stopped before the upgrade.

Coming from v1.x? Read [Upgrading from v1.x to v2](../docs-site/docs/upgrade-v1-to-v2.md) first: it covers `scf_release` pinning, in-place versus rebuild, the migrations that rewrite or refuse data, and every API contract change in v2.

---

## Getting help

- Open a [GitHub issue](https://github.com/mgoodric/security-atlas/issues) for bugs or feature requests
- Read [`CLAUDE.md`](../CLAUDE.md) for the project's constitutional principles before proposing architecture-shaping changes
- Security issues — see [`SECURITY.md`](../SECURITY.md), **not** the public issue tracker
