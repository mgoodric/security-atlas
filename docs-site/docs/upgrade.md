# Upgrade

This runbook is the operator procedure for upgrading a self-hosted
security-atlas deployment to a newer release: pin a version, take a
pre-upgrade backup checkpoint, apply migrations, verify, and roll back
if the upgrade goes wrong.

It pairs with [Backup and restore](backup-restore.md) — the checkpoint
in step 2 _is_ a backup, and the rollback path _is_ a restore. It also
operationalizes the continuity posture in the
[Business continuity & disaster recovery plan](https://github.com/mgoodric/security-atlas/blob/main/docs/governance/business-continuity.md):
an upgrade that bricks the database is a Scenario B (Postgres
corruption) event, and the recovery is the same restore-from-checkpoint
path.

<!-- prettier-ignore-start -->
!!! warning "Never upgrade without a checkpoint"
    The single rule that makes upgrades safe: **take a backup checkpoint
    before you migrate.** A forward-only migration cannot be undone in
    place; the checkpoint is the only rollback that always works.
<!-- prettier-ignore-end -->

<!-- prettier-ignore-start -->
!!! warning "The server checks its database role at start"

    `DATABASE_URL_APP` must log in as `atlas_app`; with any other role the new
    server stops. Check it before upgrading: see
    [the application connection check](install.md#upgrading-the-application-connection-is-checked).
<!-- prettier-ignore-end -->

<!-- prettier-ignore-start -->
!!! warning "Watchtower does not run migrations"

    A server that Watchtower updates can be newer than the schema. Run the
    upgrade commands yourself: see [step 3](#3-apply-the-new-release). For the
    Watchtower example, see
    [moving to a new minor or major version](https://github.com/mgoodric/security-atlas/blob/main/docs/SELF_HOSTING.md#moving-to-a-new-minor-or-major-version);
    for the edge stack, see
    [edge-deploy.md](https://github.com/mgoodric/security-atlas/blob/main/docs/operations/edge-deploy.md#upgrading-pull-the-compose-not-just-the-image).
<!-- prettier-ignore-end -->

<!-- prettier-ignore-start -->
!!! warning "OAuth clients need a role to upload controls"

    **Breaking.** Every client that uploads controls stops working until it is
    granted a role.

    A `client_credentials` token now passes the same role check as a person on
    the control upload routes:

    | Route                                   | Role the client needs                       |
    | --------------------------------------- | ------------------------------------------- |
    | `POST /v1/controls:upload-bundle`       | `admin`                                     |
    | `POST /v1/controls/imports`, `/preview` | `admin` or `grc_engineer`                   |

    No client can upload controls after the upgrade until it is granted a role,
    including one made with
    `oauth migrate-api-key`, whatever roles the old key had. Grant one to each
    client that uploads, with `DATABASE_URL` set:

    ```sh
    atlas-cli oauth grant-role <client_id> admin
    ```

    `admin` covers every route in the tenant, not only uploads. Give it only to
    a client that needs it, and take it back with
    `atlas-cli oauth revoke-role <client_id> admin`.

    The self-host bootstrap needs nothing from you: it grants its own client
    `admin` for the stock control upload and revokes it afterwards, and each run
    also takes `admin` from the clients earlier bootstrap runs made for that
    tenant, disabled ones included. Run the bootstrap from the new release,
    script and image together. On Helm, if you pin `bootstrap.image.tag`
    separately, move it to the new release as well.
    A script of your own that reuses a bootstrap client must grant the role
    itself, and the next bootstrap run revokes it.

    A bootstrap killed outright during the upload (`SIGKILL`, a lost node)
    leaves its client with `admin` until the next run. To clear it at once,
    run `atlas-cli oauth revoke-role <client_id> admin`. The client is named
    `atlas-bootstrap-controls-<first 8 characters of the tenant ID>`, with
    `-retry-<number>` appended on some installs; the query below lists it
    with its roles unless it is disabled.

This query lists active, tenant-bound clients, the roles each holds, and when
each last uploaded. It only reads. Run it with the migration role
(`DATABASE_URL`): row-level security hides the rows from the application role.
An empty upload time can also mean the audit rows were not kept.

```sql
SELECT c.bound_tenant_id AS tenant_id, c.client_id, c.name,
       ARRAY(SELECT r.role FROM user_roles r
              WHERE r.tenant_id = c.bound_tenant_id
                AND r.user_id = 'oauth_client:' || c.client_id
              ORDER BY r.role) AS roles,
       (SELECT max(d.occurred_at) FROM decision_audit_log d
         WHERE d.tenant_id = c.bound_tenant_id
           AND d.user_id = 'oauth_client:' || c.client_id
           AND d.result = 'allow'
           AND d.request_method = 'POST'
           AND d.request_path = '/v1/controls:upload-bundle') AS last_bundle_upload,
       (SELECT max(d.occurred_at) FROM decision_audit_log d
         WHERE d.tenant_id = c.bound_tenant_id
           AND d.user_id = 'oauth_client:' || c.client_id
           AND d.result = 'allow'
           AND d.request_method = 'POST'
           AND d.request_path IN ('/v1/controls/imports', '/v1/controls/imports/preview')) AS last_sheet_upload
  FROM oauth_clients c
 WHERE c.disabled_at IS NULL AND c.bound_tenant_id IS NOT NULL
 ORDER BY 1, 3;
```
<!-- prettier-ignore-end -->

---

## Before you start

| Decision                | Recommendation                                                                                                                                                                                                                     |
| ----------------------- | ---------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------- |
| **What version to run** | Pin a specific tag, not `:latest`, in production (see [Pin a version](#1-pin-a-version))                                                                                                                                           |
| **When migrations run** | **Automatically on every bring-up, fail-closed** (slice 473) — the `atlas-migrate` service runs first and the backend will not serve until it completes. You may still run them explicitly before bringing the server up (step 3). |
| **Backup checkpoint**   | Always — Postgres dump + artifact-store mirror, encrypted, offsite                                                                                                                                                                 |
| **Breaking changes**    | Read the release's `CHANGELOG.md` entry; breaking changes carry a documented upgrade path. Coming from v1.x: [Upgrading from v1.x to v2](upgrade-v1-to-v2.md)                                                                      |

!!! warning "Check store addresses in `.env`"

    The compose bundles now publish Postgres, NATS and MinIO on 127.0.0.1
    only. If a `_PORT` variable holds an address, fix it right after you update
    the checkout. Follow [Store addresses](#store-addresses).

!!! warning "Change `ATLAS_BOOTSTRAP_TOKEN`"

    Releases up to 2.1.0 wrote bootstrap credentials to the log. Set a new
    value as part of this upgrade, never while the old release runs. Follow
    [Bootstrap token](#bootstrap-token).

!!! warning "Check your super admin accounts first"

    A grant on a deactivated account stops counting. Before you apply the
    release, run the check in
    [Super admin grants on accounts that cannot sign in](#super-admin-grants-on-accounts-that-cannot-sign-in).

!!! warning "Steps to take before upgrading, listed further down"

    Do these before you apply the release:

    - [Tenant redaction rules](#tenant-redaction-rules-on-a-bundled-kind-and-version):
      fix registrations with malformed rules, or every push of that kind and
      version is refused.
    - In the same section, check tenant rules for fields the platform reads,
      such as roster and checklist fields.
    - [Export signing keys](#export-signing-with-cosign-v31): replace an Azure
      or GCP key that cannot sign with cosign v3.1.7.

!!! warning "Addresses and installer grants"

    SCIM no longer changes some addresses, a `PUT` without `active` no longer
    reactivates, and the upgrade does not repair grants. See
    [Addresses and installer grants](#addresses-and-installer-grants).

!!! warning "Finish the rollout before resetting passwords"

    Upgrading to 3.0.0, which ends sessions by version (#3285): finish
    rolling out every server and rebuild `atlas-cli` before changing or
    resetting a password. An older build does not raise the version on a
    second reset, so that person's access tokens stay valid until they expire
    (up to an hour). People who changed or reset a password before the upgrade
    sign in once more.

!!! warning "Catalog reads need a role"

    After the upgrade, `GET` under `/v1/anchors`, `/v1/frameworks`,
    `/v1/requirements`, `/v1/schemas`, `/v1/scopes` and `/v1/themes` answers
    403 to a signed-in user with no role in the tenant. Super admins and
    `client_credentials` clients are unaffected. To count such users before
    upgrading, run `scripts/dry-run-2401-roleless-users.sql` (read-only), and
    give a role to those who should keep access.

    A token exchanged from a personal API key holds its owner's roles, limited
    to the key's roles if it has any. If the owner has no role, give them one.
    If the owner's roles and the key's share none, create a new key with a role
    the owner holds.

    The 403 body says only `forbidden`; the reason is recorded in the
    `decision_audit_log` table.

!!! warning "gRPC calls now check the key's role"

    Every gRPC call now takes the same role decision as HTTP. Pushing evidence
    and `register` need `admin`, `grc_engineer` or `control_owner`; listing
    connectors needs `admin` or `grc_engineer`. An unlabelled key from
    `security-atlas-cli credentials issue` holds `grc_engineer` and works as
    before. A key bound to no user and labelled only `viewer`, `auditor` or
    free text gets `PermissionDenied`. A key bound to a user needs that user to
    hold a suitable live role within the key's labels (no labels: any of the
    user's roles). A free-text label there allows at most `control_owner`, so
    the key works only if the user holds `control_owner` or `admin`. Replace a
    refused key with one issued with `--owner-roles control_owner`. Each pushed
    record now writes its own row to `decision_audit_log`, so a bulk sender
    grows that table by one row per record.

This query lists the live keys that will no longer push evidence or register.
It only reads. Run it with the migration role (`DATABASE_URL`): row-level
security hides every key from the application role. It does not cover listing
connectors: a `control_owner` key loses that too and is not listed for it.

It needs the schema of v2.0.0 or later. From v2.0.0 or later, run it
**before** upgrading. On v1.x it stops with an error, so use the explicit
migration commands in [step 3](#3-apply-the-new-release) and run it after
`atlas-migrate` and before `up -d`, while the server is stopped. Issue
replacement keys once the new server is up.

On a native install, run it after `migrate.sh` and before you start atlas. With
Helm, Watchtower or a plain `up -d` there is no such gap: run it as soon
as the upgrade finishes. It then lists the keys that are being refused. Replace
those keys and run their connectors again.

```sql
WITH keys AS (
    SELECT k.tenant_id,
           'key_' || k.id AS key_id,
           k.label,
           k.last4,
           k.owner_roles,
           k.issued_by,
           k.last_used_at,
           ARRAY(SELECT r.role FROM user_roles r
                  WHERE r.tenant_id = k.tenant_id
                    AND r.user_id = k.issued_by::text) AS user_roles,
           -- the pushing roles the key's labels allow; free text on a
           -- user's key allows control_owner
           CASE WHEN k.issued_by IS NOT NULL AND k.owner_roles = '{}'
                THEN ARRAY['admin', 'grc_engineer', 'control_owner']
                ELSE ARRAY(SELECT l FROM unnest(k.owner_roles) l
                            WHERE l IN ('admin', 'grc_engineer', 'control_owner'))
                  || CASE WHEN k.issued_by IS NOT NULL AND NOT k.owner_roles <@
                          ARRAY['admin', 'grc_engineer', 'control_owner', 'auditor', 'viewer']
                          THEN ARRAY['control_owner'] ELSE '{}'::text[] END
           END AS push_labels
      FROM api_keys k
     WHERE k.revoked_at IS NULL
       AND (k.expires_at IS NULL OR k.expires_at > now())
       AND (k.retires_at IS NULL OR k.retires_at > now())
       -- policy-sync, personal and calendar keys could not push before either
       AND (k.purpose IS NULL OR k.purpose = 'bootstrap-recovery')
       AND NOT (k.allowed_kinds <> '{}' AND k.allowed_kinds <@ ARRAY['calendar.read.v1'])
       AND NOT k.is_admin AND NOT k.is_approver
)
SELECT tenant_id, key_id, label, last4, owner_roles, issued_by, last_used_at
  FROM keys
 WHERE CASE
         WHEN issued_by IS NULL
           THEN owner_roles <> '{}' AND push_labels = '{}'
         ELSE NOT (user_roles && push_labels
                   OR (push_labels <> '{}' AND 'admin' = ANY (user_roles)))
       END
 ORDER BY tenant_id, key_id;
```

!!! warning "3.0.0, breaking: audit-note reads and private notes"

    From 3.0.0 an auditor reads audit notes (`GET /v1/audit-notes` and
    `/v1/audit-notes/thread`) only in audit periods they are assigned to.
    This includes their own notes. Assign any auditor who should keep reading
    a period's notes. A machine token is not bound to a user and has no
    assignments, so with only the auditor role it can no longer read notes;
    use an API key bound to an assigned auditor, exchanged at
    `/oauth/token`. Only an auditor assigned to the period can post an
    `auditor_only` note there, whatever other roles they hold; anyone else
    gets 403 and posts `shared`. Notes already stored are not changed.

!!! warning "`oscal verify` needs the signer you expect"

    From 3.0.0, `atlas oscal verify` exits non-zero unless you pass `--key`, or
    both `--identity` and `--issuer`. Scripts that only check that a file is
    intact add `--skip-signer-check`. A `cosign-kms` bundle always needs `--key`,
    and a `cosign-keyless` bundle needs `--rekor-url`. See
    [Verify a signed export](audit/verify-export.md).

---

## Database passwords (existing Compose installs)

The bundled Postgres now asks for a password on every network connection. A
new install needs nothing beyond `.env`. A volume created by an earlier release
still trusts the network, because `pg_hba.conf` is written only when the volume
is created. Changing it is a step you run yourself.

**Time and downtime:** a few minutes. The app is down from step 2 until step 4
finishes. These steps replace the block in
[Apply the new release](#3-apply-the-new-release).

**1. Prepare.** Take the [checkpoint](#2-take-a-pre-upgrade-backup-checkpoint)
while still on the old release, keep a copy of `.env` outside the checkout
(`cp -p deploy/docker/.env ~/security-atlas.env.before-passwords`), then update
the checkout. In `deploy/docker/.env`:

- add `ATLAS_MIGRATE_PASSWORD=` with the output of `openssl rand -hex 32`;
- put that value in `DATABASE_URL_MIGRATE`
  (`postgres://atlas_migrate:<password>@postgres:5432/...`);
- check that `POSTGRES_PASSWORD`, `ATLAS_APP_PASSWORD` and the password in
  `DATABASE_URL_APP` are real values and that the last two match. Nothing has
  checked them until now;
- remove `POSTGRES_HOST_AUTH_METHOD=trust` if you set it.

**With an external Postgres**, still add `ATLAS_MIGRATE_PASSWORD`, with a new
value of its own, not your server's password, and leave
`DATABASE_URL_MIGRATE` as it is. If the bundle's volume is from an earlier
release, run steps 2 and 3 as well: this change covers every connection of the
bundle.

Until the new variable is set, every `docker compose` command on the new file
stops with a message naming it and touches nothing. Then build while the old
release keeps running:

<!-- dbpw-test: build -->

```sh
docker compose -f deploy/docker/docker-compose.yml --env-file deploy/docker/.env pull &&
  docker compose -f deploy/docker/docker-compose.yml --env-file deploy/docker/.env build
```

**2. Stop the app and recreate Postgres** with the new settings. The data volume
is not touched.

<!-- dbpw-test: recreate -->

```sh
docker compose -f deploy/docker/docker-compose.yml --env-file deploy/docker/.env \
  stop atlas web &&
  docker compose -f deploy/docker/docker-compose.yml --env-file deploy/docker/.env \
    up -d --no-deps --wait postgres
```

**3. Require passwords.**

<!-- dbpw-test: require -->

```sh
bash deploy/docker/require-db-passwords.sh \
  -f deploy/docker/docker-compose.yml --env-file deploy/docker/.env
```

It reads `.env` as Compose does, sets the three role passwords, saves
`pg_hba.conf` as `pg_hba.conf.before-passwords` in the volume, changes the line
`host all all all trust` to `scram-sha-256`, reloads, and checks over the
network that each role is refused without a password and accepted with it. If
that check fails it puts the file back and says so. A `pg_hba.conf` with trust
rules of your own is left alone, and nothing is changed. It is safe to run
again. With an external Postgres it sets only the bundled superuser's password.

**4. Start the new release.**

<!-- dbpw-test: start -->

```sh
docker compose -f deploy/docker/docker-compose.yml --env-file deploy/docker/.env up -d
```

If you skip step 3, `atlas-migrate` stops before changing the database and
atlas does not start: `up -d` ends with an error naming `atlas-migrate`, and
`docker compose ... logs atlas-migrate` says why.

On the bundled database, each `atlas-migrate` run also tries to log in as
`postgres` with the placeholder password, to catch a `.env` that still has it.
So the Postgres log shows one `password authentication failed for user
"postgres"` line per run, which is expected.

Anything else that connects to the published Postgres port needs a password
from now on. Commands run inside the container (`docker compose exec postgres
psql ...`) do not.

### Going back

Step 1's build replaced the old release's images, which have no version in
their name. So every way back checks out the old release and **rebuilds** it:

<!-- dbpw-test: go-back -->

```sh
docker compose -f deploy/docker/docker-compose.yml --env-file deploy/docker/.env up -d --build
```

| You are after                          | To go back                                                                                                                                                                                                                  |
| -------------------------------------- | --------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------- |
| step 1, 2 or 3, keeping the new `.env` | Check out the old release and run the block above. It works with passwords.                                                                                                                                                 |
| step 1 or 2, with the old `.env`       | Check out the old release, restore your copy of `.env` and run the block above. Nothing in the volume changed.                                                                                                              |
| step 3, with the old `.env`            | First restore the saved `pg_hba.conf` (below) while still on the new release, then as in the row above.                                                                                                                     |
| step 4                                 | If `docker compose ... logs atlas-migrate` shows that it applied migrations, do not start the old release on this database: follow [Roll back](#5-roll-back). If it says the schema was current, as in the rows for step 3. |

Going back to 2.1.0 or earlier also means moving store addresses back first:
see [Before you start the old release](#before-you-start-the-old-release).

<!-- dbpw-test: restore-hba -->

```sh
docker compose -f deploy/docker/docker-compose.yml --env-file deploy/docker/.env \
  exec -T -u postgres postgres sh -c \
  'cp "$PGDATA/pg_hba.conf.before-passwords" "$PGDATA/pg_hba.conf" &&
   psql -U postgres -c "SELECT pg_reload_conf()"'
```

**Backups.** A checkpoint is a dump of one database, so it holds no role
passwords and no `pg_hba.conf`: a restore takes those from the volume and `.env`
in use, and one taken before this change can be restored onto a new volume.
A dump taken after the upgrade also holds the newer schema, so it is not a way
back to an older release; use [Roll back](#5-roll-back). Restores across the two
releases were not rehearsed.

### Edge stack

Not rehearsed. The same steps with `docker-compose.edge.yml`,
`--env-file deploy/docker/.env.edge`, `-p security-atlas-edge`, the services
`postgres-edge`, `atlas-edge` and `web-edge`, and `DATABASE_URL_MIGRATE_EDGE`;
`pull` takes the place of `build`. Where a message names `DATABASE_URL_APP` or
`DATABASE_URL_MIGRATE`, it means the `_EDGE` variable.

`pull` moves the `:edge` tag, so keep the images you have before step 1:

```sh
for i in security-atlas security-atlas-bootstrap security-atlas-web security-atlas-oscal-bridge; do
  docker image tag "ghcr.io/mgoodric/$i:edge" "ghcr.io/mgoodric/$i:before-passwords"
done
```

To go back, put the tags back and run `up -d` on the old compose file, without
`pull`:

```sh
for i in security-atlas security-atlas-bootstrap security-atlas-web security-atlas-oscal-bridge; do
  docker image tag "ghcr.io/mgoodric/$i:before-passwords" "ghcr.io/mgoodric/$i:edge"
done
```

If Watchtower updates this stack, pause it, or it brings the new images back.

---

## 1. Pin a version

security-atlas publishes a container image to
`ghcr.io/mgoodric/security-atlas` on every release tag. For production,
pin to a **minor** tag; this gets you patches without an unattended jump
to a new minor. Move to a new minor or major version deliberately.

| Tag pattern       | Behavior                                                 | Use when                                                        |
| ----------------- | -------------------------------------------------------- | --------------------------------------------------------------- |
| `:latest`         | A breaking release installs itself, without migrations   | Never on a server that Watchtower updates                       |
| `:1.18` (minor)   | Auto-updates within `1.18.x`, never auto-jumps to `1.19` | **Recommended for production** — patches yes, new minors opt-in |
| `:1.18.0` (patch) | Fully manual; no auto-update                             | You want complete control over every upgrade                    |

Set the tag in your `.env` / compose override and keep it under version
control alongside the rest of your deployment config.

<!-- prettier-ignore-start -->
!!! note "Postgres is deliberately not auto-updated"
    In the [Watchtower auto-update pattern](https://github.com/mgoodric/security-atlas/blob/main/docs/SELF_HOSTING.md#watchtower-opt-in-auto-update-from-ghcr),
    only the `atlas` container carries the auto-update label. **Postgres
    is intentionally never auto-updated** — a major Postgres version
    bump needs a manual `pg_dump` + restore, and letting an updater
    swap the Postgres image underneath a live data volume can brick the
    database. Major Postgres upgrades are a deliberate, manual,
    checkpoint-first operation.
<!-- prettier-ignore-end -->

---

## 2. Take a pre-upgrade backup checkpoint

The Docker Compose blocks on this page work in bash and zsh. They use an
`atlas_compose` function for the bundle's compose file and env file. It lasts for
the shell session: in a new one, define it again before a command that does not
define it itself.

This is the rollback insurance. Follow [Backup and restore](backup-restore.md)
in full; the minimum checkpoint is below. It dumps Postgres, the rollback
substrate, and proves the dump complete before it counts. Note the file name it
prints: a rollback needs it.

<!-- restore-test: checkpoint -->

```sh
atlas_compose() {
  docker compose -f deploy/docker/docker-compose.yml --env-file deploy/docker/.env "$@"
}
STAMP="$(date -u +%Y-%m-%dT%H%M%SZ)"
DUMP="pre-upgrade-${STAMP}.sql.gz"
set -o pipefail

atlas_compose exec -T postgres \
  pg_dump -U postgres -d security_atlas --no-owner </dev/null \
  | gzip -c > "$DUMP" &&
gunzip -c "$DUMP" | tail -n 10 | grep 'PostgreSQL database dump complete' &&
gunzip -c "$DUMP" | grep -c '^COPY public.schema_migrations ' &&
shasum -a 256 "$DUMP" > "$DUMP.sha256" &&
echo "CHECKPOINT OK: $DUMP"
```

Then encrypt the dump and push it offsite (see Backup and restore for the
age/rclone step), and mirror the artifact store too if you run MinIO.

**Continue only if it printed `CHECKPOINT OK`.** These commands are for the
compose bundle with its own Postgres. With your own Postgres
(`DATABASE_URL_MIGRATE` points at another host), take the backup on that
server, with the
[external Postgres backup](backup-restore.md#external-postgres-backup): the
bundled `postgres` is not your database.

Confirm the checkpoint verifies (`shasum -a 256 -c ...`) **before** you
touch the running deployment. A checkpoint you have not verified is not
a checkpoint.

---

**Restore checks need `CREATEDB`.** An install created before this was added
has an `atlas_migrate` role without it, and its restore checks fail. Grant it
once, as a superuser or an admin role with `CREATEDB` that may alter it. A
recent backup taken by a build of `main` from before this change is in the old
format: a check of it fails with `restore+smoke` until the next backup replaces
it.

```sh
atlas_compose() {
  docker compose -f deploy/docker/docker-compose.yml --env-file deploy/docker/.env "$@"
}
atlas_compose exec postgres psql -U postgres -c 'ALTER ROLE atlas_migrate CREATEDB;'
```

---

## 3. Apply the new release

**Migrations run automatically, fail-closed, on every bring-up (slice
473).** The bundle ships a dedicated `atlas-migrate` service: it applies
every `migrations/sql/*.sql` not yet recorded in the `schema_migrations`
ledger, in a single transaction per file, as the `atlas_migrate` role
(`BYPASSRLS`, no superuser). It is idempotent (an already-current
database applies nothing and exits 0) and **fail-closed** — a failing
migration exits non-zero naming the file, and the `atlas` backend, gated
on `atlas-migrate` via `service_completed_successfully`, **does not
serve** against a partial schema.

A Watchtower-driven image update does not run this step. Watchtower only
updates running containers unless `WATCHTOWER_INCLUDE_STOPPED` is set, and
`atlas-migrate` has exited, so a server it updates can be newer than the
schema. After such an update, run the upgrade commands yourself.

**Upgrading across the session-revocation migrations (`20261390` to `20261392`):
stop every running `atlas` replica first, on Compose, Helm and native installs.** A replica
still on the old release keeps returning session cookie values and writing them
to the audit log, and the tokens it issues are not ended when their session is.

- **Compose:** both blocks below stop `atlas` and `web` before the new release
  starts.
- **Helm:** a plain `helm upgrade` rolls, and migrates while old pods still
  serve. Follow [Upgrade order with Helm](#upgrade-order-with-helm).

This upgrade also ends every server-side session, so users sign in again.
Scripts that approve AI drafts, mappings, imports or remaps, or write mappings,
with a token from an API key, a machine client or a command-line login are now
refused; do those in the web app. So are scripts that confirm AI proposals.

Scripts that change access or sign-in settings, turn Allow self-approval on or
off, set the bundle gate to advisory or move it off `mandatory_tests`, or save
cloud LLM routing, with a command-line login or a machine client are now refused; do those in the web app.
Cloud LLM routing has no web page: send that request with the token of a password
or single-sign-on login.

`POST /auth/logout` now ends the session. On an install with several tenants a
script that calls it must send `X-Tenant-Id` naming the session's home tenant:
without the header it gets 400, and with another tenant 404.

A volume created by an earlier release first needs
[Database passwords](#database-passwords-existing-compose-installs), which
replaces the block below.

The compose bundle builds the security-atlas images from your checkout, so
update the checkout first and build: `pull` alone refreshes only the
third-party images, and `up -d` without a build keeps the images it already
built. Updating the checkout also updates the compose file, which is
how you get a service a release adds (such as `oscal-bridge`, which makes
audit export work on the bundle). Then set
[the export signing key](install.md#set-the-export-signing-key).

The first `up` with a release that changes the `postgres` healthcheck recreates
that container once, with a short database restart, and keeps its data volume.

You can simply bring the stack up and let the migrate step run. The block
updates the checkout to the release you are moving to (to move to a tag, use
`git fetch --tags && git checkout vX.Y.Z` in place of `git pull`), pulls the
third-party images, rebuilds, stops `atlas` and `web`, and brings the stack up:
`atlas-migrate` applies pending migrations first, and `atlas` waits for it to
complete, then serves. If a command fails, the ones after it do not run.

```sh
atlas_compose() {
  docker compose -f deploy/docker/docker-compose.yml --env-file deploy/docker/.env "$@"
}

git pull &&
  atlas_compose pull &&
  atlas_compose build &&
  atlas_compose stop atlas web &&
  atlas_compose up -d
```

If it fails after `stop`, `atlas` and `web` stay down. Do not start the old
release again on this database. If `up -d` does not return, press Ctrl-C.
`atlas_compose logs atlas-migrate` shows `FATAL` if a migration stopped. Fix
what it names and run `atlas_compose up -d`, or [roll back](#5-roll-back).

For a controlled production upgrade you may still apply migrations
**explicitly before** the server takes traffic — same idempotent runner,
just invoked on its own. The block updates the checkout (to move to a tag,
use `git fetch --tags && git checkout vX.Y.Z` in place of `git pull`), pulls
and rebuilds the images, stops the application so the schema does not change
under live traffic, applies the forward migrations with the `atlas-migrate`
one-shot, and brings the new server up. `up -d` names no service: naming one
would skip any service the release added. If a command fails, the ones after
it do not run.

```sh
atlas_compose() {
  docker compose -f deploy/docker/docker-compose.yml --env-file deploy/docker/.env "$@"
}

git pull &&
  atlas_compose pull &&
  atlas_compose build &&
  atlas_compose stop atlas web &&
  atlas_compose run --rm atlas-migrate &&
  atlas_compose up -d
```

Run `atlas-migrate` and `up -d` back to back, as the block does, and freeze no
audit period between them. From v1.x, leave `&& atlas_compose up -d` off the block,
run the read-only [key query](#before-you-start), then run `atlas_compose up -d`.
Some migrations record a cutover instant that later reads pin against, such
as evidence routing (`evidence_routing_cutover`, #2924, and
`evidence_routing_kind_cutover`, #2973). A period frozen after the migration
but before the new binary serves is read as frozen after the cutover, so it
can gain records the old binary never showed it. Stopping `atlas`
first keeps the window closed.

<!-- prettier-ignore-start -->
!!! note "Migration mechanism — reconciling the guidance"
    The migration runner for the bundle is the dedicated, always-run
    `atlas-migrate` service (slice 473): it ledgers each file in
    `schema_migrations` and is safe to re-run, runs on every bring-up,
    and **fail-closed gates the backend** so a bad migration cannot let
    a newer binary serve a stale schema. Earlier docs referred to the
    `atlas-bootstrap` one-shot as the migration runner — that step now
    does seed / SCF import / control upload only (first-boot), and the
    migrate step is its own service. The platform binary still does NOT
    expose a `migrate` subcommand (this reconciles the slice-464
    SELF_HOSTING migrate-command drift). If you drive a bare Postgres
    outside the bundle, `just migrate-up` runs the same
    `deploy/docker/bootstrap/migrate.sh` ledgered runner.
<!-- prettier-ignore-end -->

**Authorization-code redemption can answer 503.** `POST /oauth/token` now looks
up only so many codes at once, to bound its database load. When it is that busy,
a request waits briefly and is then told `temporarily_unavailable`: try again,
and start sign-in again if the retry gets `invalid_grant`. Nothing needs setting.
See
[Token endpoint limits](api-authentication.md#token-endpoint-limits).

### Duplicate email addresses

A tenant holds one account per email address, whatever the letter case
(#3312). If an older install has two accounts in one tenant whose addresses
differ only in case, migration `20261357000000` stops and the upgrade does not
go through. It changes no account. You can find and resolve them before any
downtime: the list and the SQL below work while the old release still serves.
The steps here are for Docker Compose. With Helm, follow
[Upgrade order with Helm](#upgrade-order-with-helm), which uses steps 2, 4 and 5
below.

1. After building the new release's images (`atlas_compose build`), list them
   (read-only, every tenant):

   ```sh
   atlas_compose() {
     docker compose -f deploy/docker/docker-compose.yml --env-file deploy/docker/.env "$@"
   }
   atlas_compose run --rm --no-deps --entrypoint atlas-cli atlas-bootstrap users duplicate-emails
   ```

   Without Docker, run `atlas-cli users duplicate-emails` with `DATABASE_URL`
   set to the `atlas_migrate` connection. The `SIGN-IN` column shows how each
   account is used (`sso`, `scim`, `password`, `super_admin`).

2. For each address, keep the account the person signs in with. If the only
   administrator signs in with SSO, keep that account. Give every
   other account of that address a different one. The command below adds the
   account's own id, so two changed accounts cannot collide, and prints the
   new address:

   ```sh
   atlas_compose() {
     docker compose -f deploy/docker/docker-compose.yml --env-file deploy/docker/.env "$@"
   }
   atlas_compose exec -T postgres psql -U atlas_migrate -d security_atlas \
     -v ON_ERROR_STOP=1 -v id='<USER ID from the list>' <<'SQL'
   UPDATE users SET email = email || '.duplicate-' || id, updated_at = now()
    WHERE id = :'id' RETURNING email;
   SQL
   ```

   **If you changed the seeded Default Administrator**, the account whose id is
   `c0000000-0000-4000-8000-000000000001`, sign in with the new address the
   command printed. The new release's bootstrap writes that account only when
   it first creates it, so `ATLAS_DEFAULT_USER_EMAIL` does not need to change
   for the upgrade. If you run the old release's bootstrap again, also after a
   rollback, set it to the new address first. Never set it to the address of
   the other account. Otherwise changing it is optional and keeps the sign-in
   hints right; this applies to the chart value `bootstrap.defaultUserEmail`
   too.

3. Run the list again until it prints `no duplicate email addresses`. Until
   `atlas` stops, a sign-in or SCIM update can put an old address back, so
   [stop it](#3-apply-the-new-release) (`atlas_compose stop atlas web`), run the list
   once more, then upgrade. If the migration stops, do not start the old release on
   that database: resolve the duplicate and run `atlas_compose up -d`, or
   [roll back](#5-roll-back).

4. Once the server is up, give the account you kept the roles it needs, under
   **Admin, Users** (**Add user**, or **Assign user to tenant**), and super
   admin under **Admin, Super admins** (`/admin/super-admins`; the link is hidden
   when there is one tenant) if the other account had it. If the only
   administrator is an account you changed, sign in with it under its new
   address to do this.

5. Then remove the other account, because changing its address did not end its
   access: under **Admin, Users**, **Revoke roles** with remove membership
   ticked. This disables it and revokes its sessions and API keys. Nothing it
   owns moves to the kept account.

If your identity provider still sends the old address for an account you
changed, its next sign-in for that account is refused, and so is a SCIM `PUT`
with the old address unless it deactivates the account. Remove that identity at
the provider, or keep that account instead.

### Upgrade order with Helm

The `-migrate` Job runs before the new pods, while the old pods still serve.
Upgrade in this order.

**1. While the old release serves, resolve
[duplicate email addresses](#duplicate-email-addresses).** Start a pod from the
new release's bootstrap image and list them. Use your namespace, your release
tag, and `secrets.existingSecret` if you set one (otherwise
`<fullname>-secrets`):

```sh
kubectl -n security-atlas apply -f - <<'EOF'
apiVersion: v1
kind: Pod
metadata:
  name: atlas-dbtool
spec:
  restartPolicy: Never
  automountServiceAccountToken: false
  containers:
    - name: dbtool
      image: ghcr.io/mgoodric/security-atlas-bootstrap:<NEW RELEASE TAG>
      command: ["sleep", "3600"]
      env:
        - name: DATABASE_URL
          valueFrom:
            secretKeyRef:
              name: security-atlas-secrets
              key: DATABASE_URL_MIGRATE
EOF
kubectl -n security-atlas wait --for=condition=Ready --timeout=5m pod/atlas-dbtool
kubectl -n security-atlas exec atlas-dbtool -- atlas-cli users duplicate-emails
```

Change an account's address (step 2 of
[Duplicate email addresses](#duplicate-email-addresses)) with:

```sh
kubectl -n security-atlas exec -i atlas-dbtool -- sh -c \
  '. /bootstrap/pg-conn.sh; pg_conn_split; psql "$PSQL_URL" -v ON_ERROR_STOP=1 -v id="$1"' \
  sh '<USER ID from the list>' <<'SQL'
UPDATE users SET email = email || '.duplicate-' || id, updated_at = now()
 WHERE id = :'id' RETURNING email;
SQL
```

**2. Scale atlas to 0** and wait until the second command lists no pod. Remove
any autoscaler of your own on that Deployment first.

```sh
kubectl -n security-atlas scale deployment <fullname>-atlas --replicas=0
kubectl -n security-atlas get pods \
  -l app.kubernetes.io/instance=<release>,app.kubernetes.io/component=atlas
```

**3. Run the list once more.** Until atlas stopped, a sign-in or SCIM update
could put an old address back. Continue when it prints
`no duplicate email addresses`.

```sh
kubectl -n security-atlas exec atlas-dbtool -- atlas-cli users duplicate-emails
```

The pod stops after an hour. If it has, delete it and create it again with the
commands in step 1.

**4. Upgrade.** Delete the pod (`kubectl -n security-atlas delete pod
atlas-dbtool`) and run `helm upgrade`, which sets `atlas.replicaCount` again.
If it reports a conflict on `.spec.replicas` (Helm 4 server-side apply,
after the `kubectl scale`), add `--force-conflicts`. Then follow steps 4 and 5 under
[Duplicate email addresses](#duplicate-email-addresses).

**If the migration stops**, `helm upgrade` fails and atlas stays at 0. The
migration that stops on duplicates, `20261357000000`, runs before the
session-revocation migrations (`20261390` to `20261392`). Those must run with no
old replica serving, so **do not scale the old release back up on that
database**. Create the pod again, resolve the duplicates it lists, and run
`helm upgrade` again, or [roll back](#5-roll-back). Do not use
`--rollback-on-failure` (`--atomic` in Helm 3) or `helm rollback` for this
upgrade: both bring the old pods back.

---

## 4. Verify the upgrade

The block checks, in order:

1. Health is green on the new version: `{"status":"ok","db":"ok"}`.
2. The checkout is the version you pinned (the bundle's binaries report `dev`).
3. RLS policies are intact after the migration.
4. A signed OSCAL export still verifies, which proves the data behind an export
   survived the migration intact (see Backup and restore, drill). First click
   "Export OSCAL bundle" on a frozen period in the web app, and put the saved
   file in the repo root (`chmod 644`). Replace `<file>` with its name. Expect
   `OK`, `SIGNER NOT CHECKED`. A `cosign-kms` bundle also needs `--key`, exactly
   the key reference recorded in the bundle; the output is then
   `OK: ... verifies`, not `SIGNER NOT CHECKED`. A `cosign-keyless` bundle that
   records a Rekor address also needs `--rekor-url` with your Rekor address.
5. Controls left on a previous SCF release's anchors (see below).

```sh
atlas_compose() {
  docker compose -f deploy/docker/docker-compose.yml --env-file deploy/docker/.env "$@"
}

curl -fsS http://localhost:8080/health

git describe --tags

atlas_compose exec -T postgres psql -U atlas_migrate -d security_atlas \
  -c "select count(*) from pg_policies where schemaname = 'public';" </dev/null

atlas_compose run --rm --no-deps -T -v "$PWD:/bundle:ro" \
  --entrypoint atlas-cli atlas-bootstrap oscal verify --skip-signer-check /bundle/<file>.json </dev/null

atlas_compose logs atlas-bootstrap | grep -e 'controls rebound=' -e 'control needs re-anchoring'
```

**When the release ships a new SCF catalog.** An imported SCF release is
frozen, so a changed catalog arrives under a new release label with new
anchor rows. The SCF import then moves each control to the new release's
anchor only if that anchor has the same code and the same title.

Every other control stays on its old anchor and earns no framework credit
until you re-anchor it. Each one is logged as
`control needs re-anchoring ... anchor=<code>@<old release>: <note>`. The note
says where the concept went, for example
`IAC-21 -> IAC-10 in test-2026.3 (concept)`. Re-anchor each listed control:
edit its bundle's `scf_anchor_id` and re-upload it, or re-anchor it in the
app.

**Connector control-id defaults follow the catalog (#1976).** The SCF 2026.3
remap changed the default `control_id` five connectors stamp on their records:

| Connector | Flag                  | Old default  | New default  |
| --------- | --------------------- | ------------ | ------------ |
| AWS       | `--control-id`        | `scf:CRY-04` | `scf:CRY-07` |
| Azure     | `--storage-control`   | `scf:CRY-04` | `scf:CRY-07` |
| Azure     | `--keyvault-control`  | `scf:CRY-09` | `scf:CRY-10` |
| GCP       | `--bucket-control-id` | `scf:CRY-04` | `scf:CRY-07` |
| k8s       | `--secret-control`    | `scf:CRY-01` | `scf:CRY-02` |

The follow-up to the SCF 2026.3 DCH remap (#2387) moved one more default:

| Connector | Flag                     | Old default  | New default  |
| --------- | ------------------------ | ------------ | ------------ |
| Slack     | `--retention-control-id` | `scf:DCH-04` | `scf:DCH-27` |

`DCH-04` still names a real control in 2026.3 (Data & Asset Classification),
but a retention record belongs on `DCH-27` Media & Data Retention. The
`slack.retention_settings.v1` default SCF anchors are now `DCH-27` only. An
install that already registered that schema keeps its stored anchors, because
the boot import skips a kind and version that is already present.

The SCF NET anchor review (#2396) moved one more default:

| Connector | Flag               | Old default  | New default  |
| --------- | ------------------ | ------------ | ------------ |
| k8s       | `--netpol-control` | `scf:NET-03` | `scf:NET-06` |

A NetworkPolicy coverage record is evidence of segmentation between workloads,
which is `NET-06` Network Segmentation (macrosegmentation), not `NET-03`
Boundary Protection. The `k8s.networkpolicy_coverage.v1` default SCF anchors
are now `NET-06`, `NET-02`. The Azure `--nsg-control` and `--firewall-control`
defaults stay `scf:NET-03`; the `azure.nsg_rules.v1` default anchors gain
`NET-06` (`NET-03`, `NET-06`, `NET-02`). As above, an install that already
registered either schema keeps its stored anchors. To keep NetworkPolicy
records on the old code, pass `--netpol-control scf:NET-03`.

ISO A.8.22 no longer maps to the stock `soc2_cc6_6_boundary_protection` (NET-03) control. It reports as uncovered until a control is anchored on NET-06.

The stock `network_segmentation_default_deny` control (#2648) is anchored on
`NET-06`, so ISO A.8.22 and PCI 1.4.1 are covered again once the bootstrap
has uploaded it. Since #2745 the k8s `--netpol-control` default is that
control's bundle id, so NetworkPolicy records link to it on default flags. An
install that passes `--netpol-control scf:NET-06` explicitly keeps storing a
free-form reference; drop the flag to link the stock control.

#2745 also changes the per-namespace NetworkPolicy verdict: a namespace now
passes only when it has default-deny for both ingress and egress. A namespace
with default-deny in one direction only, which passed before, now fails with a
reason naming the open direction.

A connector run on its defaults picks up the new code when you upgrade it. If
you pass one of these flags with the old value, by hand or in a scheduler or
manifest, change it to the new code: in SCF 2026.3 the old code names a
different control. Evidence keeps the `control_id` it was pushed with, because
the ledger is append-only, so records from before and after the change sit
under different codes. Nothing joins the two histories for you; carrying
evidence across the change is a manual step.

**Bundled crosswalks converge on boot.** On every bring-up the bootstrap
re-imports the bundled SOC 2 crosswalk, then every other bundled crosswalk
under `data/crosswalks/` (HIPAA, ISO 27001, PCI DSS, NIST CSF) whose framework
this install already imported. A framework you never imported is skipped, so
boot never adds one you did not choose. Each re-import is the same
`catalog import-crosswalk` you would run by hand. A frozen framework version
keeps its stored requirement text, and an edge the bundled file no longer
lists is retired, which is how edges move off a retired SCF anchor after a
remap. Boot prints one line per framework and one line per retired edge:

```sh
atlas_compose() {
  docker compose -f deploy/docker/docker-compose.yml --env-file deploy/docker/.env "$@"
}
atlas_compose logs atlas-bootstrap | grep -e 'converge framework=' -e 'warning: converge'
```

A crosswalk that fails to converge prints a warning and boot carries on. Fix
the cause, then re-run `catalog import-crosswalk` on that file.

The re-import keeps edges another source wrote: approved SCF remaps, a
crosswalk imported from a file with a different name, workbook imports, and
every tenant's overlay edges. Two kinds of hand-made edge are retired when the
bundled file does not list them:

- **Edges written before #1971**, which recorded no source. They include the
  stale bundled anchors this convergence exists to move. They also include
  edges from your own crosswalk if you imported it before that release.
- **Edges from a bundled file you edited in place**, such as a changed
  `data/crosswalks/iso27001-2022.yaml`. Its edges share the bundled file's
  source, so the shipped file replaces them on the next boot.

Import your custom crosswalk under its own filename (for example
`data/crosswalks/iso27001-2022-acme.yaml`, or a path outside that directory)
so boot never retires its edges. A retired edge keeps its row and its tier
history, and re-importing your file restores it.

If `/health` reports `db` not-ok, or the version is wrong, or a verify
fails, treat the upgrade as failed and roll back.

### Rego modules that use `graph.reachable_paths`

That built-in is no longer available to Rego evidence queries. A control whose
module uses it can no longer be evaluated: it keeps its last state and is
listed under **Evaluation failed** in needs-attention. The server log line that
shows it contains `undefined function graph.reachable_paths`. Rewrite the
module without it and upload the new bundle version.

### Drift after upgrading to failed-evaluation marking

Drift snapshots no longer count a control as passing once its evidence has
expired. The first snapshot after the upgrade can therefore show such controls
as flipped out. Earlier snapshots are not changed.

### Role changes and removed memberships

Three behaviours change. Finish rolling out every server before you remove or
restore members: an older server records no removal, and its assign leaves an
existing one in place.

- Editing a user's roles writes only the difference. Before, every role was
  rewritten as manual, so a role that came from an identity provider group
  stayed after the user left the group.
- A removed membership stays removed. SCIM `active: true` no longer re-enables
  it; assign the user again to restore it. Assign needs a role and that role is
  manual. If groups should govern the user's roles, see
  [Put a role back under its group](tenant-membership.md#put-a-role-back-under-its-group).
- Assigning or revoking in a tenant that does not exist returns 404.

A SCIM update after which an account can no longer sign in, where it could
before, is a deactivation whatever `active` says: the account's sessions and API
keys are revoked, and it is refused with 409 for the last super admin who can
sign in. This applies to a removed membership that was restored by SQL without
clearing the removal. For an account restored that way, do not follow the 409
message's hint: assign the user again, or run the "after the upgrade" form under
[Super admin grants on accounts that cannot sign in](#super-admin-grants-on-accounts-that-cannot-sign-in).

Migration `20261394000000` marks the memberships that are disabled but still
`active` as removed. It cannot mark a removed membership that SCIM has since
deactivated, and it cannot tell which members were removed and then re-enabled.
Check your SCIM-managed members under **Admin → Users** against the people you
removed. For each person you removed and have not deliberately restored, run
**Revoke roles** with **Also remove their membership** again, even if the
account already shows as disabled. That records the removal.

Roles already turned manual by an earlier edit are not converted back. This
read-only query lists manual roles that a group also granted. Run it as the
migration role (`DATABASE_URL`): under the application role, row-level security
returns no rows.

```sql
SELECT DISTINCT ur.tenant_id, ur.user_id, u.email, ur.role,
       EXISTS (SELECT 1 FROM user_role_group_sources s
                WHERE s.tenant_id = ur.tenant_id AND s.user_id = ur.user_id
                  AND s.role = ur.role) AS group_source_recorded
  FROM user_roles ur
  JOIN group_role_audit_log a USING (tenant_id, user_id, role)
  LEFT JOIN users u ON u.tenant_id = ur.tenant_id AND u.id::text = ur.user_id
 WHERE ur.origin = 'manual' AND a.change = 'grant'
 ORDER BY group_source_recorded, u.email;
```

Look first at rows where `group_source_recorded` is false: no group source is
on record for the role. The person may have left the group, or no sign-in or
group sync has recorded it again since the role turned manual.

Some may have been granted by hand on purpose. To put one back under its group,
follow [Put a role back under its group](tenant-membership.md#put-a-role-back-under-its-group).

---

### Super admin grants on accounts that cannot sign in

A super admin grant now counts only while the account holding it can sign in:
`status` is `active` and `active` is true. This also applies when the person
signs in through their account in another tenant. If the only grant sits on a
deactivated account, the install has no working super admin after this
upgrade, even where one worked before.

**Before upgrading**, list every grant and the state of its account. With the
bundled database:

```bash
atlas_compose() {
  docker compose -f deploy/docker/docker-compose.yml --env-file deploy/docker/.env "$@"
}
atlas_compose exec postgres psql -U atlas_migrate -d security_atlas
```

With an external database, connect `psql` to it as `atlas_migrate`.

```sql
SELECT sa.user_id AS id, u.tenant_id, u.email, u.status, u.active
  FROM super_admins sa LEFT JOIN users u ON u.id = sa.user_id;
```

A grant counts only on a row with `status` of `active` and `active` true. If no
row has both, nobody will be able to act as super admin. atlas also logs a
warning at startup when that is so.

Either restore an account that already holds a grant, using its `id` from the
list. Use the form that matches the database. Use the second form if `users` has
the column `membership_removed_at`. If you are not sure, try it first: without
the column it fails and changes nothing.

**Before the upgrade**, or after an upgrade that stopped at a migration:

```sql
BEGIN;
WITH changed AS (
  UPDATE users SET status = 'active', active = true, updated_at = now()
   WHERE id = '<id>' AND id IN (SELECT user_id FROM super_admins)
  RETURNING id, tenant_id
)
INSERT INTO super_admin_audit_log
  (action, target_user_id, actor_user_id, actor_tenant_id, payload_json)
SELECT 'super_admin_grant', id, id, tenant_id,
       '{"cause": "operator_sql", "change": "account_restored", "actor_is_target": true}'
  FROM changed;
COMMIT;
```

**After the upgrade has completed.** This form also clears the record that an
admin removed the membership. Without that, a later SCIM update disables the
account again:

```sql
BEGIN;
WITH changed AS (
  UPDATE users SET status = 'active', active = true, membership_removed_at = NULL,
         updated_at = now()
   WHERE id = '<id>' AND id IN (SELECT user_id FROM super_admins)
  RETURNING id, tenant_id
)
INSERT INTO super_admin_audit_log
  (action, target_user_id, actor_user_id, actor_tenant_id, payload_json)
SELECT 'super_admin_grant', id, id, tenant_id,
       '{"cause": "operator_sql", "change": "account_restored", "actor_is_target": true}'
  FROM changed;
COMMIT;
```

or grant super admin to an account that already works. Find its `id`:

```sql
SELECT id, tenant_id, email FROM users
 WHERE lower(email) = lower('you@example.com') AND status = 'active' AND active;
```

```sql
BEGIN;
WITH changed AS (
  INSERT INTO super_admins (user_id, granted_via)
  SELECT id, 'manual_grant' FROM users
   WHERE id = '<id>' AND status = 'active' AND active
  ON CONFLICT (user_id) DO NOTHING
  RETURNING user_id
)
INSERT INTO super_admin_audit_log
  (action, target_user_id, actor_user_id, actor_tenant_id, payload_json)
SELECT 'super_admin_grant', u.id, u.id, u.tenant_id,
       '{"cause": "operator_sql", "change": "granted", "actor_is_target": true}'
  FROM changed JOIN users u ON u.id = changed.user_id;
COMMIT;
```

No user runs these statements, so the audit row names the account itself as the
actor and says so in its payload.

The person must still be able to sign in: restoring the row does not restore
an account that was removed at your identity provider. In that case grant super
admin to an account that can sign in.

Then sign in again. An install that was upgraded while already in this state
recovers with the same steps, using the form for after the upgrade.

Also changed:

- Granting super admin to a missing account answers 404, and to an account that
  cannot sign in 409.
- Demoting the last super admin who can sign in answers 409, even when other
  grants exist on deactivated accounts.
- SCIM refuses (409) to deactivate the last super admin who can sign in. The
  person stays active. Grant super admin to someone else, then deactivate them
  again or retry the failed task in your identity provider. Each refusal is
  recorded in the SCIM audit log and logged as a warning. The in-app
  notification goes to super admins who can sign in, which at a refusal is only
  the account being deactivated, so do not wait for it: watch the log.
- SCIM reactivating an account ends a grant it still holds, unless no other
  super admin can sign in. Grant it again if it is needed.

### Addresses and installer grants

SCIM can no longer change the address of an account it did not create, or of
one that holds the `admin` or `super_admin` role, however the role was granted
(403, and nothing else in that request is applied). The exception is a request
that sets `active` to `false`: it is applied whatever address it names, answers
200 with the stored `userName`, and the address stays; a request that gives no
name then keeps the stored name too. No screen or API changes an address in
this release. For an account SCIM created, you can remove the role, let the IdP
rename it and grant the role again.

Two other changes to what your IdP sends:

- a `PUT` without `userName`, or with an empty one, now answers 400, unless it
  sets `active` to `false`: then it is applied and the address stays;
- a `PUT` without `active` no longer reactivates a deactivated account. An IdP
  that relied on that must send `"active": true`.

A SCIM group mapped to `admin` still grants and removes that role; see
[Linking users that SCIM provisioned](oidc-setup.md#linking-users-that-scim-provisioned).

The upgrade does not repair missing or misplaced installer grants. Check for
them with this read-only query, connected as `atlas_migrate`. A role that
row-level security applies to can return no rows when there are findings.

```sql
WITH seed(id) AS (VALUES ('c0000000-0000-4000-8000-000000000001'::uuid)),
findings AS (
    SELECT r.user_id, 'admin from the installer on another account' AS finding
      FROM user_roles r, seed
     WHERE r.granted_by = 'system:bootstrap_seed' AND r.user_id <> seed.id::text
    UNION ALL
    SELECT s.user_id::text, 'first-install super_admin on another account'
      FROM super_admins s, seed
     WHERE s.granted_via = 'bootstrap_first_install' AND s.user_id <> seed.id
       AND NOT EXISTS (SELECT 1 FROM user_roles r
                        WHERE r.user_id = s.user_id::text
                          AND r.granted_by = 'system:bootstrap_first_install')
    UNION ALL
    SELECT u.id::text, 'default account without admin'
      FROM users u JOIN seed ON seed.id = u.id
     WHERE NOT EXISTS (SELECT 1 FROM user_roles r
                        WHERE r.tenant_id = u.tenant_id AND r.user_id = u.id::text
                          AND r.role = 'admin')
    UNION ALL
    SELECT u.id::text, 'default account without super_admin'
      FROM users u JOIN seed ON seed.id = u.id
     WHERE NOT EXISTS (SELECT 1 FROM super_admins s WHERE s.user_id = u.id)
)
SELECT u.tenant_id, f.user_id, u.email, f.finding
  FROM findings f LEFT JOIN users u ON u.id::text = f.user_id
 ORDER BY f.finding, f.user_id;
```

A row is something to check, not necessarily a fault: you may have removed a
grant from the default account yourself.

### Reserved `idempotency_key` prefix

Evidence pushes, imports and attestations whose `idempotency_key` starts with
`mcp-proposal:` are now refused (400 over REST, with code
`reserved_idempotency_key` on push and import; `InvalidArgument` over gRPC). The prefix belongs to records written by
confirmed MCP proposals. No bundled connector or SDK generates it. A record
with this prefix still queued in the push stream at upgrade is dropped with a
warning in the server log. A refusal row in `evidence_audit_log` is also
written on a best-effort basis.

Stored records are not changed. A pending evidence proposal confirms as
before. If a record already exists under its key, confirm adopts it only when
it holds what the proposal writes, after the kind's redaction rules; otherwise
confirm is refused (409 `idempotency_mismatch`, or an earlier check such as
`observed_at_skew`). Reject that proposal and file it again. When the proposal
names no `observed_at`, a record that otherwise matches is adopted whatever its
`observed_at`.

To review records already stored under the prefix, run as the database owner:

```sql
SELECT r.tenant_id, r.id, r.idempotency_key, r.ingested_at,
       r.provenance->>'credential_id' AS written_by, p.state AS proposal_state,
       p.human_approver, p.applied_subject
FROM evidence_records r
LEFT JOIN mcp_write_proposals p
  ON p.tenant_id = r.tenant_id
 AND r.idempotency_key = 'mcp-proposal:' || p.id::text
WHERE r.idempotency_key LIKE 'mcp-proposal:%'
ORDER BY r.tenant_id, r.ingested_at;
```

The query lists every record under the prefix, including the legitimate record
of each confirmed evidence proposal. Such a record usually has
`proposal_state` `applied`, `applied_subject` equal to its `id`, and
`written_by` equal to `human_approver`. Look into a row where any of these
differs, where `proposal_state` is empty (no such proposal), or where the
proposal was rejected or withdrawn. A pending proposal can have a record left
by an interrupted confirm; confirm now checks its content.

The upgrade does not re-check past confirmations, and a row that looks usual
does not show that its content is what was approved. To verify one, compare the
record in `evidence_records` with the proposal's `tool_input` in
`mcp_write_proposals`. Fields covered by the kind's redaction rules are stored
as `<<REDACTED>>`; look into that marker in any other field.

### Tenant redaction rules on a bundled kind and version

A tenant could register an evidence kind and version with `x-redaction-rules`
before any release bundled it. Upgrading to a release that bundles the same kind
and version made the bundled schema replace the tenant's registration at the next
restart, including its rules, so later pushes were stored unredacted and no
error was raised. This affects releases from v1.18.0 to v2.1.0; 3.0.0 carries
the fix. v1.18.0, v1.20.0, v1.21.0 and v2.0.0 each bundled new kinds or
versions, and 3.0.0 adds `manual.attestation.v1` 1.4.0.

Now the rules applied are the union of the tenant's and the bundled ones. A rule
replaces the whole value it names, so where one rule names a field and another
names something inside it, the outer one wins. The bundled schema still validates
the payload. Rules belong to one version: they do not carry over to a later
version of the kind.

Stored records cannot be changed. The evidence detail page,
`GET /v1/evidence/{id}` and proposal responses hide the matched values from now
on, but the ledger, database backups and anything already copied out of them
still hold them. With NATS ingestion, the stream also keeps the records as they
were pushed, before redaction, for up to 7 days by default. Rotate any secret that was stored. Pushing an affected record
again under its old `idempotency_key` now returns 409, because the redacted
content differs from the stored content.

To find affected tenants and records, run as `atlas_migrate`. The queries only
read, and print no payload values. The first lists registrations whose rules a
bundled schema hid:

```sql
BEGIN TRANSACTION READ ONLY;

SELECT t.tenant_id, t.kind, t.semver,
       t.schema_json->'x-redaction-rules' AS tenant_rules,
       g.schema_json->'x-redaction-rules' AS bundled_rules,
       g.created_at AS hidden_since, t.created_at AS registered_at
FROM evidence_kind_schemas t
JOIN evidence_kind_schemas g
  ON g.tenant_id IS NULL AND g.kind = t.kind AND g.semver = t.semver
WHERE t.tenant_id IS NOT NULL
  AND t.schema_json ? 'x-redaction-rules'
  AND t.schema_json->'x-redaction-rules' <> '[]'::jsonb
  AND NOT COALESCE(g.schema_json->'x-redaction-rules', '[]'::jsonb)
          @> (t.schema_json->'x-redaction-rules')
ORDER BY 1, 2, 3;
```

The second lists records that still hold a value one of those rules names:

```sql
WITH rules AS (
  SELECT t.tenant_id, t.kind, t.semver, r.rule,
         CASE WHEN r.rule ~ '^\$(\.([^.\[\]]+(\[\*\])*|(\[\*\])+))+$' THEN
           replace(
             regexp_replace(
               replace(replace(r.rule, '\', '\\'), '"', '\"'),
               '\.([^.\[]+)', '."\1"', 'g'),
             '.[', '[')::jsonpath
         END AS path
  FROM evidence_kind_schemas t
  JOIN evidence_kind_schemas g
    ON g.tenant_id IS NULL AND g.kind = t.kind AND g.semver = t.semver
  CROSS JOIN LATERAL jsonb_array_elements_text(
    CASE WHEN jsonb_typeof(t.schema_json->'x-redaction-rules') = 'array'
         THEN t.schema_json->'x-redaction-rules' ELSE '[]'::jsonb END
  ) AS r(rule)
  WHERE t.tenant_id IS NOT NULL
)
SELECT e.tenant_id, e.id AS record_id, e.evidence_kind, e.schema_version,
       e.ingested_at, array_agg(DISTINCT x.rule) AS unredacted_rules
FROM rules x
JOIN evidence_records e
  ON e.tenant_id = x.tenant_id AND e.evidence_kind = x.kind
 AND e.schema_version = x.semver
WHERE EXISTS (
  SELECT 1 FROM jsonb_path_query(e.payload, x.path, '{}', true) AS v
  WHERE v <> '"<<REDACTED>>"'::jsonb
)
GROUP BY e.tenant_id, e.id, e.evidence_kind, e.schema_version, e.ingested_at
ORDER BY e.tenant_id, e.ingested_at;

-- Registrations with malformed rules: fix these before upgrading.
SELECT t.tenant_id, t.kind, t.semver,
       t.schema_json->'x-redaction-rules' AS malformed_rules
FROM evidence_kind_schemas t
WHERE t.tenant_id IS NOT NULL
  AND CASE jsonb_typeof(t.schema_json->'x-redaction-rules')
        WHEN 'null' THEN false
        WHEN 'array' THEN EXISTS (
          SELECT 1
          FROM jsonb_array_elements(t.schema_json->'x-redaction-rules') AS r(v)
          WHERE jsonb_typeof(r.v) <> 'string'
             OR (r.v #>> '{}') !~ '^\$(\.([^.\[\]]+(\[\*\])*|(\[\*\])+))+$')
        ELSE t.schema_json ? 'x-redaction-rules'
      END
ORDER BY 1, 2, 3;

COMMIT;
```

The second query can list a record whose payload has an array where a rule
expects an object, or the reverse; check such a row by hand.
It skips a rule that is not a valid path, or rules that are not an array. The
first query still lists those registrations: check their records by hand.

The third query lists every tenant registration whose rules the platform cannot
apply. From the upgrade, every push of such a kind and version is refused. A
tenant-only kind was already refused as unknown, so nothing was stored for it. A
registered version cannot be registered again, so as `atlas_migrate` set the
rules to valid ones (`$.field`, `$.parent.child`, `$.items[*].field`). The
UPDATE replaces the whole list of rules, so include every rule that was already
valid, or it is dropped:

```sql
UPDATE evidence_kind_schemas
SET schema_json = jsonb_set(schema_json, '{x-redaction-rules}', '["$.field"]')
WHERE tenant_id = '<tenant_id>' AND kind = '<kind>' AND semver = '<semver>';
```

Where a bundled schema hid such a registration, records already stored may hold
the values its rules meant to hide.

Rules that were being ignored apply again from the upgrade, including to fields
the platform itself reads. Control evaluations, HRIS roster sync
(`source_hris`, `worker_id`, `employment_status`, `work_email`) and personnel
security checklists (`checklist_id`) then see `<<REDACTED>>` in a covered field.
For example, a rule on `worker_id` makes roster sync treat every worker from one
source as the same person. Check the first query's `tenant_rules` for such
fields before upgrading. A tenant rule on `worker_id` or `checklist_id` now
applies and can break roster or checklist matching.

With NATS ingestion, the personnel security subscriber reads
`hris.worker_lifecycle.v1` records from the stream before redaction, so a rule
on the worker id or work email does not apply to what it stores in the
checklist tables.

A push is now refused with 503 (`schema_registry_unavailable`), or gRPC
`Unavailable`, when the registry cannot be read, and nothing is stored. The
server log line `ingest: redaction lookup failed`, `schema lookup failed` or
`schema read failed` gives the cause. With NATS ingestion (`NATS_URL` set) the
push has already been accepted, so the pusher sees no error: the consumer
redelivers the record until the read succeeds.

A push of a kind and version whose stored schema has a malformed
`x-redaction-rules`, or no longer compiles, is refused with 422
(`schema_unusable`), or gRPC `FailedPrecondition`, and is not retried. With
NATS ingestion the record is dropped, and the receipt status and
`evidence_audit_log` show `rejected_schema_unusable` with the cause. SQL cannot
find schemas that no longer compile; watch for that decision after the upgrade.
Registering a schema with malformed rules is now refused (400).

### Withheld evidence payloads

`GET /v1/evidence/{id}` and the evidence detail page apply the kind's current
redaction rules before showing a payload. When the rules cannot be applied,
for example because the record names no kind or schema version, they are not
registered, the lookup fails, or the stored payload cannot be parsed or
redacted, the record is returned with `payload: null` and
`payload_withheld: "payload withheld: its redaction rules could not be applied"`. The stored
record is not changed. The server log line `controldetail: evidence payload
withheld` gives the cause. Registering a missing kind and version, or fixing a
failed lookup, shows the payload again.

### Proposal payloads and schema refusals

`GET /v1/mcp/write-proposals`, `GET /v1/mcp/write-proposals/{id}`, the filing,
confirm, reject and withdraw responses and the approval page redact
`tool_input.payload` under the kind's current rules, or return it as `null` with
`payload_withheld` when the rules cannot be applied. The rationale of an
`update_control_state` proposal is returned as filed. Fields a tool does not take,
on proposals filed before they were refused, show as `<<REDACTED>>` or are
withheld. A review that withholds a payload has no `version`, so confirm
refuses it (400) and the approval page does not offer approval. Reading the
proposal again once the rules can be applied returns a version. Approving still
applies the stored proposal. A pending
proposal whose evidence kind is no longer registered can be rejected or
withdrawn, even when a record exists under its key. When that record matches
the proposal outside its payload, or the proposal's input can no longer be
built into a record, the record stays in the ledger, and the server log and the
decision's audit row (`recorded_evidence_id`) name it.

A payload a schema refuses is now described by field path and rule, for example
`at '/status': enum: want one of [open closed]`, in push responses, confirm
responses, server logs and `evidence_audit_log.reason_code`. The refused value,
and the names of properties the schema does not take, are no longer repeated.
Where a schema accepts arbitrary property names, the path can include a name the
sender chose, so do not put secrets in property names.
Clients that parsed the earlier message text need updating.

Audit rows written before the upgrade are not rewritten. Their `reason_code`
can still quote refused values, so treat it and older server logs as holding
evidence content.

### Framework version references

Creating a framework scope or an audit period, and setting a CSF profile
selection, now require a framework version or requirement your organisation can
see. Rows already stored are not changed. To list any that point at a version or
requirement owned by a different organisation, run this read-only report as the
migration role (the app role cannot see every tenant and gets an error):

```bash
psql "$DATABASE_URL" -v ON_ERROR_STOP=1 -f scripts/report-framework-version-references.sql
```

With Docker Compose, pass the script on stdin:

```bash
atlas_compose() {
  docker compose -f deploy/docker/docker-compose.yml --env-file deploy/docker/.env "$@"
}
atlas_compose exec -T postgres psql -U atlas_migrate -d security_atlas -v ON_ERROR_STOP=1 \
  < scripts/report-framework-version-references.sql
```

No rows means none were found in the tables the script lists. Such a row also stops the owning organisation's
framework version from being deleted while a scope or audit period holds it.

### Bootstrap token

Releases v1.0.0 to v2.1.0 wrote bootstrap credentials to the log, from v1.6.0
the `ATLAS_BOOTSTRAP_TOKEN` value among them. It is an admin API key with no
expiry, and `credentials revoke` and `credentials rotate` are not enough: the
next start registers the configured value again.

The new value is a random one (`openssl rand -hex 32`), or `none` to turn the
token off. **Set it only for the new release.** An older release logs a new
value too, and releases up to 2.1.0 take `none` as a real token.

**First**, restrict or clear the logs that hold the old value: the atlas server
log, the `atlas-bootstrap` container log or the bootstrap and migrate Job logs,
and whatever collects them. Stop `deploy/atlas-startup-watcher` if you run it,
which posts the token to its Discord channel.

**Then** set the value for your install type.

Compose:

1. Run the simple block of [step 3](#3-apply-the-new-release) without its last
   line, `atlas_compose up -d` (and without the `&&` before it).
2. Edit `ATLAS_BOOTSTRAP_TOKEN` in `deploy/docker/.env`.
3. Run `atlas_compose up -d`. For a later change, `atlas_compose up -d` is
   enough (`restart` does not re-read `.env`).

The edge stack (`docker-compose.edge.yml`) runs published images: use `pull`
where these steps build, with that stack's compose file, env file and
project name. `up -d` without `pull` recreates the old release.

Helm with `secrets.bootstrapToken`:

1. Follow [Upgrade order with Helm](#upgrade-order-with-helm).
2. Set `secrets.bootstrapToken` on its `helm upgrade`.

Helm with your own Secret:

1. Follow [Upgrade order with Helm](#upgrade-order-with-helm) up to the point
   where atlas is scaled to 0.
2. Edit `ATLAS_BOOTSTRAP_TOKEN` in your Secret.
3. Run the `helm upgrade`. For a later change, edit the Secret and run
   `kubectl -n security-atlas rollout restart deployment/<fullname>-atlas`.

Native:

1. Stop the old server.
2. Set `ATLAS_BOOTSTRAP_TOKEN`, and `ATLAS_BOOTSTRAP_TENANT` if you set a
   token, in `atlas.env`, then source the file again.
3. Migrate and start the new release, as in
   [Native upgrades](install-native.md#upgrades).

**Afterwards:**

- Update scripts that used the old token; they stop working.
- Under Admin > API keys, revoke any key you do not recognise, in every tenant
  if the install ran a 1.x release.
- Change the default user's password if the watcher posted it.
- Read the audit log for evidence you did not push.
- With `none`, `--reset-bootstrap` has no bootstrap token to use until you set
  a real one; another admin API key or a super admin JWT also works.

### Store addresses

The compose bundles now publish Postgres, NATS and MinIO on 127.0.0.1 only.
The change is in the compose file; a new image alone does not make it.

If a `_PORT` variable in `.env` holds an address
(`POSTGRES_PORT=127.0.0.1:5432`), the new compose file is refused with
`invalid IP address: 127.0.0.1:127.0.0.1`, by `config`, `up`, `pull`, `build`,
`stop` and `down` among others. Fix it right after you update the checkout,
before any other compose command:

1. Update the checkout.
2. Move the address to the `_BIND` variable and leave the number in `_PORT`
   (`POSTGRES_BIND=127.0.0.1`, `POSTGRES_PORT=5432`). `NATS_PORT` and
   `NATS_MONITOR_PORT` share `NATS_BIND`; `MINIO_PORT` uses `MINIO_BIND` and
   `MINIO_CONSOLE_PORT` uses `MINIO_CONSOLE_BIND`. In the edge stack the names
   start with `EDGE_`.
3. Continue with the upgrade. Do not run `up` with the old compose file after
   step 2: it does not read `_BIND`, so it would publish that store on every
   interface.

If `WEB_PORT` holds an address, also set `ATLAS_PUBLIC_BASE_URL`: atlas builds
its default public URL from `WEB_PORT`.

If another machine must reach a store, including browser downloads from the
bundled MinIO, set its `_BIND` variable. Use a private address, not `0.0.0.0`,
for Postgres and NATS. NATS asks for no password.

### Single sign-on in the web app

The web app now signs people in through a saved identity provider, so the
redirect URI has to be the **web app's** address,
`https://<web-app-host>/auth/oidc/callback`. If yours names atlas's own
address, change it in two places:

1. at the identity provider, in the application's redirect URIs;
2. in atlas, in **Redirect URI** under `/admin/sso`.

The **Continue with SSO** button appears on the sign-in page by itself once an
identity provider is saved, and fails until both are changed. Upgrade web and
atlas together: web forwards the two sign-in paths and atlas finishes the
sign-in.

The Compose files pass `ATLAS_OIDC_SECRET_KEY`, `ATLAS_OIDC_STATE_KEY`,
`ATLAS_OIDC_ALLOW_PRIVATE_ISSUERS` and `ATLAS_OIDC_LOCAL_MODE` to atlas. Check
the values in `.env` before you start the new release: a malformed one stops the
server.

If you roll back, put the old redirect URI back in both places. See
[Connect an external identity provider](oidc-setup.md).

---

## 5. Roll back

A failed upgrade rolls back by restoring the checkpoint from step 2 into a
second database and swapping the two by name. Forward migrations are not
reversible in place.

**These commands are for the compose bundle with its own Postgres.** With your
own Postgres, restore on that server with
[External Postgres — restore](backup-restore.md#external-postgres-restore), with
`DUMP` set to your checkpoint (not rehearsed as a rollback). That block keeps
the upgraded database as `security_atlas_before_restore`, not
`security_atlas_upgraded`: use that name wherever this section says the other,
and run its `psql` commands on your server as `ADMIN_USER`. The edge stack has other service, file
and project names: on a host that runs both, the commands below act on the
**bundle**.

**Not rehearsed:** Helm, your own Postgres and the edge stack. The MinIO and
NATS stores are **not** rolled back, and that was not tested either.

**What you give up:**

- Anything written since the checkpoint, evidence included, is then only in
  `security_atlas_upgraded`.
- Access removed since the checkpoint comes back: revoked API keys, removed or
  deactivated users and withdrawn roles are valid again. So are old passwords that
  were changed since then, sessions that were live at the checkpoint and ended
  since, and super admin grants removed since then.

**In order:**

1. If `up -d` does not return after a stopped migration, press Ctrl-C
   (`atlas_compose logs atlas-migrate` shows `FATAL` if it stopped).
2. Put another random value in `ATLAS_BOOTSTRAP_TOKEN`: the old release logs
   whatever is set, and releases up to 2.1.0 take `none` as an admin key.
3. Restore the database ([below](#restore-the-database)).
4. If you go back to the old compose file, move store addresses back to
   `_PORT` ([below](#before-you-start-the-old-release)).
5. Make the server unreachable for users, at your proxy or firewall, and keep
   it so until the access removals in step 6 are made. A host firewall such as
   `ufw` may not block Docker's published ports. Start the old release, and
   check that you can sign in and see your data.
6. Make the access removals again (see What you give up,
   above) and set a fresh token when you
   next upgrade.
7. Much later, drop the upgraded database.

### Restore the database

You need disk space for both databases. Set `DUMP` to
your checkpoint; if you encrypted it and removed the local file, fetch and
decrypt it first.

<!-- restore-test: rollback-restore -->

```sh
atlas_compose() {
  docker compose -f deploy/docker/docker-compose.yml --env-file deploy/docker/.env "$@"
}
DUMP="pre-upgrade-STAMP.sql.gz"
set -o pipefail

shasum -a 256 -c "$DUMP.sha256" &&
gunzip -c "$DUMP" | tail -n 10 | grep 'PostgreSQL database dump complete' &&
gunzip -c "$DUMP" | grep -c '^COPY public.schema_migrations ' &&
atlas_compose stop atlas web atlas-migrate atlas-bootstrap &&
atlas_compose exec -T postgres psql -U postgres -d postgres -v ON_ERROR_STOP=1 \
  -c 'DROP DATABASE IF EXISTS atlas_restore;' -c 'CREATE DATABASE atlas_restore;' </dev/null &&
atlas_compose exec -T postgres psql -U postgres -d atlas_restore -v ON_ERROR_STOP=1 \
  < migrations/bootstrap/01-roles.sql &&
gunzip -c "$DUMP" \
  | atlas_compose exec -T postgres psql -U atlas_migrate -d atlas_restore -v ON_ERROR_STOP=1 >/dev/null &&
atlas_compose exec -T postgres psql -U postgres -d postgres -v ON_ERROR_STOP=1 \
  -c "SELECT pg_terminate_backend(pid, 5000) FROM pg_stat_activity WHERE datname = 'security_atlas';" \
  -c 'ALTER DATABASE security_atlas RENAME TO security_atlas_upgraded; ALTER DATABASE atlas_restore RENAME TO security_atlas;' </dev/null &&
echo "RESTORE COMPLETE"
```

**Continue only if it printed `RESTORE COMPLETE`.**

| What you see                                                    | What to do                                                                                                                       |
| --------------------------------------------------------------- | -------------------------------------------------------------------------------------------------------------------------------- |
| `RESTORE COMPLETE`, once                                        | Do not run the block again. Go on to the next step.                                                                              |
| An error before `RESTORE COMPLETE` ever appeared                | `security_atlas` is still the upgraded database. Fix what the error names and run the block again. Do not start the old release. |
| It stops after the checksum's `OK` with no error, or prints `0` | The dump is empty, incomplete or from another database. Use another checkpoint.                                                  |
| `is being accessed by other users`                              | Stop that client and run the block again.                                                                                        |
| `security_atlas_upgraded` `already exists`                      | A swap has already happened, in this rollback or an earlier one. **Drop nothing yet.** Compare with your checkpoint, below.      |

To tell which rollback the swap belongs to, compare the newest migration in
`security_atlas` with the one in your checkpoint:

```sh
atlas_compose() {
  docker compose -f deploy/docker/docker-compose.yml --env-file deploy/docker/.env "$@"
}
DUMP="pre-upgrade-STAMP.sql.gz"
atlas_compose exec -T postgres psql -U postgres -d security_atlas -tA \
  -c 'select max(filename) from schema_migrations;' </dev/null
gunzip -c "$DUMP" | sed -n '/^COPY public\.schema_migrations /,/^\\\.$/p' \
  | cut -f1 | grep '\.sql$' | sort | tail -n 1
```

If they match, `security_atlas` is already restored: go on (if the upgrade added
no migration, or stopped at its first one, this cannot tell: find out before you
change anything). If `security_atlas` is newer, rename the old database and run
the restore block again. In any other case, change nothing and find out first.

```sh
atlas_compose() {
  docker compose -f deploy/docker/docker-compose.yml --env-file deploy/docker/.env "$@"
}
atlas_compose exec -T postgres psql -U postgres -d postgres -v ON_ERROR_STOP=1 \
  -c 'ALTER DATABASE security_atlas_upgraded RENAME TO security_atlas_upgraded_old;' </dev/null
```

### Before you start the old release

If you go back to the old compose file, it ignores `_BIND` and publishes the
stores on every interface. Keep them private by putting the address in `_PORT`
(`POSTGRES_PORT=127.0.0.1:5432`, and the same for `NATS_PORT`,
`NATS_MONITOR_PORT`, `MINIO_PORT` and `MINIO_CONSOLE_PORT`; `EDGE_` names in the
edge stack). Make that change now, after
the restore and before the next block: the new compose file refuses an address
in `_PORT`.

The block goes back to the release you came from. The bundle builds `atlas` and
`web` from the checkout, so this is what brings the old release back (if you run
published images instead, re-pin the previous tag). `--remove-orphans` also
removes services the old release does not have, and containers from your own
extra compose file unless the `atlas_compose` function names it. Replace
`vPREVIOUS` with that release's tag. The last line verifies health, as in step 4;
if `atlas` is still starting, repeat it in a minute.

```sh
atlas_compose() {
  docker compose -f deploy/docker/docker-compose.yml --env-file deploy/docker/.env "$@"
}

git checkout vPREVIOUS &&
atlas_compose pull &&
atlas_compose up -d --build --remove-orphans

curl -fsS http://localhost:8080/health
```

### Restore verification after a restore

After a rollback, the old release may log `restore-verification failed` once,
with `backup: artifact not found`. The server's own backups are files in the
`atlas-data` volume, which a database rollback does not touch. The newer
release took a backup of its own, and retention, which keeps one file a day,
deleted the earlier one that the restored database still records as its
newest. v2.1.0 checks that record as it starts, before its first backup has
finished. Reproduced going from 2.1.0 to 3.0.0 and back on one day: the next
line was `backup succeeded`, which gives the check a file again. It runs
again after `ATLAS_BACKUP_VERIFY_INTERVAL` (24 hours unless set), or when the
server restarts. This says nothing about the dump you restored from. Look
further if `backup succeeded` does not follow, or the failure repeats.

### Drop the upgraded database, later

Drop it only after you have signed in, seen your data, and copied out anything
you need from after the checkpoint. **This cannot be undone.**

```sh
atlas_compose() {
  docker compose -f deploy/docker/docker-compose.yml --env-file deploy/docker/.env "$@"
}
atlas_compose exec -T postgres psql -U postgres -d postgres \
  -c 'DROP DATABASE security_atlas_upgraded;' </dev/null
```

**Helm** (not rehearsed). Do not use `helm rollback`. Scale atlas to 0 and
restore the checkpoint into a new, empty database: restoring over the upgraded
one does not work. Apply `migrations/bootstrap/01-roles.sql` to it first (on
managed Postgres, see the ownership statement in
[Native install](install-native.md#step-1-create-the-database-and-roles)). Then
`helm upgrade` to the previous chart version and image tag. With
`secrets.bootstrapToken`, do not reuse the previous values' token, which was
logged: set a new random one. With your own Secret, edit it first.

<!-- prettier-ignore-start -->
!!! danger "Never restore over the upgraded database"
    `psql` reports errors, exits 0 and keeps the new schema and data. Restore
    into a second database and swap the names, as above.
<!-- prettier-ignore-end -->

Record the failed upgrade and the rollback in your operational log per
the [BCP/DR plan §10](https://github.com/mgoodric/security-atlas/blob/main/docs/governance/business-continuity.md)
— a rollback is a continuity event.

---

## Export signing with cosign v3.1

**Breaking change.** This applies if you sign OSCAL exports with `cosign-kms` or
`cosign-keyless`. Signing now needs cosign v3.1.7 or later; cosign v3.0.6 is
for verifying old bundles only. An older security-atlas cannot sign with cosign
v3.1.7 (`must specify --bundle`), so follow this order. `cosign-keyless` was not
tried against a live Sigstore.

Keys that cannot sign with cosign v3.1.7, from cosign's source code (not tried
live):

| Your signing key       | Switch to                              |
| ---------------------- | -------------------------------------- |
| Azure RSA-3072 or 4096 | Azure EC P-256                         |
| GCP RSA-4096 SHA-512   | GCP EC P-256 or RSA-2048 (PKCS#1 v1.5) |

An Azure RSA-2048 key can sign with cosign v3.1.7, but what cosign v3.0.6 signs
with any Azure RSA key does not verify with v3.1.7. Switch it to EC P-256 too,
or stop exporting with it until after step 2. Keep every old key so that earlier
bundles can still be checked.

1. **Before you upgrade, replace a key** named above.
2. **Upgrade security-atlas and cosign together.** Do not sign exports between
   the two. With `cosign-keyless` and a private Sigstore, check that your
   trusted root holds the Rekor public key: when cosign can load a trusted root,
   v3.1.7 checks the finished bundle against it after the Rekor upload, so
   signing fails without that key. Verifying a keyless export now needs the
   trusted root: run `cosign initialize` against your Sigstore.
3. **Run `atlas oscal config-check --probe`** after the upgrade.
4. **Give auditors the new
   [`verify-export.sh`](audit/verify-export.md).** With cosign v3.1.7, a P-384 or
   P-521 key signs with SHA-384 or SHA-512, and the old script can refuse those
   good bundles. An older `atlas oscal verify` can too. The new ones verify
   bundles from before and after the upgrade, except an RSA key under 2048 bits
   used with SHA-384 or SHA-512. For some signatures the script also needs
   `openssl`.
5. **Keyless exports from earlier releases:** sign them again. From the source
   (not run), they recorded no identity or issuer, and `atlas oscal verify`
   refuses them.
6. **Azure RSA keys only:** bundles signed with cosign v3.1.3 or older do not
   verify with v3.1.7. Either export those periods again with cosign v3.1.7 and
   an RSA-2048 or EC P-256 key, or check them with cosign v3.0.6 and the Azure
   key reference. That second way needs the Key Vault key permissions `get` and
   `verify`, and can still refuse a few good bundles. See
   [Verify a signed OSCAL export](audit/verify-export.md).

---

## Major Postgres version upgrades

A **minor** Postgres patch (e.g. `16.4` → `16.5`) is an image bump
handled by re-pulling. A **major** Postgres upgrade (e.g. `16` → `17`)
is **not** an in-place image swap — the on-disk data format differs
between major versions. The path below was **not rehearsed**:

1. Stop `atlas` and `web` (`atlas_compose stop atlas web`), then take the checkpoint
   (step 2) and wait for `CHECKPOINT OK`.
2. Bring the stack down with `atlas_compose down`, **without `-v`**: `-v` also deletes
   the MinIO files and the signing keys. Keep the old Postgres volume, and give
   the new version a new, empty one (rename `pg-data` in the compose file, both
   at the `postgres` service and under `volumes:`).
3. Change the Postgres image to the new major version, then restore as in
   [Postgres restore](backup-restore.md#postgres-restore), with `DUMP` set to
   your checkpoint.
4. Run `atlas_compose up -d` and verify (step 4).
5. Remove the old volume only after you have signed in and seen your data.

This is the dump-and-restore the self-host guide refers to when it says
Postgres is deliberately not auto-updated. Plan it as a maintenance
window, not an unattended update.

---

## See also

- [Backup and restore](backup-restore.md) — the checkpoint and rollback substrate
- [Install](install.md) — the self-host bring-up this upgrades
- [BCP/DR plan](https://github.com/mgoodric/security-atlas/blob/main/docs/governance/business-continuity.md) — RTO/RPO tiers and restore scenarios
