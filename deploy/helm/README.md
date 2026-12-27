# security-atlas Helm chart

Deploys security-atlas to a Kubernetes cluster: the atlas server, the web
frontend, NATS JetStream, an optional bundled MinIO, a pre-install Job that
runs the database migrations and a post-install Job that seeds the install. **Postgres is an external dependency** —
the chart never bundles a database (see [External Postgres](#external-postgres)).

This is the Kubernetes leg of the canvas §10.1 "Self-host" row. The
single-VM leg is `deploy/docker/` (docker-compose, slice 037).

|               |                               |
| ------------- | ----------------------------- |
| Chart version | see `Chart.yaml` `version`    |
| App version   | see `Chart.yaml` `appVersion` |
| Slice         | 038                           |

## Which releases the defaults work with

**This chart needs images newer than release 2.1.0.** Earlier images lack
`migrate.sh` or ignore the backup switch, and images 1.18.0 to 2.1.0 are
refused. The default image tags are the chart's `appVersion` (`Chart.yaml`),
which release-please rewrites at each release.

If the `appVersion` release is not published yet, install the build of the
`main` branch instead:

```sh
helm install security-atlas ./deploy/helm ... --set image.tag=edge
```

`edge` moves and is not signed, so set `image.tag` to a release once it exists.

## Quick start (solo / dev)

The default values target a single-node cluster (minikube / kind / k3s):
single replicas, bundled MinIO, inline placeholder secrets, no Ingress.

```sh
# 1. You need an external Postgres reachable from the cluster. For a
#    throwaway dev cluster, the fastest path is an in-cluster Postgres you
#    manage yourself (the chart does NOT do this for you):
kubectl create namespace security-atlas
kubectl -n security-atlas run pg --image=postgres:16-alpine \
  --env=POSTGRES_PASSWORD=devpw --env=POSTGRES_DB=security_atlas \
  --port=5432 --expose

# 2. Install, overriding the placeholder credentials. The migration role
#    on a fresh dedicated Postgres needs superuser-equivalent rights to
#    create the atlas_* roles; for dev, point migrateUser at `postgres`.
helm install security-atlas ./deploy/helm \
  --namespace security-atlas \
  --set postgres.host=pg \
  --set postgres.migrateUser=postgres \
  --set secrets.postgresMigratePassword=devpw \
  --set secrets.postgresAppPassword="$(openssl rand -hex 16)" \
  --set secrets.minioRootUser=atlasminio \
  --set secrets.minioRootPassword="$(openssl rand -hex 16)"

# 3. Read the generated password of admin@example.com.
kubectl -n security-atlas get secret security-atlas-secrets \
  -o jsonpath='{.data.ATLAS_DEFAULT_USER_PASSWORD}' | base64 -d

# 4. Reach the UI.
kubectl -n security-atlas port-forward svc/security-atlas-web 3000:3000
```

For anything beyond a throwaway cluster, use a pre-created Secret — see
[Secrets](#secrets) — and the [production values](#production).

## What the chart deploys

| Object                     | Kind                                     | Notes                                                                                                                                           |
| -------------------------- | ---------------------------------------- | ----------------------------------------------------------------------------------------------------------------------------------------------- |
| `<release>-migrate`        | Job (`pre-install`,`pre-upgrade` hook)   | Runs `migrate.sh`: roles + forward migrations. Idempotent via the `schema_migrations` ledger. A failure stops the upgrade before new pods roll. |
| `<release>-bootstrap`      | Job (`post-install`,`post-upgrade` hook) | Runs `bootstrap.sh`: seed + SCF import + control upload, against the running server.                                                            |
| `<release>-atlas`          | Deployment + Service                     | Platform server. gRPC :50051 + HTTP :8080. With the bundled MinIO, an init container creates the artifacts bucket.                              |
| `<release>-web`            | Deployment + Service                     | Next.js frontend. :3000. Stateless — scales via `web.replicaCount`.                                                                             |
| `<release>-nats`           | StatefulSet + headless Service           | NATS JetStream. `volumeClaimTemplate` persists stream state.                                                                                    |
| `<release>-minio`          | Deployment + Service (+ PVC)             | **Optional** bundled artifact store. `minio.enabled`, default `true`. Disable for production + external S3.                                     |
| `<release>-config`         | ConfigMap                                | Non-secret env (addresses, bucket, region).                                                                                                     |
| `<release>-secrets`        | Secret                                   | Inline-rendered credentials — only when `secrets.existingSecret` is unset.                                                                      |
| `<release>-oauth-keys`     | PVC                                      | The sign-in token key of a single replica. Only when `oauth.signingKey.existingSecret` is unset.                                                |
| `<release>`                | Ingress                                  | **Optional**. `ingress.enabled`, default `false`.                                                                                               |
| `<release>-security-atlas` | ServiceAccount                           | `serviceAccount.create`, default `true`.                                                                                                        |

## Values reference

Every key is documented inline in [`values.yaml`](./values.yaml). The
high-traffic ones:

| Key                                                  | Default                                                     | Purpose                                                                                                                                |
| ---------------------------------------------------- | ----------------------------------------------------------- | -------------------------------------------------------------------------------------------------------------------------------------- |
| `image.registry` / `image.repository` / `image.tag`  | `ghcr.io` / `mgoodric/security-atlas` / `""` (= appVersion) | Server image; web and bootstrap add `-web` and `-bootstrap` to the repository.                                                         |
| `atlas.replicaCount` / `web.replicaCount`            | `1` / `1`                                                   | Scale-out. More than one atlas replica needs `oauth.signingKey.existingSecret`.                                                        |
| `oauth.signingKey.existingSecret`                    | `""`                                                        | Secret holding the token signing key (see below).                                                                                      |
| `<component>.securityContext`                        | non-root uid per image                                      | `atlas` 65532, `web` 1000, `nats` 1000, `minio` 65532, `bootstrap` 70. `null` leaves it to the platform.                               |
| `postgres.host` / `.port` / `.database` / `.sslmode` | `postgres` / `5432` / `security_atlas` / `disable`          | External Postgres connection. Use `sslmode: require`+ in production.                                                                   |
| `postgres.appUser` / `.migrateUser`                  | `atlas_app` / `atlas_migrate`                               | The two roles (slice 065 role model). Keep `appUser` at `atlas_app`: the chart and the server refuse any other.                        |
| `minio.enabled`                                      | `true`                                                      | Bundle MinIO (dev) or use external S3 (production → `false`).                                                                          |
| `artifacts.s3Endpoint`                               | `""`                                                        | **Required** when `minio.enabled: false`.                                                                                              |
| `artifacts.s3PublicEndpoint`                         | `""`                                                        | Browser-reachable endpoint for download links. Set with bundled MinIO.                                                                 |
| `artifacts.forcePathStyle`                           | `""`                                                        | `true` / `false` / empty (= path-style, as an endpoint is always set). `false` for AWS S3.                                             |
| `oidc.issuer` / `.clientId` / `.redirectUrl`         | `""`                                                        | OIDC relying-party config. Empty issuer = local-user mode.                                                                             |
| `bootstrap.scfCatalog`                               | `/repo/migrations/fixtures/scf-sample.json`                 | SCF catalog the migrate Job imports (path inside the bootstrap image).                                                                 |
| `bootstrap.controlsDir`                              | `/repo/controls/soc2`                                       | Stock control bundles to upload. A missing directory seeds none; empty = the default. A custom path must exist in the bootstrap image. |
| `bootstrap.soc2Crosswalk`                            | `""`                                                        | SOC 2 crosswalk: empty = bundled file, a path = that file instead (it must exist in the bootstrap image), `none` = import none.        |
| `secrets.existingSecret`                             | `""`                                                        | Name of a pre-created Secret. Set this for production.                                                                                 |
| `secrets.*` (inline)                                 | generated or `changeme`                                     | Used only when `existingSecret` is unset. See "Default credentials".                                                                   |
| `ingress.enabled`                                    | `false`                                                     | Render an Ingress.                                                                                                                     |
| `ingress.certManager.enabled`                        | `false`                                                     | Add the cert-manager cluster-issuer annotation + TLS block.                                                                            |

## Secrets

The chart supports two credential modes.

### Mode 1 — `existingSecret` (production)

Pre-create a Kubernetes Secret out-of-band, then set
`secrets.existingSecret: <name>`. The chart renders **no** Secret object and
every workload reads from yours by name. This keeps real credentials out of
values files and Helm release history. Prefer managing the Secret with
External Secrets Operator, Sealed Secrets, or SOPS.

The Secret must carry these keys:

| Key                                           | Used by          | Notes                                                                                |
| --------------------------------------------- | ---------------- | ------------------------------------------------------------------------------------ |
| `DATABASE_URL_APP`                            | atlas            | RLS-enforced app-role DSN.                                                           |
| `DATABASE_URL_MIGRATE`                        | atlas, both Jobs | BYPASSRLS atlas_migrate DSN. atlas gets it as `DATABASE_URL`.                        |
| `ATLAS_APP_PASSWORD`                          | migrate Job      | Sets the atlas_app role password.                                                    |
| `BEARER_HASH_KEY`                             | atlas            | HMAC key for `api_keys.token_hash`. `openssl rand -hex 32`.                          |
| `ATLAS_BOOTSTRAP_TOKEN`                       | atlas            | Pre-shared admin API key, accepted until you change it. Replace it after first boot. |
| `ATLAS_DEFAULT_USER_PASSWORD`                 | bootstrap Job    | Seeded local user password.                                                          |
| `ATLAS_OIDC_CLIENT_SECRET`                    | atlas            | Only when `oidc.issuer` is set.                                                      |
| `AWS_ACCESS_KEY_ID` / `AWS_SECRET_ACCESS_KEY` | atlas            | S3 credentials. Omit if using IRSA / workload identity.                              |

`BEARER_HASH_KEY` must be at least 32 bytes or the server does not start.

In your own Secret (`secrets.existingSecret`), leave `ATLAS_BOOTSTRAP_TOKEN`
empty, or set it to `none`, to turn that token off. The
pods read the Secret at boot, so after changing it run `kubectl rollout restart`
on `deployment/security-atlas-atlas`, and on `deployment/security-atlas-minio`
too if the MinIO credentials changed. With the inline Secret, changing a
`secrets.*` value restarts them by itself. After editing that Secret
with `kubectl`, run `kubectl rollout restart` on both. If you deleted it, do not
restart anything or upgrade yet:
[get the old values back](#if-the-inline-secret-was-deleted) first.

### Default credentials

With the inline Secret, `bearerHashKey`, `bootstrapToken` and
`defaultUserPassword` under `secrets` are generated when unset and kept on
upgrade; a value you set wins. The old placeholder `changeme` is refused: the
upgrade fails and nothing in the cluster changes. Read a value from the Secret:

```sh
kubectl -n security-atlas get secret security-atlas-secrets \
  -o jsonpath='{.data.ATLAS_DEFAULT_USER_PASSWORD}' | base64 -d
```

(`ATLAS_BOOTSTRAP_TOKEN` and `BEARER_HASH_KEY` likewise.)

Any value you set inline must be long and random (`openssl rand -hex 32`).

- **Rendering without the cluster** (Argo CD, `helm template`) generates new
  values on every render and, without `bearerHashKey` set, restarts atlas and
  MinIO each time: use `secrets.existingSecret` there.
- **The password is seeded once.** A changed value does not change an existing
  account: change or reset it as the install guide describes.
- **Reinstalling against the same database.** `helm uninstall` removes the
  Secret and, without `--keep-history`, Helm's record of it, but not your
  database. Save the Secret first, or set the values yourself. Otherwise the new
  install generates new values for what you left unset, and they cost this:
  - without `secrets.bearerHashKey`, API keys, SCIM credentials and unused
    invite and password-reset links stop working;
  - the account keeps its old password, so a newly generated one does not sign
    in;
  - the bootstrap token gets a new value, unless `secrets.bootstrapToken` is
    `none`.
- **Turning the bootstrap token off.** Set `secrets.bootstrapToken=none`. It
  stays off on later upgrades until you set a value.
- **Switching to `secrets.existingSecret`** makes Helm delete the chart's Secret
  and the generated values with it. Copy them into your own Secret first; this
  copies all of it without printing anything:

  ```sh
  kubectl -n security-atlas get secret security-atlas-secrets -o json |
    jq '{apiVersion, kind, type, metadata: {name: "atlas-secrets"}, data}' |
    kubectl -n security-atlas create -f -
  ```

A failed install or upgrade leaves the migration Job's Secret, which holds the
`atlas_migrate` connection string, and `helm uninstall` does not remove it:

```sh
kubectl -n security-atlas delete secret security-atlas-migrate
```

### If the inline Secret was deleted

Helm's release history normally still has the old values. Do not use
`helm rollback` to get them back: it also brings back that revision's images,
and an old server must not run on a newer database. Put back only the values.
The commands below print no credentials. The values are the ones Helm rendered,
so later `kubectl` edits to the Secret are not in them.

**If you have not run `helm upgrade` since, or it failed and the Secret is still
missing,** set `REV` to the revision with status `deployed`:

```sh
helm history security-atlas -n security-atlas
REV=<revision>
helm get manifest security-atlas -n security-atlas --revision "$REV" |
  awk '/^---/{p=0} /^# Source: .*\/templates\/secret\.yaml$/{p=1} p' |
  kubectl -n security-atlas create -f -
```

**If `helm upgrade` has already created a new Secret,** set `REV` to the last
revision from before that upgrade with status `superseded` or `deployed`; skip
`failed` ones, because they can hold new values too. This puts back the three
generated values and leaves the rest of the Secret as the upgrade set it. API
keys, SCIM credentials and links created since the upgrade stop working:

```sh
REV=<revision>
helm get manifest security-atlas -n security-atlas --revision "$REV" |
  awk '/^---/{p=0} /^# Source: .*\/templates\/secret\.yaml$/{p=1} p' |
  kubectl create --dry-run=client -o json -f - |
  jq '{stringData: (.stringData | {BEARER_HASH_KEY, ATLAS_BOOTSTRAP_TOKEN, ATLAS_DEFAULT_USER_PASSWORD})}' |
  kubectl -n security-atlas patch secret security-atlas-secrets \
    --type merge --patch-file /dev/stdin
kubectl -n security-atlas rollout restart deployment/security-atlas-atlas
```

If the old values are not there, run `helm upgrade`, which creates the Secret
with new generated values. See "Reinstalling against the same database" above
for what they cost. The upgrade restarts atlas and MinIO if
`secrets.bearerHashKey` is unset; if you set it, run `kubectl rollout restart`
yourself.

## OAuth signing key

Without `oauth.signingKey.existingSecret`, the chart looks for an autoscaler on
atlas, so whoever installs or upgrades needs permission to `list`
`horizontalpodautoscalers` (group `autoscaling`) in the namespace.

atlas signs sign-in tokens and API tokens with an ECDSA P-256 key. Every
replica must read the same one, or a token from one pod is refused by another.
The chart never generates or prints a key.

**One replica (default).** The server generates a key on first boot and keeps
it on the `<release>-oauth-keys` PVC, readable by its own user only. The
volume is `ReadWriteOnce`, so an upgrade stops the old pod before it starts the
new one (`maxSurge: 0`), and the API is down for that restart.
`helm uninstall` deletes the volume and the key with it.

**More than one replica.** Create a Secret first. The chart refuses to render
when `atlas.replicaCount` is above 1, or a HorizontalPodAutoscaler for the
atlas Deployment allows more than 1, and `oauth.signingKey.existingSecret` is
empty. The autoscaler check needs a cluster, so `helm template` and `--dry-run`
see only `replicaCount`, and an autoscaler added later is caught at the next
upgrade.

```sh
openssl genpkey -algorithm EC -pkeyopt ec_paramgen_curve:P-256 -pkeyopt ec_param_enc:named_curve -out signing.pem
kubectl -n security-atlas create secret generic security-atlas-signing-key \
  --from-file="$(date -u +%Y%m%dT%H%M%SZ).key=signing.pem"
rm signing.pem
```

```yaml
oauth:
  signingKey:
    existingSecret: security-atlas-signing-key
```

Keep `ec_param_enc:named_curve`: without it LibreSSL (macOS) writes the curve's
parameters instead of its name, and the server does not start.

Each entry ending in `.key` is a PKCS#8 PEM key named by its creation time.
The name that sorts last signs; the others only verify. The Secret is mounted
read-only, mode 0440, for the server's group.

**Replacing the key.** Add the new key beside the old one, then restart the
server, which reads keys only at start:

```sh
openssl genpkey -algorithm EC -pkeyopt ec_paramgen_curve:P-256 -pkeyopt ec_param_enc:named_curve -out signing.pem
kubectl -n security-atlas patch secret security-atlas-signing-key --type merge \
  -p "{\"data\":{\"$(date -u +%Y%m%dT%H%M%SZ).key\":\"$(base64 < signing.pem | tr -d '\n')\"}}"
rm signing.pem
kubectl -n security-atlas rollout restart deployment/security-atlas-atlas
```

People stay signed in, because the old key still verifies their tokens. While
the rollout runs, a pod that has not restarted refuses tokens signed with the
new key, so some requests can fail and a person may have to sign in again.
Tokens last one hour: after that, remove the old entry and restart once more.

**If the key has leaked**, replace the Secret with only the new key and
restart. Every token signed with the old key is refused, so everyone signs in
again and API clients fetch new tokens.

The server also tries to rotate its key yearly. With this Secret the mount is
read-only, so that attempt logs an error and the key stays; rotate it as above.
Switching from one replica to a Secret drops the generated key, so everyone
signs in again once.

### The OIDC client-secret key

The key that seals the OIDC client secret an admin saves on the SSO page
(`ATLAS_OIDC_SECRET_KEY`, #2034) is set apart from the Secret above, so it
can be mounted as a file rather than passed as an environment variable:

```sh
kubectl create secret generic atlas-oidc-secret-key \
  --from-literal=oidc-secret-key="$(openssl rand -base64 32)"
```

```yaml
oidc:
  secretKey:
    existingSecret: atlas-oidc-secret-key
    secretKey: oidc-secret-key # the key inside that Secret
```

The chart mounts it read-only (mode 0440) at `/etc/security-atlas/oidc/`,
and the atlas pod's `fsGroup: 65532` lets the nonroot server read it (an
explicit `podSecurityContext.fsGroup` wins), and sets
`ATLAS_OIDC_SECRET_KEY_FILE`. Keep the same key across upgrades and on every
replica: changing it means re-entering the client secret on the SSO page.
Unset, the SSO page cannot save a client secret; local login is unaffected.
A malformed key stops the server at boot, in every mode (#2609). For a
throwaway cluster, `secrets.oidcSecretKey` renders it into the inline Secret
instead.

### Mode 2 — inline (dev convenience)

Leave `secrets.existingSecret` empty and the chart renders a Secret named
`<fullname>-secrets` from the `secrets.*` values. The default credentials are
generated (see "Default credentials" above). The Postgres and MinIO passwords default to the literal
placeholder `changeme` — override them via `--set` or a private `-f` values
file. **Throwaway clusters only.**

## External Postgres

The chart bundles **no** database — Postgres is yours to run (RDS, Aurora,
CrunchyData / Zalando operator, a managed cloud DB, anything that speaks
the Postgres wire protocol).

The migration Job connects as `atlas_migrate` and applies
`migrations/bootstrap/01-roles.sql` (baked into the bootstrap image). On a
**dedicated** Postgres with trust auth, `atlas_migrate` effectively stands
in for the superuser and that script runs clean. On a **shared** cluster
where you pre-create `atlas_migrate` as a non-superuser, the cluster admin
must first run, as a superuser (slice 065 bug #4 / #6):

```sql
ALTER ROLE atlas_migrate BYPASSRLS CREATEROLE CREATEDB;
ALTER SCHEMA public OWNER TO atlas_migrate;
```

`CREATEDB` is only for the backup restore check (see "Backups").

See `migrations/bootstrap/01-roles.sql` for the full rationale.

## Backups

The in-process backup is off. To keep backups on a volume, create a
PersistentVolumeClaim and set:

```yaml
atlas:
  backup:
    existingClaim: atlas-backups
  extraEnv:
    - name: ATLAS_BACKUP_ENABLED
      value: "true"
```

The chart mounts the claim at `/var/lib/atlas/backups`; it does not create or
delete it. The volume must be writable by group 65532 (the pod's `fsGroup`). A
`ReadWriteOnce` claim can be attached on one node only, so several replicas need
a `ReadWriteMany` claim, or must all run on that node. To use an S3 bucket
instead, set `ATLAS_BACKUP_TARGET=s3` and `ATLAS_BACKUP_S3_BUCKET` in
`atlas.extraEnv`; see [Self-hosting](../../docs/SELF_HOSTING.md) for the rest.

The restore check creates a scratch database, so `atlas_migrate` needs
`CREATEDB`. A role that `01-roles.sql` creates as a superuser has it. For a role
you created yourself, or an install from before this change, run once as a
superuser, or an admin role with `CREATEDB` that may alter `atlas_migrate`:

```sql
ALTER ROLE atlas_migrate CREATEDB;
```

Without it each restore check fails, raises the backup alert, and records this
statement in `backup_runs.detail`.

## Ingress and cert-manager

`ingress.enabled: true` renders an Ingress that fronts both the web
frontend and the atlas HTTP API under one host:

- `/` → web Service (the browser app)
- `/v1`, `/health`, `/auth` (configurable via `ingress.paths.apiPrefixes`)
  → atlas Service

Because both are one host, `web.publicApiBaseUrl` can stay empty — the
browser uses same-origin relative URLs.

TLS is opt-in, two ways:

1. **cert-manager** — set `ingress.certManager.enabled: true` and
   `ingress.certManager.clusterIssuer`. The chart adds the
   `cert-manager.io/cluster-issuer` annotation and a TLS block;
   cert-manager provisions a certificate into `<host>-tls`. cert-manager
   must already be installed in the cluster — the chart does not install
   it.
2. **Bring your own** — set `ingress.tls.existingSecret` to a TLS Secret
   you manage.

With neither, the Ingress is plain HTTP (dev only).

With an Ingress the chart also gives atlas the address a browser uses,
`https://<ingress.host>` with TLS and `http://<ingress.host>` without. It
goes into the `atlas-cli login` approval link, notification links, the approval
links for MCP write proposals, emailed invites (with SMTP configured) and the
discovery document's `authorization_endpoint`. If that address is wrong,
for instance when TLS ends at a load balancer in front of the Ingress, or
there is no Ingress, set it yourself:

```yaml
atlas:
  extraEnv:
    - name: ATLAS_PUBLIC_BASE_URL
      value: https://atlas.example.com
```

Without an Ingress and with it unset, the `atlas-cli login` link and
`authorization_endpoint` use the in-cluster issuer URL, which a browser can't
open, and the digest's notifications link is the relative path
`/notifications`.

## Client IPs and login throttling

`/auth/local/login` throttles per client IP. Browser logins reach it
through the web pod's login BFF, so two settings make that bucket per
browser rather than one bucket for the whole web Deployment (#2040):

- `web.trustedProxyCIDRs` — where the Ingress controller pods connect
  from. Web walks `X-Forwarded-For` through these to the browser's IP and
  replaces the header with that one address before anything reaches
  atlas, so a header a browser forges is never passed on.
- `atlas.trustedProxyCIDRs` — where the web pods connect from. atlas
  honours `X-Forwarded-For` only from these addresses.

On most clusters both are the pod CIDR (for example `10.244.0.0/16`).
Leaving them empty is safe but shares one bucket across all UI logins.
Never use `0.0.0.0/0`: it lets any client choose its own IP.

## Production

[`values-production.yaml`](./values-production.yaml) is an annotated
template demonstrating the production shape: multiple replicas, external
Postgres, external S3 (`minio.enabled: false`), a real OIDC IdP, an Ingress
with cert-manager TLS, and `existingSecret`.

```sh
helm install security-atlas ./deploy/helm \
  --namespace security-atlas --create-namespace \
  -f deploy/helm/values-production.yaml \
  -f my-private-overrides.yaml
```

## Database connections and replicas

The atlas server gets two DSNs: `DATABASE_URL_APP` (RLS-enforced) and
`DATABASE_URL` (the `atlas_migrate` role, from the Secret's
`DATABASE_URL_MIGRATE`). An `atlas.extraEnv` entry named `DATABASE_URL`
replaces the chart's.

At start the server checks that `DATABASE_URL_APP` logs in as `atlas_app`
(`NOSUPERUSER NOBYPASSRLS`) and differs from `DATABASE_URL`, and stops if not.
**Upgrading:** if `postgres.appUser`, your own Secret or `atlas.extraEnv` names
another role, switch it to `atlas_app` first. With the chart's Secret, remove
the `postgres.appUser` override in the same upgrade; the migration Job sets the
`atlas_app` password. With your own Secret, change `DATABASE_URL_APP` and
`ATLAS_APP_PASSWORD` there first. This also refuses IAM logins and short-lived
database users that are members of `atlas_app` under another name.

### Replicas

Any number of atlas replicas may run. Every replica runs every scheduled job,
and the jobs are safe to run at once: overdue notices, stale-evidence alerts and
digests are sent once. Three
things are repeated per replica: each metrics sweep (every 15 minutes) writes
one observation per metric, each hourly control re-evaluation writes its
evaluation rows, and each daily drift sweep writes a snapshot row (reports read
the latest one for a day).

The in-process backup is off (`ATLAS_BACKUP_ENABLED: "false"`). If you turn it
on, replicas take turns: one at a time backs up, rotates or runs the restore
check. Replicas that share a target (the `s3` target, or a volume they all
mount) make one backup per interval between them; replicas with their own
target each make and check their own. Releases up to 2.1.0 do not do this: with
more than one replica, use a newer image (see
[Self-hosting](../../docs/SELF_HOSTING.md)).

Each active user gets one in-app alert when a control's evidence goes stale, and
no other for that control until it has been fresh again. On the first run they
get one summary of the controls already stale instead. A control that never had
evidence, in any version, is counted in the weekly digest and does not alert. A user can turn
both off under Settings, Notifications, "Stale evidence".

### Connections

Each replica opens a separate pool per user of a DSN. A pool opens connections
only as it needs them, up to `max(4, CPUs on the node)` each.

| Pools per replica                            | Role            | When                               |
| -------------------------------------------- | --------------- | ---------------------------------- |
| 1                                            | `atlas_app`     | always                             |
| 11                                           | `atlas_migrate` | always                             |
| 1                                            | `atlas_migrate` | an email, Slack or webhook channel |
| 1                                            | `atlas_migrate` | always (the OAuth issuer)          |
| 1 (+ 2 direct for the lock, + 2 per restore) | `atlas_migrate` | backups turned on                  |

So the ceiling per replica is 13 to 15 pools times `max(4, node CPUs)`: 52
connections for the default 13 pools on a node with 4 CPUs or fewer, 208 on a
16-CPU node. Actual use is far lower when idle. A rolling update runs extra
pods for a while, so leave room for one more replica than you set.

To cap a pool, add `pool_max_conns=N` to the DSN. Do it with `atlas.extraEnv`
entries for `DATABASE_URL` and `DATABASE_URL_APP` (from your own Secret keys),
not in the chart Secret: the migration Job passes `DATABASE_URL_MIGRATE` to
`psql`, which rejects that parameter.

## Upgrades

`helm upgrade` re-runs the migration Job as a `pre-upgrade` hook, then the
bootstrap Job once the new server is up. The
`schema_migrations` ledger (slice 065) records each applied migration's
basename and skips it on re-run, so the Job applies **only** new
migrations — idempotently. Pin `image.tag` to the platform release you are
upgrading to.

### Upgrading across the session-revocation migrations

For the release that adds migrations `20261390` to `20261392`, stop every atlas
pod **before** `helm upgrade`. The migration hook runs while the old pods still
serve, and an old pod keeps returning session cookie values, writing them to the
audit log and issuing tokens that ending a session cannot reach.

Resolve any duplicate email addresses before this, while the old release still
serves: the [upgrade guide](../../docs-site/docs/upgrade.md#upgrade-order-with-helm)
has the whole order.

```sh
kubectl get deployments                        # find <name>-atlas
kubectl scale deployment <name>-atlas --replicas=0
kubectl get pods                               # wait until no atlas pod is left
# run the duplicate-email list once more (upgrade guide, step 3)
helm upgrade <release> <chart> ...             # sets atlas.replicaCount again
```

Remove any autoscaler of your own on that Deployment first. Users sign in again
afterwards.

### Upgrading from chart 0.1.0

- **`--reuse-values`** does not pick up this version's new values, and the
  render fails. Use `--reset-then-reuse-values` (Helm 3.14 or later), or pass your values with `-f`.
- **Every pod restarts,** MinIO, NATS and web included.
- **The `atlas_migrate` password** is not changed by the chart. Changing only
  `secrets.postgresMigratePassword` stops the upgrade: the migration Job cannot
  sign in. Change it in Postgres first.
- **The old `changeme` value** for `bootstrapToken` or `defaultUserPassword`,
  in your values or in the release's Secret, is refused. Set both to values of
  your own. If the default account still has the old password, change it in the
  app too: the new value does not change an account that already exists.
- **The bootstrap token.** An empty `secrets.bootstrapToken` now means
  "generate one". To run without it, set `secrets.bootstrapToken=none`.
- **Rolling back** to a 0.1.0 revision with `helm rollback` brings that
  revision's values back, its credentials included.
- **Several atlas replicas:** create the [signing-key Secret](#oauth-signing-key)
  and set `oauth.signingKey.existingSecret` first, or the upgrade is refused.
- **One replica:** the chart adds a 64Mi PVC for the key. The cluster needs a
  default StorageClass, or set `oauth.signingKey.persistence.storageClass`.
- **Image names changed** to the published ones: `<repository>`,
  `<repository>-web` and `<repository>-bootstrap` (they were
  `<repository>/atlas`, `/web`, `/bootstrap`). If you mirror the images, check
  the names, or set `atlas.image.repository`, `web.image.repository` and
  `bootstrap.image.repository`.
- **Containers now set a user.** NATS ran as root; the pod's `fsGroup: 1000`
  hands its volume to the new user. A volume driver that ignores `fsGroup`
  needs `chown -R 1000:1000` on the NATS volume.

### The server now gets `DATABASE_URL`

Earlier chart versions did not set it, so everything on the `atlas_migrate`
pool was off. The [install guide](../../docs-site/docs/install.md#upgrading-a-helm-install)
lists what turns on. Before you upgrade:

- **Use an atlas image newer than 2.1.0.** Images 1.18.0 to 2.1.0 ignore
  `ATLAS_BACKUP_ENABLED`, so with `DATABASE_URL` set they would start backing up
  into the pod. The chart refuses to render a version tag in that range (and
  `1` and `2`), unless `atlas.extraEnv` sets `ATLAS_BACKUP_ENABLED=true` or
  `DATABASE_URL`. Tags that are not versions, such as `latest`, are not checked;
  `NOTES.txt` warns about them. An empty `DATABASE_URL_APP` in `atlas.extraEnv`
  is refused too.
- **If you already set `DATABASE_URL` yourself** (in `atlas.extraEnv`, or as a
  key in your own Secret), backups are running today and this turns them off.
  To keep them, add `ATLAS_BACKUP_ENABLED=true` to `atlas.extraEnv`, and give
  them a mounted volume or the `s3` target. Only an `atlas.extraEnv` entry
  keeps your own DSN: the chart's entry overrides a `DATABASE_URL` key in your
  own Secret.

## Testing the chart

CI runs `helm lint`, the `helm template` tests (`scripts/test-helm-*.sh`) and
`scripts/test-helm-kind.sh`, which installs the chart on a kind cluster with
images built from the commit, upgrades it with a new migration and scales it to
two replicas:

```sh
just test-helm-kind   # needs docker, kind, kubectl, helm, openssl, curl, jq
```

It creates one cluster under its own kubeconfig and deletes only that one.
`KEEP=1` leaves it up; `SKIP_BUILD=1` reuses the images.
