# Install — self-host quickstart

<!-- prettier-ignore-start -->
!!! info "What you'll learn"

    - Prerequisites for a single-VM self-host
    - How to bring the platform up with one `just` command
    - How to confirm it is healthy and sign in
<!-- prettier-ignore-end -->

The `deploy/docker/docker-compose.yml` bundle is the **whole platform on
one host**: Postgres 16, NATS JetStream, MinIO, the `atlas` server, the
OSCAL bridge for audit exports, and the Next.js frontend. On first boot a one-shot `atlas-bootstrap`
container applies migrations, seeds the default tenant + scope cell +
local user, imports the SCF catalog, and uploads the 65 stock control
bundles.

No container runtime on the host? Follow the
[native install](install-native.md) instead: Go, Postgres 16 and Node,
no Docker.

## Prerequisites

| Requirement             | Version                                                  |
| ----------------------- | -------------------------------------------------------- |
| Docker Engine           | 24+                                                      |
| `docker compose` plugin | included with current Docker Engine                      |
| `git`                   | any current version                                      |
| VM size                 | 4 vCPU / 16 GB RAM is comfortable for the bundled stack  |
| Disk                    | 20 GB available — Postgres + MinIO live in named volumes |

For phase 3 of [First audit](first-audit.md) you will also want an AWS
account where you can create a read-only IAM role; not required to bring
the bundle up.

## Step 1 — clone and configure

```sh
git clone https://github.com/mgoodric/security-atlas.git
cd security-atlas

cp deploy/docker/.env.example deploy/docker/.env
${EDITOR:-vi} deploy/docker/.env
```

At minimum, set strong values for every `CHANGE_ME` in `.env`:

| Variable                      | How to generate                                              |
| ----------------------------- | ------------------------------------------------------------ |
| `POSTGRES_PASSWORD`           | `openssl rand -hex 24`                                       |
| `ATLAS_APP_PASSWORD`          | `openssl rand -hex 24`                                       |
| `ATLAS_MIGRATE_PASSWORD`      | `openssl rand -hex 24`                                       |
| `MINIO_ROOT_PASSWORD`         | `openssl rand -hex 24`                                       |
| `BEARER_HASH_KEY`             | `openssl rand -hex 32` (32-byte key for token hashes)        |
| `ATLAS_BOOTSTRAP_TOKEN`       | `openssl rand -hex 32` (legacy fixed-token admin credential) |
| `ATLAS_DEFAULT_USER_EMAIL`    | the email you will sign in with                              |
| `ATLAS_DEFAULT_USER_PASSWORD` | the password you will sign in with                           |

Put `ATLAS_APP_PASSWORD` into `DATABASE_URL_APP` and `ATLAS_MIGRATE_PASSWORD`
into `DATABASE_URL_MIGRATE`, in place of their `CHANGE_ME`.

