# security-atlas Helm chart

Deploys security-atlas to a Kubernetes cluster: the atlas server, the web
frontend, NATS JetStream, an optional bundled MinIO, and a pre-install Job
that runs the database migrations. **Postgres is an external dependency** —
the chart never bundles a database (see [External Postgres](#external-postgres)).

This is the Kubernetes leg of the canvas §10.1 "Self-host" row. The
single-VM leg is `deploy/docker/` (docker-compose, slice 037).

|               |                               |
| ------------- | ----------------------------- |
| Chart version | see `Chart.yaml` `version`    |
| App version   | see `Chart.yaml` `appVersion` |
| Slice         | 038                           |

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
  --set secrets.bearerHashKey="$(openssl rand -hex 32)" \
  --set secrets.bootstrapToken="$(openssl rand -hex 32)" \
  --set secrets.defaultUserPassword="$(openssl rand -hex 16)" \
  --set secrets.minioRootUser=atlasminio \
  --set secrets.minioRootPassword="$(openssl rand -hex 16)"

# 3. Reach the UI.
kubectl -n security-atlas port-forward svc/security-atlas-web 3000:3000
```

For anything beyond a throwaway cluster, use a pre-created Secret — see
[Secrets](#secrets) — and the [production values](#production).

## What the chart deploys

| Object                     | Kind                                     | Notes                                                                                                                        |
| -------------------------- | ---------------------------------------- | ---------------------------------------------------------------------------------------------------------------------------- |
| `<release>-migrate`        | Job (`pre-install`,`pre-upgrade` hook)   | Runs `bootstrap.sh`: migrations + roles + seed + SCF import + control upload. Idempotent via the `schema_migrations` ledger. |
| `<release>-atlas`          | Deployment + Service                     | Platform server. gRPC :50051 + HTTP :8080. Stateless — scales via `atlas.replicaCount`.                                      |
| `<release>-web`            | Deployment + Service                     | Next.js frontend. :3000. Stateless — scales via `web.replicaCount`.                                                          |
| `<release>-nats`           | StatefulSet + headless Service           | NATS JetStream. `volumeClaimTemplate` persists stream state.                                                                 |
| `<release>-minio`          | Deployment + Service (+ PVC)             | **Optional** bundled artifact store. `minio.enabled`, default `true`. Disable for production + external S3.                  |
| `<release>-minio-bucket`   | Job (`post-install`,`post-upgrade` hook) | Creates the artifacts bucket in the bundled MinIO. Only when `minio.enabled`.                                                |
| `<release>-config`         | ConfigMap                                | Non-secret env (addresses, bucket, region).                                                                                  |
| `<release>-secrets`        | Secret                                   | Inline-rendered credentials — only when `secrets.existingSecret` is unset.                                                   |
| `<release>`                | Ingress                                  | **Optional**. `ingress.enabled`, default `false`.                                                                            |
| `<release>-security-atlas` | ServiceAccount                           | `serviceAccount.create`, default `true`.                                                                                     |

## Values reference

Every key is documented inline in [`values.yaml`](./values.yaml). The
high-traffic ones:

| Key                                                  | Default                                                     | Purpose                                                                                                                                |
| ---------------------------------------------------- | ----------------------------------------------------------- | -------------------------------------------------------------------------------------------------------------------------------------- |
| `image.registry` / `image.repository` / `image.tag`  | `ghcr.io` / `mgoodric/security-atlas` / `""` (= appVersion) | First-party image coordinates.                                                                                                         |
| `atlas.replicaCount` / `web.replicaCount`            | `1` / `1`                                                   | Stateless-tier scale-out.                                                                                                              |
| `postgres.host` / `.port` / `.database` / `.sslmode` | `postgres` / `5432` / `security_atlas` / `disable`          | External Postgres connection. Use `sslmode: require`+ in production.                                                                   |
| `postgres.appUser` / `.migrateUser`                  | `atlas_app` / `atlas_migrate`                               | The two roles (slice 065 role model).                                                                                                  |
| `minio.enabled`                                      | `true`                                                      | Bundle MinIO (dev) or use external S3 (production → `false`).                                                                          |
| `artifacts.s3Endpoint`                               | `""`                                                        | **Required** when `minio.enabled: false`.                                                                                              |
| `artifacts.s3PublicEndpoint`                         | `""`                                                        | Browser-reachable endpoint for download links. Set with bundled MinIO.                                                                 |
| `artifacts.forcePathStyle`                           | `""`                                                        | `true` / `false` / empty (= path-style, as an endpoint is always set). `false` for AWS S3.                                             |
| `oidc.issuer` / `.clientId` / `.redirectUrl`         | `""`                                                        | OIDC relying-party config. Empty issuer = local-user mode.                                                                             |
| `bootstrap.scfCatalog`                               | `/repo/migrations/fixtures/scf-sample.json`                 | SCF catalog the migrate Job imports (path inside the bootstrap image).                                                                 |
| `bootstrap.controlsDir`                              | `/repo/controls/soc2`                                       | Stock control bundles to upload. A missing directory seeds none; empty = the default. A custom path must exist in the bootstrap image. |
| `bootstrap.soc2Crosswalk`                            | `""`                                                        | SOC 2 crosswalk: empty = bundled file, a path = that file instead (it must exist in the bootstrap image), `none` = import none.        |
| `secrets.existingSecret`                             | `""`                                                        | Name of a pre-created Secret. Set this for production.                                                                                 |
| `secrets.*` (inline)                                 | `changeme`                                                  | Placeholder credentials — used only when `existingSecret` is unset.                                                                    |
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

| Key                                           | Used by            | Notes                                                                      |
| --------------------------------------------- | ------------------ | -------------------------------------------------------------------------- |
| `DATABASE_URL_APP`                            | atlas              | RLS-enforced app-role DSN.                                                 |
| `DATABASE_URL_MIGRATE`                        | atlas, migrate Job | BYPASSRLS atlas_migrate DSN. atlas gets it as `DATABASE_URL`.              |
| `ATLAS_APP_PASSWORD`                          | migrate Job        | Sets the atlas_app role password.                                          |
| `BEARER_HASH_KEY`                             | atlas              | HMAC key for `api_keys.token_hash`. `openssl rand -hex 32`.                |
| `ATLAS_BOOTSTRAP_TOKEN`                       | atlas, migrate Job | Pre-shared admin token for control-bundle upload. Rotate after first boot. |
| `ATLAS_DEFAULT_USER_PASSWORD`                 | migrate Job        | Seeded local user password.                                                |
| `ATLAS_OIDC_CLIENT_SECRET`                    | atlas              | Only when `oidc.issuer` is set.                                            |
| `AWS_ACCESS_KEY_ID` / `AWS_SECRET_ACCESS_KEY` | atlas              | S3 credentials. Omit if using IRSA / workload identity.                    |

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
gives the atlas pod `fsGroup: 65532` so the nonroot server can read it (an
explicit `podSecurityContext.fsGroup` wins), and sets
`ATLAS_OIDC_SECRET_KEY_FILE`. Keep the same key across upgrades and on every
replica: changing it means re-entering the client secret on the SSO page.
Unset, the SSO page cannot save a client secret; local login is unaffected.
A malformed key stops the server at boot, in every mode (#2609). For a
throwaway cluster, `secrets.oidcSecretKey` renders it into the inline Secret
instead.

### Mode 2 — inline (dev convenience)

Leave `secrets.existingSecret` empty and the chart renders a Secret named
`<release>-security-atlas-secrets` from the `secrets.*` values. Every
default is the literal placeholder `changeme` — override them all via
`--set` or a private `-f` values file. **Throwaway clusters only.**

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
ALTER ROLE atlas_migrate BYPASSRLS CREATEROLE;
ALTER SCHEMA public OWNER TO atlas_migrate;
```

See `migrations/bootstrap/01-roles.sql` for the full rationale.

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
| 1                                            | `atlas_migrate` | `ATLAS_ISSUER_URL` is set          |
| 1 (+ 2 direct for the lock, + 2 per restore) | `atlas_migrate` | backups turned on                  |

So the ceiling per replica is 12 to 15 pools times `max(4, node CPUs)`: 48
connections for the default 12 pools on a node with 4 CPUs or fewer, 192 on a
16-CPU node. Actual use is far lower when idle. A rolling update runs extra
pods for a while, so leave room for one more replica than you set.

To cap a pool, add `pool_max_conns=N` to the DSN. Do it with `atlas.extraEnv`
entries for `DATABASE_URL` and `DATABASE_URL_APP` (from your own Secret keys),
not in the chart Secret: the migration Job passes `DATABASE_URL_MIGRATE` to
`psql`, which rejects that parameter.

## Upgrades

`helm upgrade` re-runs the migration Job as a `pre-upgrade` hook. The
`schema_migrations` ledger (slice 065) records each applied migration's
basename and skips it on re-run, so the Job applies **only** new
migrations — idempotently. Pin `image.tag` to the platform release you are
upgrading to.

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

`helm lint` + `helm template` are the chart's test surface and run in CI
(`.github/workflows/ci.yml`, job `Helm chart · lint + template`):

```sh
helm lint deploy/helm
helm lint deploy/helm -f deploy/helm/values-production.yaml
helm template t deploy/helm
helm template t deploy/helm -f deploy/helm/values-production.yaml
```

### Manual minikube integration check

A full `helm install` against a live cluster is a manual check (CI does not
spin up a Kubernetes node). To exercise it end-to-end on minikube:

```sh
minikube start
# Bring up an in-cluster Postgres for the check (the chart does not):
kubectl create namespace security-atlas
kubectl -n security-atlas run pg --image=postgres:16-alpine \
  --env=POSTGRES_PASSWORD=devpw --env=POSTGRES_DB=security_atlas \
  --port=5432 --expose
# Install (see Quick start for the full --set list):
helm install security-atlas ./deploy/helm -n security-atlas \
  --set postgres.host=pg --set postgres.migrateUser=postgres \
  --set secrets.postgresMigratePassword=devpw \
  --set secrets.postgresAppPassword=devapppw \
  --set secrets.bearerHashKey=$(openssl rand -hex 32) \
  --set secrets.bootstrapToken=$(openssl rand -hex 32) \
  --set secrets.defaultUserPassword=devuserpw \
  --set secrets.minioRootUser=atlasminio \
  --set secrets.minioRootPassword=atlasminiopw
# Verify the migration hook ran and the pods are healthy:
kubectl -n security-atlas get jobs,pods
kubectl -n security-atlas logs job/security-atlas-migrate
kubectl -n security-atlas port-forward svc/security-atlas-web 3000:3000
```

Expected: the `security-atlas-migrate` Job completes, the atlas / web /
nats / minio pods reach `Running`, and the UI loads on `localhost:3000`.
