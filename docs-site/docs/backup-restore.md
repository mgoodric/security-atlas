# Backup and restore

This runbook is the hands-on operator procedure for backing up a
self-hosted security-atlas deployment and — the load-bearing half —
**restoring it and proving the restore is faithful**. A backup you
cannot restore is not a backup; a restore you cannot verify is not a
recovery.

It operationalizes the project's
[Business continuity & disaster recovery plan](https://github.com/mgoodric/security-atlas/blob/main/docs/governance/business-continuity.md)
(the BCP/DR plan). The BCP/DR plan answers _what the project commits to_
(RTO/RPO tiers, restore scenarios for the maintainer-operated instance);
this runbook gives an operator the _runnable commands_ for their own
deployment. Where the two overlap, this page links the plan rather than
restating it.

<!-- prettier-ignore-start -->
!!! warning "Backups are the crown jewels"
    A backup contains everything sensitive in the system: tenant
    evidence (confidential customer data) and signing keys. An
    unencrypted dump sitting in a bucket is a breach waiting to happen.
    Encryption at rest and access control on the backup destination are
    not optional — they are covered in
    [Encrypt the backup](#encrypt-the-backup-at-rest) and
    [Signing keys and secrets](#signing-keys-and-secrets) below.
<!-- prettier-ignore-end -->

---

## What you are backing up

The [self-host bundle](install.md) brings up six stateful surfaces.
Three hold data you must back up; the rest are reconstructed from them.

| Surface                       | What it holds                                                                                            | Volume                                 | Back up?                                |
| ----------------------------- | -------------------------------------------------------------------------------------------------------- | -------------------------------------- | --------------------------------------- |
| **Postgres**                  | The primary store: control graph, evidence ledger, risk register, RLS policy set, audit log, tenant rows | `pg-data`                              | **Yes — the system of record**          |
| **Object store (MinIO / S3)** | Evidence artifacts larger than the inline threshold                                                      | `minio-data` (MinIO) or your S3 bucket | **Yes — referenced by the ledger**      |
| **Signing keys + secrets**    | OAuth JWT signing keystore, `OSCAL_SIGNING_KEY`, the bootstrap token, `BEARER_HASH_KEY`                  | `atlas-data` + your `.env`             | **Yes — separately, stricter handling** |
| NATS JetStream                | Evidence-ingest buffer (in-flight, not durable record)                                                   | `nats-data`                            | No — drains into Postgres               |
| `atlas` / `web` containers    | Stateless application code                                                                               | none                                   | No — rebuilt from the image             |

The **evidence ledger in Postgres carries a sha256 content hash per
record** (the Evidence SDK push contract computes the canonical-JSON
sha256 at ingest). That property is the substrate the restore drill
leans on: a restored ledger whose hashes still resolve is a faithful
restore. See canvas invariant #3 (append-only ledger) — this is why
full object-store loss is recoverable at all (BCP/DR plan Scenario C).

<!-- prettier-ignore-start -->
!!! note "Placeholders"
    Every host, bucket, key, and credential below is a **placeholder**.
    Replace `OFFSITE_BUCKET`, `backup.example.internal`,
    `s3.example.com`, `CHANGE_ME`, and similar with your own values.
<!-- prettier-ignore-end -->

---

## Backup destination — before you dump anything

Pick a destination _off the host that runs the platform_. A backup on
the same disk as the data does not survive a disk failure. The
destination must be:

- **Encrypted at rest.** Either encrypt the artifact before it leaves
  the host (see [Encrypt the backup](#encrypt-the-backup-at-rest)) or
  use server-side encryption (SSE) on the destination bucket — ideally
  both.
- **Access-controlled.** The backup destination is a full copy of
  tenant evidence. Lock it down to the smallest principal set: a
  dedicated backup IAM identity with write-only (`PutObject`) on the
  data prefix, no public access, bucket policy denying unencrypted
  uploads.
- **Versioned + lifecycle-bounded.** Object versioning lets you recover
  from an accidental overwrite; a lifecycle rule bounds retention (the
  maintainer instance uses 30-day rolling — see BCP/DR plan §5 Tier 3).

A minimal hardening posture on an S3-compatible destination:

```sh
# Deny any object upload that is not server-side encrypted.
# (Apply as a bucket policy on OFFSITE_BUCKET; placeholder ARNs.)
{
  "Statement": [{
    "Sid": "DenyUnencryptedUploads",
    "Effect": "Deny",
    "Principal": "*",
    "Action": "s3:PutObject",
    "Resource": "arn:aws:s3:::OFFSITE_BUCKET/*",
    "Condition": { "StringNotEquals": { "s3:x-amz-server-side-encryption": "AES256" } }
  }]
}
```

---

## Postgres — backup

The shell blocks marked in this page's source are run by
`deploy/docker/test-backup-restore.sh` in CI, so run them from the repo root.
The Docker Compose blocks on this page work in bash and zsh (CI runs them in
bash). Each defines the `atlas_compose` function it uses.

The bundled `postgres` service is `postgres:16-alpine`. Take a logical
dump with `pg_dump`. Run it as a role that can read every table; on the
bundle the simplest reader is the `postgres` superuser inside the
container (the dump is a read; the _restore_ is what must be
role-correct — see the restore section). The block dumps the whole database,
gzips it on the way out, and proves the dump complete before recording its
checksum.

<!-- restore-test: backup -->

```sh
atlas_compose() {
  docker compose -f deploy/docker/docker-compose.yml --env-file deploy/docker/.env "$@"
}
STAMP="$(date -u +%Y-%m-%dT%H%M%SZ)"
DUMP="atlas-pg-${STAMP}.sql.gz"

set -o pipefail

atlas_compose exec -T postgres \
  pg_dump -U postgres -d security_atlas --format=plain --no-owner </dev/null \
  | gzip -c > "${DUMP}" &&
gunzip -c "${DUMP}" | tail -n 10 | grep 'PostgreSQL database dump complete' &&
gunzip -c "${DUMP}" | grep -c '^COPY public.schema_migrations ' &&
shasum -a 256 "${DUMP}" > "${DUMP}.sha256" &&
echo "BACKUP OK: ${DUMP}"
```

**Continue only if it printed `BACKUP OK`.**

Notes:

- `--no-owner` keeps the dump portable across role-name differences
  between source and restore target. Object ownership is re-established
  by the restore (which runs as `atlas_migrate`) plus the role-bootstrap
  script.
- `-T` disables pseudo-TTY allocation so the gzip pipe stays clean.
- For an **external** (shared-cluster) Postgres, use the block below
  instead: the bundled `postgres` is not your database.

### External Postgres — backup

Install a `psql` and `pg_dump` of your server's major version on the host you
run these from: a newer `pg_dump` writes settings an older server rejects, and
the restore then stops. Put the passwords of your admin role and of `atlas_migrate` in
[`~/.pgpass`](https://www.postgresql.org/docs/16/libpq-pgpass.html) (mode
0600), and say where the server is. The same settings serve the
[external restore](#external-postgres-restore), which alone uses `ADMIN_USER`.

```sh
export PGHOST=db.example.internal PGPORT=5432
export ADMIN_USER=postgres
```

The dump runs as `atlas_migrate`, which bypasses row-level security:

<!-- restore-test: external-backup -->

```sh
STAMP="$(date -u +%Y-%m-%dT%H%M%SZ)"
DUMP="atlas-pg-${STAMP}.sql.gz"

set -o pipefail

: "${PGHOST:?}" &&
pg_dump -w -U atlas_migrate -d security_atlas --format=plain --no-owner \
  | gzip -c > "${DUMP}" &&
gunzip -c "${DUMP}" | tail -n 10 | grep 'PostgreSQL database dump complete' &&
gunzip -c "${DUMP}" | grep -c '^COPY public.schema_migrations ' &&
shasum -a 256 "${DUMP}" > "${DUMP}.sha256" &&
echo "BACKUP OK: ${DUMP}"
```

**Continue only if it printed `BACKUP OK`.**

### Encrypt the backup at rest

Encrypt the dump **before** it leaves the host. `age` is a small,
auditable tool well suited to this; `gpg` works equally well.

The block below encrypts to a recipient public key (the private key is held
offline, NOT on the platform host; see Signing keys and secrets below), pushes
the encrypted copy and its checksum to the offsite store (the rclone remote
`offsite:`, configured against `OFFSITE_BUCKET`), and only then removes the local
plaintext. The four commands are one chain, so a failed step keeps the dump.

```sh
age -r age1exampleplaceholderrecipientkeydonotusethisvalue00000 \
  -o "${DUMP}.age" "${DUMP}" &&
rclone copy "${DUMP}.age" "offsite:OFFSITE_BUCKET/postgres-dumps/" &&
rclone copy "${DUMP}.sha256" "offsite:OFFSITE_BUCKET/postgres-dumps/" &&
rm -f "${DUMP}"
```

Even with SSE on the destination, prefer client-side encryption: SSE
protects against a stolen disk on the provider side, but the operator
controls the `age`/`gpg` key, so a compromised destination bucket still
does not yield plaintext evidence.

---

## Object store (MinIO / S3) — backup

Evidence artifacts live in the artifact bucket (default
`atlas-artifacts`). Back them up with `mc mirror`, which copies new and
changed objects. The block points the `mc` client at the running MinIO and the
offsite store, then mirrors the artifact bucket to the offsite store. In
production, use a scoped backup credential, not `MINIO_ROOT_*`.

```sh
mc alias set localminio http://localhost:9000 BACKUP_ACCESS_KEY BACKUP_SECRET_KEY
mc alias set offsite     https://s3.example.com OFFSITE_ACCESS_KEY OFFSITE_SECRET_KEY

mc mirror --overwrite localminio/atlas-artifacts offsite/OFFSITE_BUCKET/atlas-artifacts
```

**Not rehearsed:** neither this mirror nor the
[reverse one](#object-store-restore) was run, and CI does not run them. Check
that the object counts match (`mc ls --recursive` on each side) before you
rely on it. The **NATS** store (`nats-data`) is neither backed up nor restored
by this page, and what a restore does to records still queued in it was not
rehearsed either.

For a managed S3 artifact store you can skip MinIO entirely and rely on
**cross-region replication + versioning** at the bucket level; the
mirror step is for the self-hosted MinIO case.

<!-- prettier-ignore-start -->
!!! tip "Enable SSE on the artifact bucket"
    Turn on server-side encryption for the destination bucket so the
    mirrored artifacts are encrypted at rest, and enable versioning so a
    mistaken `mc rm` is recoverable from a prior version.
<!-- prettier-ignore-end -->

---

## Signing keys and secrets

Signing keys are **not ordinary data**. Losing them breaks export
verification against a stable identity; leaking them breaks signing
integrity. Back them up **separately from the data dump, with stricter
access control**, and never in the same artifact as the evidence dump.

| Secret                                          | Where it lives                                                     | Loss impact                                                                                | Recovery posture                                                                                                                                                                  |
| ----------------------------------------------- | ------------------------------------------------------------------ | ------------------------------------------------------------------------------------------ | --------------------------------------------------------------------------------------------------------------------------------------------------------------------------------- |
| **OAuth JWT signing keystore**                  | `atlas-data` volume, `/var/lib/atlas/keys` (`ATLAS_KEYSTORE_PATH`) | Every JWT issued before the loss is invalidated; users must re-authenticate                | Back up the keystore directory; or accept re-auth and **rotate** (see [JWT key rotation](https://github.com/mgoodric/security-atlas/blob/main/docs/runbooks/jwt-key-rotation.md)) |
| **`OSCAL_SIGNING_KEY`** (embedded-ed25519 mode) | `.env` / your secret manager                                       | Prior `embedded-ed25519` OSCAL exports can no longer be verified against the same identity | Back up the hex key in your secret manager; on permanent loss, re-sign affected exports under a new key                                                                           |
| **`cosign-kms` key** (cosign-kms mode)          | In the cloud KMS, not on the host                                  | Same verification break, but the key never lived locally                                   | **Back up the KMS**, not a local file — follow your KMS provider's key backup/replication; the host holds only `ATLAS_COSIGN_KMS_REF`                                             |
| **`ATLAS_BOOTSTRAP_TOKEN`**                     | `.env`                                                             | A long-lived admin token; a leak is a privilege-escalation path                            | Treat as a first-boot convenience credential; **rotate after every restore** (see below)                                                                                          |
| **`BEARER_HASH_KEY`**                           | `.env`                                                             | API-key token hashes can no longer be validated; issued API keys break                     | Back up in the secret manager alongside the rest of `.env`                                                                                                                        |

See the [OSCAL signing runbook](https://github.com/mgoodric/security-atlas/blob/main/docs/runbooks/oscal-signing.md)
for which signing mode your deployment uses (`embedded-ed25519` is the
air-gapped default; `cosign-kms` keeps the key in a KMS).

**Handling rules:**

- Store secrets in a secret manager (or an encrypted, access-controlled
  store), **not** beside the Postgres dump. A reviewer who can read the
  data backup must not thereby gain the signing keys.
- Keep an offline encrypted copy of `OSCAL_SIGNING_KEY` so a destroyed
  host does not orphan prior exports.
- After **any** restore, rotate the bootstrap token: a restored
  deployment re-establishes its first-boot credential posture exactly as
  on a fresh install. Issue a real operator credential, then set a new
  bootstrap token or `none` (see the [self-host bootstrap-credential note](https://github.com/mgoodric/security-atlas/blob/main/docs/SELF_HOSTING.md#bootstrap-credential--rotate-it)).

---

## Restore

A restore brings the data back; the [drill](#tested-restore-drill)
proves it is intact. Restore is **role-correct**: schema and data
restore as `atlas_migrate` (the DDL role, `BYPASSRLS`); the running
server connects as `atlas_app` (RLS-enforced). **Never restore as a
superuser into the running app's connection** — doing so would let app
traffic bypass row-level security.

### Postgres — restore

The dump is checked, restored into a second database, and then swapped in by
name, so the live database is renamed and kept, never written over or dropped.
These commands are for the compose bundle with its own Postgres; with your
own, use [External Postgres — restore](#external-postgres-restore). The edge
stack (other service, file and project names) was not rehearsed. **Never
restore over an existing database:** `psql` reports errors, exits 0 and leaves a
mix of both.

Fetch and decrypt the dump:

```sh
DUMP="atlas-pg-STAMP.sql.gz"
rclone copy "offsite:OFFSITE_BUCKET/postgres-dumps/$DUMP.age" ./ &&
rclone copy "offsite:OFFSITE_BUCKET/postgres-dumps/$DUMP.sha256" ./ &&
age -d -i /path/to/offline/age.key -o "$DUMP" "$DUMP.age"
```

Restore it:

<!-- restore-test: restore -->

```sh
atlas_compose() {
  docker compose -f deploy/docker/docker-compose.yml --env-file deploy/docker/.env "$@"
}
DUMP="atlas-pg-STAMP.sql.gz"
set -o pipefail

shasum -a 256 -c "$DUMP.sha256" &&
gunzip -c "$DUMP" | tail -n 10 | grep 'PostgreSQL database dump complete' &&
gunzip -c "$DUMP" | grep -c '^COPY public.schema_migrations ' &&
atlas_compose up -d --wait postgres &&
atlas_compose stop atlas web atlas-migrate atlas-bootstrap &&
atlas_compose exec -T postgres psql -U postgres -d postgres -v ON_ERROR_STOP=1 \
  -c 'DROP DATABASE IF EXISTS atlas_restore;' -c 'CREATE DATABASE atlas_restore;' </dev/null &&
atlas_compose exec -T postgres psql -U postgres -d atlas_restore -v ON_ERROR_STOP=1 \
  < migrations/bootstrap/01-roles.sql &&
gunzip -c "$DUMP" \
  | atlas_compose exec -T postgres psql -U atlas_migrate -d atlas_restore -v ON_ERROR_STOP=1 >/dev/null &&
atlas_compose exec -T postgres psql -U postgres -d postgres -v ON_ERROR_STOP=1 \
  -c "SELECT pg_terminate_backend(pid, 5000) FROM pg_stat_activity WHERE datname = 'security_atlas';" \
  -c 'ALTER DATABASE security_atlas RENAME TO security_atlas_before_restore; ALTER DATABASE atlas_restore RENAME TO security_atlas;' </dev/null &&
echo "RESTORE COMPLETE"
```

**Continue only if it printed `RESTORE COMPLETE`**, and do not run the block
again once it has. A non-zero exit or a missing `RESTORE COMPLETE` means
`security_atlas` is still the database you had: fix what the error names and run
the block again. A bad or missing file stops it before anything is stopped or
created. A run that stops later can leave the scratch database
`atlas_restore`, which holds a copy of the dump; the next run replaces it, or
drop it yourself. A stop with no error after the checksum's `OK` means the dump is empty,
incomplete or from another database. The application stays stopped until you
start it below. The swap ends every other connection to `security_atlas`; if
something reconnects first and the block reports `is being accessed by other
users`, stop that client and run it again. If it says `security_atlas_before_restore`
`already exists`, **drop nothing**: rename that database with the command below,
choosing another name if `_old` is taken, and run the restore block again. This
keeps every earlier copy, whichever restore it came from.

<!-- restore-test: restore-old-copy -->

```sh
atlas_compose() {
  docker compose -f deploy/docker/docker-compose.yml --env-file deploy/docker/.env "$@"
}
atlas_compose exec -T postgres psql -U postgres -d postgres -v ON_ERROR_STOP=1 \
  -c 'ALTER DATABASE security_atlas_before_restore RENAME TO security_atlas_before_restore_old;' </dev/null
```

**Before you start the application:** restoring an older backup makes access
removed since that backup valid again. Removed or deactivated users, revoked API
keys and withdrawn roles are valid again, as are old passwords changed since
that backup, sessions ended since, and super admin grants removed since. Keep the server unreachable for users
until you have made those removals again (see
[Roll back](upgrade.md#5-roll-back)).

Start it; the app reconnects as `atlas_app`:

<!-- restore-test: app-start -->

```sh
atlas_compose() {
  docker compose -f deploy/docker/docker-compose.yml --env-file deploy/docker/.env "$@"
}
atlas_compose up -d atlas web
```

Then sign in, check your data, and verify a signed export (step 5 of the drill
below lists the command). Drop `security_atlas_before_restore` only after that:
it cannot be undone. Anything written since the backup is then only in that
database.

The server's own backup and restore check can log
`restore-verification failed` after a restore or a rollback: see
[Roll back](upgrade.md#restore-verification-after-a-restore).

For a **point-in-time** recovery (replay to a moment between nightly
dumps) you would need PostgreSQL WAL archival. The bundle does **not**
ship WAL archival; the honest RPO is the dump cadence (24h on the
maintainer instance). This is a named hardening item in the BCP/DR plan
§11, not a current capability.

### External Postgres — restore

Set `PGHOST`, `PGPORT`, `ADMIN_USER` and `~/.pgpass` as for the
[external backup](#external-postgres-backup), and fetch and decrypt the dump as
above. Stop every writer first: the block stops the compose services, and on a
Helm or native install you must stop `atlas` and `web` yourself (and remove the
`atlas_compose stop` line). `ADMIN_USER` creates and renames databases and runs
`01-roles.sql`, which changes the owner of schema `public`. It must also be
allowed to end other roles' sessions and to rename `security_atlas`; without
those rights the block stops before the swap. The block drops any database on
that server named `atlas_restore`, so check that none of yours has the name.
This was rehearsed with a superuser only; on a managed server without one, see
[Native install](install-native.md#step-1-create-the-database-and-roles).
Database-level grants or settings you added yourself (`REVOKE CONNECT`,
`ALTER DATABASE ... SET`) are not in the dump: apply them again.

<!-- restore-test: external-restore -->

```sh
atlas_compose() {
  docker compose -f deploy/docker/docker-compose.yml --env-file deploy/docker/.env "$@"
}
DUMP="atlas-pg-STAMP.sql.gz"
set -o pipefail

: "${PGHOST:?}" "${ADMIN_USER:?}" &&
shasum -a 256 -c "$DUMP.sha256" &&
gunzip -c "$DUMP" | tail -n 10 | grep 'PostgreSQL database dump complete' &&
gunzip -c "$DUMP" | grep -c '^COPY public.schema_migrations ' &&
atlas_compose stop atlas web atlas-migrate atlas-bootstrap &&
psql -w -U "$ADMIN_USER" -d postgres -v ON_ERROR_STOP=1 \
  -c 'DROP DATABASE IF EXISTS atlas_restore;' -c 'CREATE DATABASE atlas_restore;' &&
psql -w -U "$ADMIN_USER" -d atlas_restore -v ON_ERROR_STOP=1 \
  -f migrations/bootstrap/01-roles.sql &&
gunzip -c "$DUMP" \
  | psql -w -U atlas_migrate -d atlas_restore -v ON_ERROR_STOP=1 >/dev/null &&
psql -w -U "$ADMIN_USER" -d postgres -v ON_ERROR_STOP=1 \
  -c "SELECT pg_terminate_backend(pid, 5000) FROM pg_stat_activity WHERE datname = 'security_atlas';" \
  -c 'ALTER DATABASE security_atlas RENAME TO security_atlas_before_restore; ALTER DATABASE atlas_restore RENAME TO security_atlas;' &&
echo "RESTORE COMPLETE"
```

**Continue only if it printed `RESTORE COMPLETE`.** The rules above for a
stopped run apply here too; rename an earlier
`security_atlas_before_restore` with `psql` as `ADMIN_USER`.

**Before you start the application:** restoring an older backup makes access
removed since that backup valid again: removed or deactivated users, revoked
API keys, withdrawn roles, old passwords, ended sessions and removed super
admin grants. Keep the server unreachable for users until you have made those
removals again (see [Roll back](upgrade.md#5-roll-back)). Then start the
application the way you run it.

### Object store — restore

`mc mirror` runs in the reverse direction to restore artifacts (not rehearsed):

```sh
mc mirror --overwrite offsite/OFFSITE_BUCKET/atlas-artifacts localminio/atlas-artifacts
```

If the artifact store is lost but the evidence **ledger** in Postgres is
intact, the ledger is the recovery substrate: artifacts that cannot be
restored are marked artifact-lost in the ledger (the append-only
invariant forbids deleting the record), and re-ingestible evidence is
re-fetched from upstream connectors. The full procedure is BCP/DR plan
Scenario C — this runbook covers the mechanical `mc mirror` restore; the
ledger-replay path is governance-plan territory.

---

## Tested restore drill

A restore is only trustworthy if it has been exercised. The drill restores into
a scratch database, `atlas_drill`, beside the live one. It never writes to
`security_atlas`. Run it at least once before you depend on the backups, and
again whenever the schema changes materially. You need disk space for a second
copy.

The first block takes a backup of the Postgres database (not of MinIO) and
restores it into the scratch database. The second block checks it and removes
the scratch database and the drill's own dump files. Both run against the
bundled Postgres.

<!-- restore-test: drill-restore -->

```sh
atlas_compose() {
  docker compose -f deploy/docker/docker-compose.yml --env-file deploy/docker/.env "$@"
}
DUMP="drill.sql.gz"
set -o pipefail

atlas_compose exec -T postgres pg_dump -U postgres -d security_atlas --no-owner </dev/null \
  | gzip -c > "$DUMP" &&
shasum -a 256 "$DUMP" > "$DUMP.sha256" &&
shasum -a 256 -c "$DUMP.sha256" &&
gunzip -c "$DUMP" | tail -n 10 | grep 'PostgreSQL database dump complete' &&
gunzip -c "$DUMP" | grep -c '^COPY public.schema_migrations ' &&
atlas_compose exec -T postgres psql -U postgres -d postgres -v ON_ERROR_STOP=1 \
  -c 'DROP DATABASE IF EXISTS atlas_drill;' -c 'CREATE DATABASE atlas_drill;' </dev/null &&
atlas_compose exec -T postgres psql -U postgres -d atlas_drill -v ON_ERROR_STOP=1 \
  < migrations/bootstrap/01-roles.sql &&
gunzip -c "$DUMP" \
  | atlas_compose exec -T postgres psql -U atlas_migrate -d atlas_drill -v ON_ERROR_STOP=1 >/dev/null &&
echo "DRILL RESTORE COMPLETE"
```

Continue only if it printed `DRILL RESTORE COMPLETE`.

The second block checks, in order:

- (1)-(3) Ledger, evidence and RLS policies, live beside restored. The counts
  match, unless something was written after the dump.
- (4) Integrity: it re-walks the restored evidence ledger and verifies each
  record's stored hash. It exits non-zero if any record was silently corrupted;
  expect `mismatches=0`.

It then removes the scratch database and the drill's dump.

<!-- restore-test: drill-verify -->

```sh
atlas_compose() {
  docker compose -f deploy/docker/docker-compose.yml --env-file deploy/docker/.env "$@"
}

for db in security_atlas atlas_drill; do
  atlas_compose exec -T postgres psql -U postgres -d "$db" -tA \
    -c "select current_database(), (select count(*) from schema_migrations), (select count(*) from evidence_records), (select count(*) from pg_policies where schemaname = 'public');" </dev/null
done

# The password comes from the container's own environment, not the command line.
atlas_compose run --rm --no-deps -T --entrypoint sh atlas-bootstrap -c \
  'PGPASSWORD="$ATLAS_APP_PASSWORD" exec atlas-cli evidence verify --all-tenants \
  --dsn "postgres://atlas_app@postgres:5432/atlas_drill?sslmode=disable"' </dev/null

atlas_compose exec -T postgres psql -U postgres -d postgres -c 'DROP DATABASE atlas_drill;' </dev/null
rm -f drill.sql.gz drill.sql.gz.sha256
```

(5) After a real restore (the drill restores a scratch copy only), check that a
signed OSCAL export still verifies. In the web app, click "Export OSCAL bundle"
on a frozen period, then run the block below from the repo root with the saved
file in it (`chmod 644`), replacing `<file>` with its name. Expect `OK`,
`SIGNER NOT CHECKED`. A `cosign-kms` bundle also needs `--key`, exactly the key
reference recorded in the bundle; the output is then `OK: ... verifies`, not
`SIGNER NOT CHECKED`. A `cosign-keyless` bundle that records a Rekor address
also needs `--rekor-url` with your Rekor address.

```sh
atlas_compose() {
  docker compose -f deploy/docker/docker-compose.yml --env-file deploy/docker/.env "$@"
}
atlas_compose run --rm --no-deps -T -v "$PWD:/bundle:ro" \
  --entrypoint atlas-cli atlas-bootstrap oscal verify --skip-signer-check /bundle/<file>.json </dev/null
```

Step (4) runs in every drill. Step (5) needs a real restore, because the web app
reads the live database, not the scratch copy. Both
are load-bearing assertions: **integrity, not just
presence.** A silently-corrupt backup might restore "successfully" with
damaged evidence; the ledger-wide `evidence verify` walk catches a mutated
record by recomputing its canonical hash, and the signed-export verify
additionally catches damage end-to-end via a sha256 over the member bytes
checked against the signature — both kinds of damage a row count would miss.

<!-- prettier-ignore-start -->
!!! note "Evidence-record integrity (verify surfaces)"
    Per-record sha256 integrity is computed and stored at ingest.
    `atlas-cli evidence verify` re-walks the ledger on demand and reports any
    record whose stored hash no longer matches a recomputed canonical hash
    — a tenant-scoped walk (as `atlas_app` under RLS; `--tenant <uuid>` is
    needed only on a multi-tenant install) or
    a cross-tenant walk (`--all-tenants`, as `atlas_service_account`). The
    signed-OSCAL-export verify above is the complementary cryptographic,
    end-to-end check. Run the walk in every drill, and the export check
    after a real restore.
<!-- prettier-ignore-end -->

### Record the drill

Per the BCP/DR plan §10, a real restore is a continuity event and should
be recorded operationally (incident log entry; backup artifact filename

- hash; outcome) so the audit trail reflects it. A drill is not an
  incident, but recording the date and outcome of each drill gives you the
  "when did we last prove this works?" answer a diligence reviewer asks.

---

## How this maps to the BCP/DR plan

| BCP/DR plan element                                                   | This runbook                                                                                  |
| --------------------------------------------------------------------- | --------------------------------------------------------------------------------------------- |
| §5 Tier 3 backup strategy (Postgres nightly, object-store versioning) | The backup procedures above are the operator-side mechanics                                   |
| §6 Scenario B (Postgres corruption restore)                           | [Postgres restore](#postgres-restore) — same `atlas_migrate` role-correct path                |
| §6 Scenario C (object-store loss)                                     | [Object store restore](#object-store-restore) + the ledger-replay note                        |
| §6 Scenario D/E (key compromise)                                      | [Signing keys and secrets](#signing-keys-and-secrets) — separate backup, rotate-after-restore |
| §11 hardening: WAL archival                                           | Noted as not-shipped; RPO is the dump cadence                                                 |

For upgrades (pin a version, pre-upgrade checkpoint, `migrate up`,
rollback) see [Upgrade](upgrade.md). For the full self-host bring-up see
[Install](install.md).