Also set `OSCAL_SIGNING_KEY` before you hand any audit export to an
auditor; see [Set the export signing key](#set-the-export-signing-key).

## Step 2 — bring it up

```sh
just self-host-up      # builds images on first run, then `up -d`
just self-host-logs    # follow boot logs; Ctrl-C after "bootstrap complete"
```

First boot pulls Postgres / NATS / MinIO and builds the security-atlas images — budget
~5 minutes on a mid-size VM, longer on a cold Docker cache. The
`atlas-bootstrap` container exits 0 when seeding is done; the `atlas` and
`web` services start once it has.

## Step 3 — confirm it is live and ready

```sh
curl -fsS http://localhost:8080/health
# {"status":"ok","db":"ok"}

curl -fsS http://localhost:8080/ready
# {"status":"ready","db":"ok"}
```

Use `/health` as the liveness probe: it answers whether the atlas HTTP
process is serving and stays 200 during transient Postgres warm-up, with
`"db":"degraded"` in the body when the DB ping fails. The compose bundle
and `atlas-bootstrap` intentionally poll `/health` so a database warm-up
blip does not restart-loop atlas.

Use `/ready` for traffic routing: load balancers and k8s readiness gates
should stop sending traffic when it returns non-2xx. In v1 it checks
Postgres, because authenticated API traffic depends on DB access for
tenancy, authorization inputs, feature flags, and handlers.

If `/health` or `/ready` is not 200 after a few minutes, the failure is
almost always visible in the bootstrap logs:

```sh
docker compose -f deploy/docker/docker-compose.yml logs atlas-bootstrap
docker compose -f deploy/docker/docker-compose.yml logs atlas
```

## Step 4 — sign in

Open <http://localhost:3000> and sign in with the
`ATLAS_DEFAULT_USER_EMAIL` / `ATLAS_DEFAULT_USER_PASSWORD` from your
`.env`. This is **local mode** — no external IdP required for first
sign-in. OIDC is a later configuration step, not a prerequisite.

<!-- prettier-ignore-start -->
!!! info "Locked out?"

    Sign in with the email and password above. The bootstrap admin token (the
    `ATLAS_BOOTSTRAP_TOKEN` you configured) and `--reset-bootstrap` recovery
    keys are API keys: they do not sign in to the web app. The token is never
    written to the logs. Until someone has signed
    in, it is also in `${ATLAS_DATA_DIR}/bootstrap-token`
    (mode 0600). If you are locked out,
    [set the password on the server](#change-reset-or-recover-a-password)
    (from release 3.0.0). See also
    [Troubleshooting → First-time login](troubleshooting/first-login.md).
<!-- prettier-ignore-end -->

## Set the export signing key

A frozen audit period exports as a signed OSCAL bundle, with nothing else
to set up. The **Export OSCAL bundle** button on the audit periods page
saves one `.json` file. The `oscal-bridge` service builds the documents; it is
reachable only inside the compose network.

`OSCAL_SIGNING_KEY` in `.env` is the ed25519 key that signs each bundle:
64 hex characters (a 32-byte seed) or 128 (a full private key).

```sh
openssl rand -hex 32    # put the output in .env as OSCAL_SIGNING_KEY=...
docker compose -f deploy/docker/docker-compose.yml --env-file deploy/docker/.env up -d atlas
```

Keep a copy in your secret manager. A value in any other form disables
export: atlas logs `oscal signer: ...` at boot and the export returns 404.

**If you leave it unset**, atlas generates a new key every time it starts.
This matters for bundles you hand to an auditor:

- Each bundle still verifies on its own, because it carries the public key
  it was signed with. That shows the file is internally consistent.
- It does not show the file came from you. Anyone who edits a bundle can
  sign it again with their own key, and you have no lasting key to tell
  the two apart.
- Bundles exported before and after a restart carry different keys.

**With it set**, every export from the web app or the HTTP API carries the
same public key. (`atlas-cli oscal-export` ignores this variable and signs
with a one-off key.) Give that key to
your auditor separately from the bundle (read it from any export with
`jq -r .signature.public_key <file>`), and have them pass it to
`atlas oscal verify --key`.
Setting a key later does not re-sign earlier bundles; export them again.

To check a saved file, run from the repo root, with the file in the
current directory:

```sh
docker compose -f deploy/docker/docker-compose.yml --env-file deploy/docker/.env \
  run --rm --no-deps -v "$PWD:/bundle:ro" \
  --entrypoint atlas-cli atlas-bootstrap oscal verify --key <public key> /bundle/<file>.json
```

Without `--key` the command exits non-zero and says the signer was not
checked; `--skip-signer-check` accepts that, when you only want to know the
file is intact.

The container runs as a non-root user, so the file must be world-readable
(`chmod 644 <file>.json`). See [Verify a signed export](audit/verify-export.md).

## Invite a second person

You do not need an identity provider to add a colleague or an auditor.

1. Sign in as an admin and open **Admin → Users**.
2. Under **Invite a person**, enter their name, email and role, then
   choose **Create invite**.
3. Copy the link and send it to them yourself. It is shown once. If SMTP
   and `ATLAS_PUBLIC_BASE_URL` are [configured](configuration.md#email-smtp-notification-channel),
   you can also have it emailed. Set that URL to the address they reach,
   not `localhost`.
4. They open the link, choose a password of 12 to 128 characters that is
   not their email address, and are signed in with that role.

If your install has more than one tenant, give them the tenant ID too:
they need it to sign in again after the first time.

A link works once and expires after seven days. It also ends for good if the
admin who created or last reissued it stops being an active admin: making
them an admin again does not bring it back, but a current admin can reissue
it, which makes a new link. Pending invites are listed on the same page,
where you can cancel one or reissue it; reissuing stops the old link. The
list marks an invite whose link no longer works. Inviting an email that
already has an account is refused and changes nothing on that account.

Only a signed-in admin of the organisation can invite, not an API key or a
machine client. A super admin who has switched into another organisation has
no account there and cannot invite people to it; an admin of that
organisation has to.

The link is built from the address in your browser, so open the web app at
the address your colleague can reach before you create it. If your
organisation requires SSO, clear **Allow local invites**. That also stops
links already sent. Local accounts have no multi-factor sign-in; for that
use [SSO](oidc-setup.md), which stays the recommended route for larger
teams.

## Change, reset or recover a password

These apply to local accounts. People who sign in only through SSO manage
their password at the identity provider.

**Change your own.** Open **Settings**, and under **Profile → Change
password** give the current password and the new one. Do this for the first
admin right after the first sign-in. Editing
`ATLAS_DEFAULT_USER_PASSWORD` in `.env` afterwards does **not** change the
password: the account is seeded once.

**Someone forgot theirs.** An admin opens **Admin → Users**, chooses
**Reset password** from that person's row menu, and sends them the link. It
works once, expires after 24 hours, and replaces any earlier reset link. The
admin never sees the new password. Only an admin of the same tenant can do
this, not for their own account, and only a super-admin can do it for a
super-admin.

A change or reset ends the person's other signed-in sessions. API keys they hold
keep working, and can still be exchanged for tokens that act as that person.
If the account was compromised, revoke the keys too.

**The only admin is locked out.** On the host, set the password directly in
the database. Type it at the prompt, so that it stays out of your shell
history:

```sh
read -rs NEW_PASSWORD
printf '%s\n' "$NEW_PASSWORD" |
  docker compose -f deploy/docker/docker-compose.yml run --rm --no-deps -T \
    --entrypoint atlas-cli atlas-bootstrap \
    users reset-password --email admin@example.com
unset NEW_PASSWORD
```

Add `--tenant-id <uuid>` if the install has more than one tenant. Without
Docker, run `atlas-cli users reset-password` with `DATABASE_URL` set to the
`atlas_migrate` connection. Rebuild first after an upgrade
(`docker compose ... build atlas-bootstrap`), so that the image has the
command.

Reset links need the server to have `DATABASE_URL` (the `atlas_migrate`
connection) as well as `DATABASE_URL_APP`. The shipped compose file and the
Helm chart both set it.

On a Helm install, run the locked-out-admin command from a machine that can
reach the database. The release archive names it `security-atlas-cli`; inside
the `security-atlas-cli` and `security-atlas-bootstrap` images it is
`atlas-cli`. Set `DATABASE_URL` to the `atlas_migrate` connection, which the
chart's Secret holds under `DATABASE_URL_MIGRATE`. The command reads the new
password from stdin with no prompt, so pipe it in with `read -rs`:

```sh
read -rs NEW_PASSWORD
printf '%s\n' "$NEW_PASSWORD" |
  security-atlas-cli users reset-password --email admin@example.com
unset NEW_PASSWORD
```

## Upgrading: the application connection is checked

The server now refuses to run unless `DATABASE_URL_APP` logs in as `atlas_app`
(`NOSUPERUSER NOBYPASSRLS`), and refuses a `DATABASE_URL_APP` identical to
`DATABASE_URL`. The shipped compose files and the chart's defaults already
comply. If you connect the application as `postgres`, `atlas_migrate` or a role
of your own, switch it to `atlas_app` before you upgrade. This includes a Helm
install with another `postgres.appUser`: the migrations grant to `atlas_app` by
name. With the chart's own Secret, remove the override in the same upgrade (the
chart README has the steps). IAM logins and short-lived database users are
refused too: the check is on the role's name, so membership of `atlas_app` is
not enough.

When `DATABASE_URL` is set, a refused `atlas_app` login, as on a first start
before its password is set, is retried while the server runs. Without
`DATABASE_URL` the server loads stored credentials over the application login,
so a refused login makes it exit. A database that cannot be reached at start
also makes it exit, as before. Keep a restart policy on the server.

## Upgrading a Helm install

With the chart's own Secret, default credentials are generated: read them
from it (chart README, "Default credentials"). The chart needs images newer than release 2.1.0; its default tag is its
`appVersion` (chart README, "Which releases the defaults work with"). An install with
several atlas replicas must create the
[signing-key Secret](https://github.com/mgoodric/security-atlas/blob/main/deploy/helm/README.md#oauth-signing-key)
before upgrading, or the chart refuses the upgrade. The chart's README also
lists the changed image names and container users under "Upgrading from chart
0.1.0".

The chart now gives the server `DATABASE_URL`. Earlier chart versions did not,
so these were off and turn on with the upgrade:

- Password reset links.
- Stored API keys, push credentials and SCIM credentials keep working after a
  restart.
- Sign-in without a tenant ID on a single-tenant install.
- Super-admin features: creating and renaming tenants, the cross-tenant user
  list and assignment, names in the super-admin list, demo seeding, tenant
  names in the tenant switcher, and (with `ATLAS_ISSUER_URL`) the super-admin
  claim and the list of your tenants in the sign-in token.
- First-run status updates, and creating the first tenant from an OIDC sign-in
  on an empty install.
- Import of the bundled evidence-kind schemas at start.
- Scheduled jobs:

| Job                                             | How often        |
| ----------------------------------------------- | ---------------- |
| Exceptions past their end date expire           | daily            |
| Overdue decision notices                        | daily            |
| Overdue offboarding notices                     | daily            |
| Security-awareness roster sync (HRIS and SCIM)  | daily            |
| Control re-evaluation                           | hourly           |
| Evidence freshness and control drift            | daily            |
| Metrics catalog seed and observations           | every 15 minutes |
| Evidence staleness alerts and the weekly digest | every 6 hours    |
| Failing stuck control-import suggestion runs    | every 10 minutes |
| Deleting old exception idempotency keys         | hourly           |
| Email, Slack and webhook digests, if configured | daily            |

Each active user gets one in-app alert when a control's evidence goes stale, and
no other for that control until it has been fresh again. On the first run they
get one summary (that week's digest) of the controls already stale instead of an
alert for each. A control that never had evidence, in any version, is counted in
the digest and does not alert. The weekly digest goes out on the first check after Monday 09:00
UTC, once per week. A user can turn both off under Settings, Notifications,
"Stale evidence".

Most jobs also run once as soon as the server starts. Expect the first start
after the upgrade to expire every exception already past its end date, raise
notices for everything already overdue, and send digests.

The in-process database backup stays **off**: keep backing up Postgres yourself
(see [Backup and restore](backup-restore.md)).

Use an atlas image newer than 2.1.0 (`image.tag`). Images 1.18.0 to 2.1.0
ignore the backup switch and would start backing up into the pod, so the chart
refuses them unless `atlas.extraEnv` sets `ATLAS_BACKUP_ENABLED=true` or
`DATABASE_URL`. The chart also now requires `DATABASE_URL_APP` in the Secret (or
in `atlas.extraEnv`). If you already set
`DATABASE_URL` on this chart yourself, backups are running today and the
upgrade turns them off; set `ATLAS_BACKUP_ENABLED=true` in `atlas.extraEnv` to
keep them. Only an
`atlas.extraEnv` entry keeps your own DSN: the chart's entry overrides a
`DATABASE_URL` key in your own Secret.

The chart's [README](https://github.com/mgoodric/security-atlas/blob/main/deploy/helm/README.md#database-connections-and-replicas)
gives the number of database connections per replica.

## Bootstrap credentials — what gets created

First boot creates **two distinct credentials** the operator should know
about. They live at different lifecycle layers and are managed
separately.

| Credential                       | Purpose                                                                                  | Where it lives                                                                                                                                                    |
| -------------------------------- | ---------------------------------------------------------------------------------------- | ----------------------------------------------------------------------------------------------------------------------------------------------------------------- |
| **Default user (local sign-in)** | The human account you sign in with at the web UI on first boot                           | `ATLAS_DEFAULT_USER_EMAIL` + `ATLAS_DEFAULT_USER_PASSWORD` in your `.env`                                                                                         |
| **Bootstrap OAuth client**       | Machine identity the one-shot `atlas-bootstrap` container uses to upload control bundles | Issued at runtime by `atlas-bootstrap`; persisted to `/var/lib/atlas-bootstrap/oauth-bootstrap-credentials.json` (mode 0600) on the `atlas-bootstrap-data` volume |

The bootstrap OAuth client is created automatically — you do not
configure it. It is bound to your organisation (the bootstrap tenant), so
the controls it uploads are the ones you see after signing in; see
[OAuth client binding](cli.md#oauth). It is named
`atlas-bootstrap-controls-<8-hex-tenant>` and
its `client_secret` never leaves the `atlas-bootstrap-data` volume
inside the docker network. To inspect it:

```sh
docker compose -f deploy/docker/docker-compose.yml run --rm \
  --entrypoint sh atlas-bootstrap \
  -c 'cat /var/lib/atlas-bootstrap/oauth-bootstrap-credentials.json'
```

Re-running `docker compose up` reuses the existing client (idempotent).
A `docker compose down -v` wipes the volume; the next bring-up issues a
new client.

<!-- prettier-ignore-start -->
!!! info "Legacy fixed-token credential"

    The `ATLAS_BOOTSTRAP_TOKEN` from your `.env` is a **fixed-token admin
    API key** (slice 037). The `atlas` service registers it at every start,
    for the CLI and SDKs on the gRPC port. It does not sign in to the web app.
    It is independent of the bootstrap OAuth client above; you
    [rotate it](https://github.com/mgoodric/security-atlas/blob/main/docs/SELF_HOSTING.md#bootstrap-credential--rotate-it)
    separately. A future release will retire the fixed-token credential
    entirely.
<!-- prettier-ignore-end -->

## What's seeded for you

- Your organisation: the one tenant, `ATLAS_BOOTSTRAP_TENANT`. A
  single-tenant install never asks you for a tenant ID, and the UI shows no
  tenant chrome. Multi-tenant is a one-way opt-in; see
  [Tenant membership](tenant-membership.md#opting-in-to-multi-tenant).
- A default scope cell — `environment = prod`, the "everything" cell a
  solo operator starts from. Add scope dimensions as your environment
  grows.
- The full SCF catalog — the spine every framework maps through.
- 65 stock control bundles — each is a control definition plus its
  `evidence_query`. Forkable as-is.

## Verifying your install

Before running a downloaded binary or published container image, verify
its release signature. See [Verify release artifacts](release-verification.md)
for the cosign and provenance commands.

The build version, commit, and build time are baked into the binary at
release time and surface in three places. All three report the same
value (single source of truth: Go ldflags).

```sh
# JSON, scriptable
curl -s http://localhost:8080/v1/version

# Human-readable banner (inside the running container)
docker compose -f deploy/docker/docker-compose.yml exec atlas /usr/local/bin/atlas --version

# OCI image annotation
docker inspect deploy-atlas:latest \
  --format '{{ index .Config.Labels "org.opencontainers.image.version" }}'
```

The same version also renders in the bottom-right of every page in the
web UI — click the trigger to expand a small panel with `commit`,
`build_time`, and `go_version`. No phone-home call; the value is read
once at app boot and cached for the session.

## Tear down

```sh
just self-host-down    # stop everything, KEEP the data volumes
just self-host-wipe    # stop everything AND delete the volumes (full reset)
```

## Production guidance

For multi-host, backups, monitoring, upgrades, and the Watchtower
auto-update pattern, see
[`docs/SELF_HOSTING.md`](https://github.com/mgoodric/security-atlas/blob/main/docs/SELF_HOSTING.md)
in the repo.

## Next steps

- [Framework setup →](framework-setup.md) — load the SCF catalog and the
  SOC 2 crosswalk

---

## Was this helpful?

Tell us in [GitHub Discussions](https://github.com/mgoodric/security-atlas/discussions).
