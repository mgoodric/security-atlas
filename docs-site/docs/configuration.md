# Configuration reference

This page is the single human-readable reference for every environment
variable a self-hosted security-atlas deployment reads. The
copy-and-edit template is
[`deploy/docker/.env.example`](https://github.com/mgoodric/security-atlas/blob/main/deploy/docker/.env.example);
the bring-up walkthrough is the
[Install quickstart](install.md) and the deeper
[`docs/SELF_HOSTING.md`](https://github.com/mgoodric/security-atlas/blob/main/docs/SELF_HOSTING.md)
guide. This page **documents** those variables; it never replaces the
template — copy `.env.example` to `.env`, then use this page to decide
what each value should be.

<!-- prettier-ignore-start -->
!!! info "How this page stays accurate"

    The variable set below is kept in lockstep with
    `deploy/docker/.env.example` by a drift guard —
    [`scripts/check-config-reference-drift.sh`](https://github.com/mgoodric/security-atlas/blob/main/scripts/check-config-reference-drift.sh)
    (run it locally with `just config-reference-drift-check`). It fails
    if a key in the template is missing from this page, or if this page
    documents a variable the template does not define. The same check
    runs in CI on every PR that touches the page or the template, so the
    reference cannot silently drift from the deployable surface.
<!-- prettier-ignore-end -->

## Reading the table

- **Variable** — the environment-variable name as it appears in
  `.env.example`.
- **Default** — the value shipped in the template. `CHANGE_ME` means
  _you must supply a value_; there is no usable default. For
  secret-typed variables the default column shows a placeholder only —
  this page never prints a real or copy-pasteable credential.
- **Required?** — `yes` means the stack refuses to start until it is
  set; `no` means a sensible default applies and you override only if
  you need to.
- **Scope** — which component reads it: **server** (the `atlas` binary
  and its companion services), **web** (the Next.js frontend), or
  **bootstrap** (the one-shot `atlas-bootstrap` container that seeds the
  first tenant, user, and catalog).

## Security-critical variables

A configuration reference is dangerous precisely because operators
treat it as authoritative. The following variables must be set
deliberately — leaving them at a guessable value or an unsafe toggle is
a deployment vulnerability, not a convenience.

<!-- prettier-ignore-start -->
!!! danger "Set every secret to a unique high-entropy value"

    These variables are **secrets**. Generate each one with
    `openssl rand -hex 32` (a fresh value per variable) and never reuse
    a value across deployments. Never commit a real value — `.env` is
    gitignored for this reason.

    - `POSTGRES_PASSWORD`
    - `ATLAS_APP_PASSWORD` (and the password segment of `DATABASE_URL_APP`, which must match it)
    - `ATLAS_MIGRATE_PASSWORD` (and the password segment of `DATABASE_URL_MIGRATE`, which must match it)
    - `MINIO_ROOT_PASSWORD`
    - `BEARER_HASH_KEY`
    - `ATLAS_BOOTSTRAP_TOKEN`
    - `ATLAS_DEFAULT_USER_PASSWORD`

!!! danger "These toggles change the security posture of the deployment"

    - **`ATLAS_TEST_MODE`** — when set, mounts `POST /v1/test/issue-jwt`,
      which mints arbitrary admin-claim JWTs to any client that can
      reach the server. **DO NOT set this in production.** The default
      (empty) keeps production safe.
    - **`ATLAS_METRICS_FALLBACK_ENABLE`** — when `true`, exposes an
      **unauthenticated** `/metrics` read surface. It is **off by
      default**; if you turn it on, it MUST be gated at the network
      layer (firewall, reverse-proxy ACL, or private subnet). The web
      app forwards `/metrics` to atlas only when `WEB_FORWARD_METRICS=true`;
      with that set, keeping atlas private no longer restricts it.
    - **`ATLAS_SECURE_COOKIES`** — set this to `true` once the
      deployment is behind TLS, so session cookies carry the `Secure`
      flag. A `Secure` cookie over plain HTTP is silently dropped by
      browsers; the default `false` is for local HTTP only.
      With it `true`, the OIDC login flow cookies also take the
      `__Host-` prefix (Path `/`, no Domain), so a sibling subdomain
      cannot plant them; with it `false` they keep their bare names,
      which is the plain-HTTP dev fallback and not for production.
    - **`TRUSTED_PROXY_CIDRS`** — comma-separated CIDR allowlist of the
      reverse-proxy address(es) atlas sits behind. The server walks
      `X-Forwarded-For` **right-to-left**, accepting a hop only while the
      connecting peer is inside one of these CIDRs and stopping at the
      first untrusted hop (the real client). **Off by default** (shipped
      commented out → no proxy trusted → direct TCP peer). A client that
      is not behind one of these proxies **cannot** spoof its source IP by
      forging the header. **SECURITY:** list only your own proxy
      addresses; `0.0.0.0/0` trusts every connection and reopens the
      spoofing vector. The compose bundle defaults it to `WEB_BFF_IP/32`
      (`10.125.0.2/32`), the web container's fixed address, so web's vetted
      client IP is honoured (#2040); keep that entry if you override it.
      Name proxies narrowly: a range such as `10.0.0.0/8` also covers
      compose network gateways, which host-published connections can
      arrive from.
    - **`WEB_TRUSTED_PROXY_CIDRS`** — the same kind of allowlist, read by
      the web container for the proxies in front of **web**. Before any
      request or WebSocket upgrade reaches the app, web replaces
      `X-Forwarded-For` with the one client IP it resolves from its own
      connection and these hops, so a browser-forged header never reaches
      atlas, whether through the login BFF or the `/v1` rewrites
      (upgrades included). Unset means browsers connect to web
      directly. A malformed value stops web at boot. Never `0.0.0.0/0`.
    - **`TRUST_FORWARDED_HEADERS`** — **deprecated** boolean predecessor
      of `TRUSTED_PROXY_CIDRS`. When set to `1` (and `TRUSTED_PROXY_CIDRS`
      is unset) it is mapped to **trust any proxy** (`0.0.0.0/0` + `::/0`)
      for back-compat and the server logs a warning at every boot.
      With every address trusted, the walk never reaches an untrusted
      hop and returns the **left-most** `X-Forwarded-For` entry, which
      is whatever the client wrote unless your proxy **replaces** the
      header rather than appending to it. Any client can then choose
      the IP recorded on its session and the key of every per-IP rate
      limit (login, OAuth client authentication, demo seed), and so
      sidestep those limits. **Off by default** (shipped commented
      out). Set `TRUSTED_PROXY_CIDRS` to your proxy's address instead
      and remove this.
    - **`ATLAS_ENABLE_DEMO_SEED`** — when set to exactly `true`, exposes
      the admin demo-seed surface (`POST /v1/admin/demo/{seed,teardown}`
      and the `/admin/demo` page). Teardown **deletes demo data**: the
      rows a seed added to your organisation, or a whole separate demo
      tenant and every row anchored to it. **Off by default** (shipped
      commented out). Do not enable it on a deployment holding real
      program data.
<!-- prettier-ignore-end -->

## Required

The stack refuses to start until each of these is set. Every
secret-typed entry must be a fresh `openssl rand -hex 32` value.

| Variable                      | Default                                                                           | Required? | Scope             | Description                                                                                                                                                                                                                                                                                                                                             |
| ----------------------------- | --------------------------------------------------------------------------------- | --------- | ----------------- | ------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------- |
| `POSTGRES_PASSWORD`           | `CHANGE_ME`                                                                       | yes       | server            | Postgres superuser password; used by the postgres container only. Secret — supply via `openssl rand -hex 32`.                                                                                                                                                                                                                                           |
| `ATLAS_APP_PASSWORD`          | `CHANGE_ME`                                                                       | yes       | server, bootstrap | Password for the `atlas_app` role the server connects with. The bootstrap container sets it on the role via `ALTER ROLE`; must match the password segment of `DATABASE_URL_APP`. Secret.                                                                                                                                                                |
| `ATLAS_MIGRATE_PASSWORD`      | `CHANGE_ME`                                                                       | yes       | postgres          | Password for the `atlas_migrate` role. A new bundled volume gets it at creation; an older one needs [Database passwords](upgrade.md#database-passwords-existing-compose-installs). Required with an external Postgres too, as a random value of its own. Secret.                                                                                        |
| `MINIO_ROOT_USER`             | `CHANGE_ME`                                                                       | yes       | server            | MinIO root user; doubles as the S3 access key the server uses for the artifacts bucket.                                                                                                                                                                                                                                                                 |
| `MINIO_ROOT_PASSWORD`         | `CHANGE_ME`                                                                       | yes       | server            | MinIO root password; doubles as the S3 secret key. Secret — supply via `openssl rand -hex 32`.                                                                                                                                                                                                                                                          |
| `BEARER_HASH_KEY`             | `CHANGE_ME`                                                                       | yes       | server            | HMAC key for legacy `api_keys.token_hash` (slice 034, retired by slices 197/201 in favor of OAuth 2.0 JWT access tokens). Kept for backward compatibility during the migration window; the server refuses to boot without it; must be ≥ 32 bytes. Rotating it invalidates any remaining legacy API keys. Secret.                                        |
| `ATLAS_BOOTSTRAP_TOKEN`       | `CHANGE_ME`                                                                       | yes       | atlas             | Pre-shared admin API key with no expiry, for the CLI and SDKs on the gRPC port. Registered at every start, so revoking it does not last: once you have your own API keys, **set a new value or `none` and restart** ([how](https://github.com/mgoodric/security-atlas/blob/main/docs/SELF_HOSTING.md#bootstrap-credential--rotate-it)). Secret.         |
| `ATLAS_DEFAULT_USER_EMAIL`    | `admin@example.com`                                                               | yes       | bootstrap         | Email of the default local-mode account created on first boot (no external IdP required).                                                                                                                                                                                                                                                               |
| `ATLAS_DEFAULT_USER_PASSWORD` | `CHANGE_ME`                                                                       | yes       | bootstrap         | Password for the default local-mode account. **Change it immediately after first sign-in** ([how](install.md#change-reset-or-recover-a-password)). Secret.                                                                                                                                                                                              |
| `DATABASE_URL_APP`            | `postgres://atlas_app:CHANGE_ME@postgres:5432/security_atlas?sslmode=disable`     | yes       | server, bootstrap | Connection string for the runtime `atlas_app` role (RLS-enforced — constitutional invariant #6). Replace the `CHANGE_ME` password segment with the same value as `ATLAS_APP_PASSWORD`. The password segment is a secret. The server stops unless it logs in as `atlas_app` (`NOSUPERUSER NOBYPASSRLS`), and if it is the same string as `DATABASE_URL`. |
| `DATABASE_URL_MIGRATE`        | `postgres://atlas_migrate:CHANGE_ME@postgres:5432/security_atlas?sslmode=disable` | yes       | bootstrap         | Connection string for the `atlas_migrate` role used to apply migrations. Replace the `CHANGE_ME` password segment with the same value as `ATLAS_MIGRATE_PASSWORD` (with an external Postgres, with that server's password). The password segment is a secret.                                                                                           |

## Database

| Variable      | Default          | Required? | Scope             | Description                                                                                     |
| ------------- | ---------------- | --------- | ----------------- | ----------------------------------------------------------------------------------------------- |
| `POSTGRES_DB` | `security_atlas` | no        | server, bootstrap | Postgres database name. Change only if you point at an existing database with a different name. |

## Object store and NATS

The object store holds evidence artifacts larger than 1 MB; NATS
JetStream is the durable event substrate. Their host ports are in the
[Ports](#ports) section.

| Variable                       | Default            | Required? | Scope  | Description                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                             |
| ------------------------------ | ------------------ | --------- | ------ | --------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------- |
| `ARTIFACTS_BUCKET`             | `atlas-artifacts`  | no        | server | S3 bucket for evidence artifacts > 1 MB (slice 036). Setting it turns file uploads on; unset, the `/v1/artifacts` routes are not mounted. `atlas` exits at boot if the bucket is unreachable. The bundle points the server at its MinIO with `ARTIFACTS_S3_ENDPOINT=http://minio:9000` in `docker-compose.yml`; `ARTIFACTS_S3_FORCE_PATH_STYLE` (`true`/`false`, on by default when an endpoint is set) selects path-style addressing. Credentials come from the AWS SDK default chain (the bundle passes the MinIO root credentials as `AWS_ACCESS_KEY_ID` / `AWS_SECRET_ACCESS_KEY`). |
| `ARTIFACTS_S3_PUBLIC_ENDPOINT` | (empty)            | no        | server | Endpoint baked into presigned download URLs; must be reachable from browsers (bundled MinIO: set `MINIO_BIND`). Empty falls back to `ARTIFACTS_S3_ENDPOINT`.                                                                                                                                                                                                                                                                                                                                                                                                                            |
| `AWS_REGION`                   | `us-east-1`        | no        | server | Region label sent to the S3 client. MinIO ignores it; any value works. Relevant only when pointing at real AWS S3.                                                                                                                                                                                                                                                                                                                                                                                                                                                                      |
| `NATS_URL`                     | `nats://nats:4222` | no        | server | NATS JetStream evidence-ingest substrate (slice 015). Shipped commented; the bundled `nats` service address is the default. Override **only** to point at an external NATS cluster. When it resolves empty the server falls back to in-process dev mode with no durable buffer — the bundle never does this.                                                                                                                                                                                                                                                                            |

## Cookies and security

| Variable                           | Default                                     | Required? | Scope  | Description                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                 |
| ---------------------------------- | ------------------------------------------- | --------- | ------ | ------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------- |
| `ATLAS_SECURE_COOKIES`             | `false`                                     | no        | server | Marks session cookies `Secure`. Set to `true` once the deployment is behind TLS. A `Secure` cookie over plain HTTP is silently dropped — the `false` default is for local HTTP only. See the [security-critical](#security-critical-variables) note.                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                        |
| `ATLAS_OIDC_STATE_KEY`             | _(derived from `BEARER_HASH_KEY`)_          | no        | server | Key for the HMAC that signs the OIDC login `state` and binds it to the flow's tenant, IdP and nonce (#2177). Must be ≥ 32 bytes and the same on every replica. Unset, a key is derived from `BEARER_HASH_KEY`, so rotating that also restarts in-flight OIDC logins. A set but short value stops the server at boot. Secret — `openssl rand -hex 32`.                                                                                                                                                                                                                                                                                                                                                                                                                                       |
| `OSCAL_SIGNING_KEY`                | _(unset → a new key per start)_             | no        | server | ed25519 key that signs OSCAL audit export bundles: a 32-byte seed (`openssl rand -hex 32`) or a 64-byte private key, hex. Unset, bundles from before and after a restart carry different keys. A malformed value disables export. Secret. See [Set the export signing key](install.md#set-the-export-signing-key).                                                                                                                                                                                                                                                                                                                                                                                                                                                                          |
| `ATLAS_OIDC_ALLOW_PRIVATE_ISSUERS` | `false`                                     | no        | server | Deployment-level opt-in (#2534) letting a tenant's OIDC issuer, and the JWKS and token endpoints its discovery document names, resolve to loopback or a private network (RFC1918, ULA, CGNAT): a self-hosted Keycloak or Authentik on the LAN. Off, every IdP request (SSO preflight, discovery, JWKS, token exchange) refuses internal addresses at dial time, ignores proxies and does not follow redirects. Link-local, including the `169.254.169.254` cloud-metadata address, stays denied either way. Only `true` or `false`; any other value stops the server at boot. Tenant admins cannot change it. **Security:** turning it on lets any tenant admin point sign-in at hosts on the server's private network.                                                                     |
| `ATLAS_OIDC_SECRET_KEY`            | _(unset)_                                   | for OIDC  | server | Base64 of a 32-byte key that seals (AES-256-GCM) the OIDC client secret saved on the SSO page (#2034); `ATLAS_OIDC_SECRET_KEY_FILE` names a 0600 file holding the same and wins when both are set. Same value on every replica. Unset: the SSO page refuses to save a client secret and sign-in through a saved IdP config is refused; local login still works. A malformed value stops the server at boot, even with `ATLAS_OIDC_LOCAL_MODE=true` (#2609). Helm: `oidc.secretKey.existingSecret` mounts it as the `_FILE`. Secrets saved before #2034 were stored unsealed and are refused at sign-in until re-entered. Secret — `openssl rand -base64 32`.                                                                                                                                |
| `ATLAS_OIDC_LOCAL_MODE`            | `false`                                     | no        | server | Dev only (#2034). `true` turns OIDC sign-in off: saved SSO settings are ignored and `/auth/oidc/*` is refused with `400`. Unset or `false`, sign-in uses the tenant's saved SSO config (`oidc_idp_configs`). Only `true` or `false`; any other value stops the server at boot.                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                              |
| `TRUSTED_PROXY_CIDRS`              | `10.125.0.2/32` in compose; unset elsewhere | no        | server | Comma-separated CIDR allowlist of the reverse proxy/proxies atlas sits behind (slice 466). The server walks `X-Forwarded-For` **right-to-left**, accepting a hop only while the connecting peer is inside one of these CIDRs, and stops at the first untrusted hop (the real client) — so a client not behind a listed proxy cannot spoof its source IP. Shipped commented out. The compose bundle defaults it to the web container's fixed `bffnet` address so the login BFF's forwarded client IP is honoured (#2040); keep that entry if you override it. Unset elsewhere: no proxy trusted, direct TCP peer `r.RemoteAddr`. **Security:** list only your own proxy addresses — `0.0.0.0/0` reopens the spoofing vector. See the [security-critical](#security-critical-variables) note. |
| `WEB_TRUSTED_PROXY_CIDRS`          | _(unset → off)_                             | no        | web    | Comma-separated CIDR allowlist of the reverse proxies in front of the **web** container (#2040). Web walks its own connection plus the inbound `X-Forwarded-For` right-to-left through these and replaces the header with the resolved client IP on every request and WebSocket upgrade before the app runs, so atlas (login BFF, `/v1` rewrites and upgrades alike) never sees a browser-forged value. Unset: browsers connect to web directly and the socket peer is the client. Malformed: web exits at boot. **Security:** never `0.0.0.0/0`.                                                                                                                                                                                                                                           |
| `WEB_FORWARD_METRICS`              | _(unset → off)_                             | no        | web    | `true` forwards `/metrics` on the web address to atlas. It asks for no sign-in, so restrict it at the network layer first. Helm: `web.forwardMetrics`.                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                      |
| `ATLAS_BFF_SUBNET`                 | `10.125.0.0/29`                             | no        | server | Subnet of the private web ↔ atlas compose network `bffnet` (#2040). Change it, `WEB_BFF_IP` and `ATLAS_BFF_IP` together, and only if the default collides with a network on the host (`docker compose up` then fails with a pool-overlap error).                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                           |
| `WEB_BFF_IP`                       | `10.125.0.2`                                | no        | web    | The web container's fixed address on `bffnet`. atlas's default `TRUSTED_PROXY_CIDRS` is this address `/32`. Must be inside `ATLAS_BFF_SUBNET` and not its first address.                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                    |
| `ATLAS_BFF_IP`                     | `10.125.0.3`                                | no        | server | atlas's fixed address on `bffnet`, pinned so atlas, which starts first, cannot take `WEB_BFF_IP`. Must be inside `ATLAS_BFF_SUBNET`.                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                        |
| `TRUST_FORWARDED_HEADERS`          | _(unset → off)_                             | no        | server | **Deprecated** boolean predecessor of `TRUSTED_PROXY_CIDRS` (slice 465 → 466). When set to `1` and `TRUSTED_PROXY_CIDRS` is unset, it is mapped to **trust any proxy** (`0.0.0.0/0` + `::/0`) for back-compat and the server logs a warning at every boot; `TRUSTED_PROXY_CIDRS` takes precedence when both are set. Shipped commented out; **off by default**. Trusting every address makes the server take the left-most `X-Forwarded-For` entry, which the client wrote unless the proxy replaces the header, so any client chooses its own session IP and per-IP rate-limit key. Set `TRUSTED_PROXY_CIDRS` instead. See the [security-critical](#security-critical-variables) note.                                                                                                     |

## Observability

security-atlas emits OpenTelemetry natively. With no OTEL endpoint set,
the SDK runs in **no-op mode** — no traces or metrics are exported and
there is zero overhead. Export is strictly opt-in. The variables below
are shipped commented out in the template (default off); the standard
`OTEL_*` variables follow ordinary OpenTelemetry semantics — atlas adds
none of its own.

| Variable                        | Default                                                  | Required? | Scope  | Description                                                                                                                                                                                                                                                                                                                                |
| ------------------------------- | -------------------------------------------------------- | --------- | ------ | ------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------ |
| `OTEL_EXPORTER_OTLP_ENDPOINT`   | _(unset → no-op)_                                        | no        | server | OTLP endpoint for the OTel Collector. When unset, the SDK exports nothing. Set it (e.g. `http://otel-collector:4317`) to enable trace + metric export. The companion `deploy/observability/` bundle ships the receive side.                                                                                                                |
| `ATLAS_DEPLOYMENT_ENVIRONMENT`  | _(unset → omitted)_                                      | no        | server | Free-form label that becomes the `deployment.environment` resource attribute on every span/metric (e.g. `homelab`, `staging`, `production`). When unset, the attribute is omitted.                                                                                                                                                         |
| `ATLAS_METRICS_FALLBACK_ENABLE` | `false`                                                  | no        | server | Opt-in Prometheus `/metrics` scrape endpoint, served **unauthenticated** (same auth-bypass as `/health`). **Off by default.** Turning it on creates an unauthenticated read surface that MUST be network-gated. Prefer the OTLP push path (`OTEL_EXPORTER_OTLP_ENDPOINT`). See the [security-critical](#security-critical-variables) note. |
| `OTEL_EXPORTER_OTLP_PROTOCOL`   | _(unset → SDK default)_                                  | no        | server | OTLP transport: `grpc` (default) or `http/protobuf`. Match your collector's receiver. Standard OpenTelemetry semantics; atlas adds nothing.                                                                                                                                                                                                |
| `OTEL_SERVICE_NAME`             | _(unset → SDK default)_                                  | no        | server | Logical service name stamped on every emitted span/metric. Standard OpenTelemetry semantics.                                                                                                                                                                                                                                               |
| `OTEL_RESOURCE_ATTRIBUTES`      | _(unset → omitted)_                                      | no        | server | Comma-separated `key=value` resource attributes merged onto every span/metric (e.g. `service.namespace=grc,service.version=1.2.3`). Standard OpenTelemetry semantics. `ATLAS_DEPLOYMENT_ENVIRONMENT` is the atlas-specific shortcut for the `deployment.environment` attribute.                                                            |
| `OTEL_TRACES_SAMPLER`           | _(unset → `parentbased_traceidratio` at `0.1`)_          | no        | server | Trace sampler name: `always_on`, `always_off`, `traceidratio`, `parentbased_always_on`, `parentbased_always_off` or `parentbased_traceidratio`. An unrecognized name is logged and treated as unset.                                                                                                                                       |
| `OTEL_TRACES_SAMPLER_ARG`       | _(unset → `1.0` with a ratio sampler named, else `0.1`)_ | no        | server | Ratio for `traceidratio` and `parentbased_traceidratio` (e.g. `0.1` for 10%). An unusable value is logged and treated as unset.                                                                                                                                                                                                            |

## Backups

| Variable                    | Default | Required? | Scope  | Description                                                                                                                                                                                                                                                                                                                                                      |
| --------------------------- | ------- | --------- | ------ | ---------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------- |
| `ATLAS_BACKUP_ENABLED`      | `true`  | no        | server | `false` turns off the in-process backup and restore check; the Helm chart sets it. They need `DATABASE_URL`, and the restore check needs `CREATEDB` on that role. A value that is not a boolean is logged and leaves them on. A local backup written to storage that goes away with the container is logged and recorded with a warning in `backup_runs.detail`. |
| `ATLAS_BACKUP_MAX_DURATION` | `1h`    | no        | server | How long one backup may run, such as `2h` or `90m`. A longer one fails and raises the backup alert. A value that is not a positive duration is logged and ignored.                                                                                                                                                                                               |

## Web

| Variable                     | Default         | Required? | Scope | Description                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                      |
| ---------------------------- | --------------- | --------- | ----- | ---------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------- |
| `NEXT_PUBLIC_API_BASE_URL`   | _(empty)_       | no        | web   | The API base URL the **browser** uses to reach the atlas HTTP API. Leave empty when a reverse proxy fronts both `web` and `atlas` under one hostname (the browser uses same-origin relative URLs). Set an absolute URL only when the browser must reach atlas at a different origin (e.g. dev: `http://localhost:8080`).                                                                                                                                                                                                                                                                                                                                                                                                                                         |
| `ATLAS_WEB_DEV_TOKEN_SIGNIN` | _(unset → off)_ | no        | web   | Offers the "Developer sign-in" card on `/login`, where an atlas access token (a JWT) is pasted in place of an email and password. API keys, the bootstrap token and recovery keys cannot sign in there. **Off by default.** With it off, the card is offered only while the install is in first-install state (no admin of the bootstrap tenant or super admin has signed in yet, or after `atlas-cli credentials issue --reset-bootstrap`). The web server enforces this on every token sign-in, not only by hiding the card, and refuses token sign-in when it cannot read the install state. Only the exact lowercase string `true` opts in. Restart the `web` service after changing it. Locked out? See [First-time login](troubleshooting/first-login.md). |

## Email / SMTP notification channel

The email delivery channel (slice 445) sends a daily digest of a user's unread
in-app notifications to their account email — but **only** if that user has
opted in (Settings → Notifications → Email delivery; default **off**) and the
deployment has SMTP configured. The digest carries summary counts + a deep-link
back into the authenticated app — never the notification details. A kind the
user has turned off **in-app** but not for this channel is still counted (the
same for Slack and webhook), though the page the link opens does not list it.
It is not repeated every day; it can be counted a second time when it was
created within an hour before a digest. When the user changes that channel's
switch for the kind, it counts all unread ones of that kind again, after each
change. Control-owner assignments and stale evidence are not created while in-app
is off for them, so no digest has them. When
`ATLAS_SMTP_HOST` is unset (the default) the channel is **inert**: no mail is
ever sent. The channel sends only; it never receives mail. `ATLAS_SMTP_PASSWORD`
is read from the environment only and is never logged.

The same settings let an admin email a [local invite](install.md#invite-a-second-person).
The link in that email is built from `ATLAS_PUBLIC_BASE_URL`, so set it to
the address your colleagues reach: the bundle's `localhost` default works
only on the host itself. Whenever the base URL ends up empty, invites are
copy-the-link only: outside the bundle when it is unset (a Helm install with
its Ingress enabled has a default from `ingress.host`), and inside it when the
default built from the web port is not a URL and is ignored.

| Variable                        | Default                                                                  | Required? | Scope  | Description                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                    |
| ------------------------------- | ------------------------------------------------------------------------ | --------- | ------ | ------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------ |
| `ATLAS_SMTP_HOST`               | _(unset)_                                                                | no        | server | SMTP relay host. When unset the email channel is inert (no mail sent). Set host + sender to enable email delivery.                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                             |
| `ATLAS_SMTP_PORT`               | `587`                                                                    | no        | server | SMTP submission port. STARTTLS is used opportunistically when the server advertises it.                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                        |
| `ATLAS_SMTP_SENDER`             | _(unset)_                                                                | no        | server | The `From:` address the digest is sent from. Required (together with host) to enable delivery.                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                 |
| `ATLAS_SMTP_USERNAME`           | _(unset)_                                                                | no        | server | SMTP auth username. When set, the channel authenticates with PLAIN auth (over STARTTLS) before sending.                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                        |
| `ATLAS_SMTP_PASSWORD`           | _(unset)_                                                                | no        | server | SMTP auth password. **Secret** — supply a dedicated, least-privilege send-only credential; never logged. Generate/scope per your provider (e.g. `openssl rand -hex 32`).                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                       |
| `ATLAS_SMTP_TIMEOUT`            | `10s`                                                                    | no        | server | Wall-clock cap on a single SMTP dial+send (Go duration string). A slow/unreachable relay fails fast; failures are recorded and re-attempted on the next tick (no hot retry).                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                   |
| `ATLAS_PUBLIC_BASE_URL`         | bundle: `http://localhost:<WEB_PORT>`; Helm with Ingress: `ingress.host` | no        | server | The web app's URL as a person's browser reaches it, used in the approval link [`atlas-cli login`](cli.md#login) prints, in the discovery document's [`authorization_endpoint`](oauth-grants.md#signing-in-to-an-app) and in the digest's "Open your notifications" deep-link. Set it when operators browse from another machine or through a TLS proxy. It is separate from `ATLAS_ISSUER_URL`, which services use and tokens carry. When there is no URL (outside the bundle and without a Helm Ingress with it unset, or in the bundle when the default built from the web port is not a URL and is ignored), the login link and `authorization_endpoint` fall back to `ATLAS_ISSUER_URL` and the digest link to a relative `/notifications` path. The bundle's `ATLAS_ISSUER_URL` is an internal name (`http://atlas:8080`, or `http://atlas-edge:8080` on edge) that a browser usually can't reach. When its Ingress is enabled, the Helm chart sets the default, `ATLAS_PUBLIC_BASE_URL_DEFAULT`, from `ingress.host`. When set, it must be an absolute `http://` or `https://` URL with no user name, password, query, fragment or spaces, or the server does not start. |
| `ATLAS_PUBLIC_BASE_URL_DEFAULT` | set by the compose files or the chart                                    | no        | server | Set by the bundle from `WEB_PORT` (or `EDGE_WEB_PORT`), or by the Helm chart from `ingress.host`, and used when `ATLAS_PUBLIC_BASE_URL` is unset. One that is not a URL, as when the port holds an address (`127.0.0.1:3000`), is ignored with a warning. Operators set `ATLAS_PUBLIC_BASE_URL`, not this.                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                     |

## Slack notification channel

A second delivery channel (slice 543) for the same daily unread-notification
digest, posted to an operator-configured Slack incoming-webhook. Per-user
opt-in (Settings → Notifications → Slack delivery; default **off**). The Slack
message carries summary counts + a deep-link only — never notification details
(minimum disclosure, same discipline as email). When `ATLAS_SLACK_WEBHOOK_URL`
is unset the channel is **inert**. The webhook URL is operator-configured (never
user-controlled, never derived from notification content) and carries a secret
token in its path; it is read from the environment only and is never logged.

| Variable                  | Default   | Required? | Scope  | Description                                                                                                                                                  |
| ------------------------- | --------- | --------- | ------ | ------------------------------------------------------------------------------------------------------------------------------------------------------------ |
| `ATLAS_SLACK_WEBHOOK_URL` | _(unset)_ | no        | server | Slack incoming-webhook URL. **Secret** (carries a token in its path) — never logged. When unset the Slack channel is inert (nothing is posted).              |
| `ATLAS_SLACK_TIMEOUT`     | `10s`     | no        | server | Wall-clock cap on a single Slack POST (Go duration string). A slow/unreachable endpoint fails fast; failures are recorded and re-attempted on the next tick. |

## Generic webhook notification channel

A third delivery channel (slice 543) posting the same minimum-disclosure digest
as a flat JSON payload to an operator-configured endpoint (PagerDuty, a SIEM, an
internal bot). Per-user opt-in (default **off**). Payload = summary counts + a
deep-link only; never notification details. When `ATLAS_WEBHOOK_URL` is unset
the channel is **inert**.

**SSRF safety:** the target URL is operator-configured (not user free-text, not
notification-derived) **and** validated at startup — it must be `https` and must
not resolve to an internal address (loopback, RFC1918, link-local incl. the
`169.254.169.254` cloud-metadata IP, ULA, or CGNAT). A URL pointing at an
internal service is rejected and the channel stays disabled. The optional bearer
token + HMAC signing secret are read from the environment only and are never
logged.

| Variable                    | Default   | Required? | Scope  | Description                                                                                                                                                           |
| --------------------------- | --------- | --------- | ------ | --------------------------------------------------------------------------------------------------------------------------------------------------------------------- |
| `ATLAS_WEBHOOK_URL`         | _(unset)_ | no        | server | Target webhook URL. Must be `https` and must not resolve to an internal address (SSRF guard, validated at startup). When unset the channel is inert.                  |
| `ATLAS_WEBHOOK_BEARER`      | _(unset)_ | no        | server | Optional `Authorization: Bearer` token sent with each POST. **Secret** — never logged.                                                                                |
| `ATLAS_WEBHOOK_HMAC_SECRET` | _(unset)_ | no        | server | Optional HMAC-SHA256 signing key. When set, each POST carries an `X-Atlas-Signature` hex digest of the body so the receiver can verify it. **Secret** — never logged. |
| `ATLAS_WEBHOOK_TIMEOUT`     | `10s`     | no        | server | Wall-clock cap on a single webhook POST (Go duration string). A slow/unreachable endpoint fails fast; failures are recorded and re-attempted on the next tick.        |

## Test-mode

<!-- prettier-ignore-start -->
!!! danger "ATLAS_TEST_MODE mints admin JWTs — never set it in production"

    `ATLAS_TEST_MODE=1` mounts `POST /v1/test/issue-jwt`, which returns a
    1-hour admin-claim JWT for any `{tenant_id, user_id, roles, super_admin}`
    body — to any HTTP client that can reach the server. It exists for the
    Playwright e2e harness. The empty default keeps production safe.

    A `super_admin: true` request also writes a `super_admins` row for the
    token's subject (any UUID), so the live super_admin re-check honours the
    claim. That row is persistent: it outlives test mode, survives unsetting
    `ATLAS_TEST_MODE`, and is not recorded in `super_admin_audit_log`. A
    database that ever ran with test mode on should have its `super_admins`
    table reviewed (`GET /v1/admin/super-admins`) before production use.
<!-- prettier-ignore-end -->

| Variable          | Default   | Required? | Scope       | Description                                                                                                                                   |
| ----------------- | --------- | --------- | ----------- | --------------------------------------------------------------------------------------------------------------------------------------------- |
| `ATLAS_TEST_MODE` | _(empty)_ | no        | server, web | When set to `1`, mounts the e2e JWT-issuance endpoint `POST /v1/test/issue-jwt` (slice 201). **DO NOT set in production — mints admin JWTs.** |

## Demo seed

Populates a realistic dataset (~50 controls, 20 risks, 200 evidence
records, 3 audit periods, plus policies, vendors, and board packs) for
screenshots, recorded walkthroughs, or handing an auditor a populated
instance to explore. The same variable gates both the `/admin/demo` page
and the `atlas-cli demo` commands.

Where the data goes follows the install's tenant count, and seeding never
turns an install multi-tenant on its own:

- **Single-tenant install, fresh:** `atlas-cli demo seed` loads into your
  organisation while it holds no organisation data beyond the stock
  bootstrap seed: no evidence, no risks, no tenant-private framework
  versions, and no controls or policies other than the stock ones. Each
  added row is recorded, and `atlas-cli demo teardown` removes exactly those
  rows and nothing else.
- **Single-tenant install holding real data:** refused. Demo and real data
  are never mixed. Use a separate install, or opt in to multi-tenant.
- **Separate demo tenant** (`--tenant-slug`): needs
  `ATLAS_ALLOW_MULTI_TENANT=true` once any tenant exists, which makes the
  install multi-tenant. Teardown deletes that tenant; beyond that there is
  no supported path back to one tenant (tenants are not merged).

The full rules and refusal messages are in
[demo seed](https://github.com/mgoodric/security-atlas/blob/main/docs/getting-started/demo-seed.md).

<!-- prettier-ignore-start -->
!!! danger "Demo teardown deletes data — leave this off in production"

    `ATLAS_ENABLE_DEMO_SEED=true` exposes `POST /v1/admin/demo/seed` and
    `POST /v1/admin/demo/teardown`. Teardown deletes demo data: the rows a
    seed recorded in your organisation, or a whole demo tenant and every
    row anchored to it. When enabled, the surface stays admin-role
    gated (OPA `admin.rego`), rate-limited to one seed/teardown per client
    IP per 60 seconds, and writes an audit row **before** the seeder runs —
    but none of that substitutes for leaving it off on a deployment holding
    real program data. The seeder also refuses to write into a tenant that
    already holds data or that it did not itself create, so a slug typo
    cannot clobber a real tenant.
<!-- prettier-ignore-end -->

| Variable                 | Default         | Required? | Scope  | Description                                                                                                                                                                                                                                                                                                                                                                                                                                                         |
| ------------------------ | --------------- | --------- | ------ | ------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------- |
| `ATLAS_ENABLE_DEMO_SEED` | _(unset → off)_ | no        | server | Enables the demo-seed surface (slices 205 + 278). Only the exact lowercase string `true` counts — `1`, `yes`, and `TRUE` are all treated as off, deliberately. Shipped commented out; **off by default**, in which case the endpoints return `503` and the "Demo" link is absent from the admin breadcrumb. Restart the `atlas` service after changing it. See [demo seed](https://github.com/mgoodric/security-atlas/blob/main/docs/getting-started/demo-seed.md). |

## Ports

Host-side port mappings. Postgres, NATS and MinIO are published on 127.0.0.1
unless you set their `_BIND` variable. A `_PORT` variable takes a port number only; an address goes in `_BIND`. Change the ports only on a port conflict — the
service-to-service addresses inside the compose network are fixed. When
exposing any of these on a public interface, gate admin/internal ports
(`NATS_MONITOR_PORT`, `MINIO_CONSOLE_PORT`, `ATLAS_GRPC_PORT`) behind a
firewall or reverse proxy rather than binding them to `0.0.0.0`.

| Variable             | Default     | Required? | Scope  | Description                                                                                             |
| -------------------- | ----------- | --------- | ------ | ------------------------------------------------------------------------------------------------------- |
| `POSTGRES_PORT`      | `5432`      | no        | server | Host port mapped to the Postgres container.                                                             |
| `NATS_PORT`          | `4222`      | no        | server | Host port mapped to the NATS client port.                                                               |
| `NATS_MONITOR_PORT`  | `8222`      | no        | server | Host port for the NATS monitoring endpoint. Internal — do not expose publicly.                          |
| `MINIO_PORT`         | `9000`      | no        | server | Host port mapped to the MinIO S3 API.                                                                   |
| `MINIO_CONSOLE_PORT` | `9001`      | no        | server | Host port for the MinIO web console. Admin surface — do not expose publicly.                            |
| `POSTGRES_BIND`      | `127.0.0.1` | no        | server | Address the Postgres port is published on. Bundled Postgres asks for a password; still widen with care. |
| `NATS_BIND`          | `127.0.0.1` | no        | server | Address both NATS ports are published on. NATS has no authentication.                                   |
| `MINIO_BIND`         | `127.0.0.1` | no        | server | Address the MinIO S3 API is published on. Widen it if browsers download from bundled MinIO.             |
| `MINIO_CONSOLE_BIND` | `127.0.0.1` | no        | server | Address the MinIO console is published on.                                                              |
| `ATLAS_HTTP_PORT`    | `8080`      | no        | server | Host port mapped to the atlas HTTP API.                                                                 |
| `ATLAS_GRPC_PORT`    | `50051`     | no        | server | Host port mapped to the atlas gRPC API (Evidence SDK push). Internal — gate behind a proxy if exposed.  |
| `WEB_PORT`           | `3000`      | no        | web    | Host port mapped to the Next.js frontend.                                                               |

## Tenancy and bootstrap

| Variable                                  | Default                                     | Required? | Scope     | Description                                                                                                                                                                                                                                                                                                                                                                                                                                                                                   |
| ----------------------------------------- | ------------------------------------------- | --------- | --------- | --------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------- |
| `ATLAS_BOOTSTRAP_TENANT`                  | `00000000-0000-4000-8000-000000000001`      | no        | bootstrap | UUID of the default tenant the bootstrap container seeds. The solo operator is a single-tenant deployment of the multi-tenant system. Leave the default unless migrating data.                                                                                                                                                                                                                                                                                                                |
| `ATLAS_ALLOW_MULTI_TENANT`                | _(unset → off)_                             | no        | server    | Multi-tenant opt-in ([ADR 0023](https://github.com/mgoodric/security-atlas/blob/main/docs/adr/0023-single-tenant-experience-by-default.md)). Unset, a super-admin cannot create a second tenant (`POST /v1/admin/tenants` returns `403`). Only the exact lowercase string `true` opts in. It gates creation only: an install that already holds several tenants serves normally without it. One-way: there is no path back to a single tenant. Restart the `atlas` service after changing it. |
| `SCF_CATALOG`                             | `/repo/migrations/fixtures/scf-sample.json` | no        | bootstrap | In-container path of the SCF catalog the bootstrap imports (the published `.xlsx` workbook, or JSON). Shipped commented; the default is the bundled sample. Point it at a full SCF release workbook — see `docs/SELF_HOSTING.md` "Bring your own SCF release".                                                                                                                                                                                                                                |
| `CONTROLS_DIR`                            | `/repo/controls/soc2`                       | no        | bootstrap | In-container directory of control bundles (one `control.yaml` per subdirectory) the bootstrap uploads. Shipped commented; the default is the 65 stock controls. Point it at an empty or non-existent directory to seed none.                                                                                                                                                                                                                                                                  |
| `SOC2_CROSSWALK`                          | _(unset → bundled `soc2-tsc-2017.yaml`)_    | no        | bootstrap | In-container path of the SOC 2 crosswalk the bootstrap imports, or `none` to import none. Shipped commented; the default is the bundled agent-drafted file. See `docs/SELF_HOSTING.md` "Bring your own SCF release".                                                                                                                                                                                                                                                                          |
| `ATLAS_OAUTH_TOKEN_RATE_PER_MIN`          | `600`                                       | no        | server    | OAuth token-endpoint rate limit, per `client_id`, per minute (slice 187). Raised above the 60/min library default so the bootstrap container's idempotent control-bundle re-runs (up to ~100 token acquisitions/min) do not exhaust the budget. The `client_credentials` and device-code grants are also limited per client address at twice this rate; see [token endpoint limits](api-authentication.md#token-endpoint-limits). Tune to taste.                                              |
| `ATLAS_OAUTH_CLIENT_AUTH_RATE_PER_MIN`    | `60`                                        | no        | server    | Rate limit, per `client_id`, per minute, on client authentication at `/oauth/introspect` and `/oauth/revoke` (#2041). Counted before the secret lookup, so an unknown `client_id` is throttled the same as a registered one. Over the limit the endpoint answers 429 with `Retry-After`. Each endpoint keeps its own buckets.                                                                                                                                                                 |
| `ATLAS_OAUTH_CLIENT_AUTH_IP_RATE_PER_MIN` | `120`                                       | no        | server    | Rate limit, per caller IP, per minute, on the same two endpoints (#2041). The IP is resolved through `TRUSTED_PROXY_CIDRS`, never a raw `X-Forwarded-For`. Self-revocation with a bearer token presents no `client_id` and is not counted.                                                                                                                                                                                                                                                    |
| `ATLAS_EVALUATE_RATE_PER_MIN`             | `6`                                         | no        | server    | How many manual evaluations (`POST /v1/controls/{id}/evaluate`, Evaluate now) one principal may start per minute (#2479). The whole minute's budget may be spent at once. Over the limit the call answers 429 with `Retry-After`. A refused (403) call spends nothing.                                                                                                                                                                                                                        |
| `ATLAS_NEEDS_ATTENTION_WARN_ROWS`         | `10000`                                     | no        | server    | Row count past which one `GET /v1/needs-attention` source read (the calendar's due dates, the controls list, the risk register) logs a `WARN` with the tenant, source, bands and row count (#2698). The reads are uncapped so the totals stay exact; the warning says when a tenant has reached the size where that should be revisited. It caps nothing.                                                                                                                                     |
| `ATLAS_PDF_RENDER_TIMEOUT`                | `90s`                                       | no        | server    | How long one PDF render (board brief, board pack, questionnaire, walkthrough, policy) may take, as a Go duration. Past it the export answers 503 with `Retry-After`.                                                                                                                                                                                                                                                                                                                          |
| `ATLAS_PDF_RENDER_MAX_CONCURRENCY`        | `2`                                         | no        | server    | How many PDF renders run at once, each a headless Chrome. The others wait in a queue.                                                                                                                                                                                                                                                                                                                                                                                                         |
| `ATLAS_PDF_RENDER_QUEUE_WAIT`             | `15s`                                       | no        | server    | How long an export waits for a render slot before it answers 503 with `Retry-After`. `0s` queues nothing.                                                                                                                                                                                                                                                                                                                                                                                     |
| `ATLAS_PDF_RENDER_MAX_PER_PERSON`         | _(slots - 1, at least 1)_                   | no        | server    | How many renders one person (their sessions and the API keys they issued) may run at once (#3271). Never more than the slots.                                                                                                                                                                                                                                                                                                                                                                 |
| `ATLAS_PDF_RENDER_MAX_PER_TENANT`         | _(slots - 1, at least 1)_                   | no        | server    | The same for one tenant. The server's own default keeps a slot free for another tenant, so a tenant renders one PDF at a time with 2 slots. The docker compose files set `2`, because a self-host usually holds one tenant. Set `1` there if the install hosts more than one tenant. On a single-tenant install with more slots, or without compose (Helm, a bare binary), set it to `ATLAS_PDF_RENDER_MAX_CONCURRENCY`.                                                                      |
| `ATLAS_PDF_RENDER_QUEUE_PER_PERSON`       | `2`                                         | no        | server    | How many exports one person may have waiting for a slot. The next one answers 503 with `Retry-After` at once. `0` queues none.                                                                                                                                                                                                                                                                                                                                                                |
| `ATLAS_PDF_RENDER_QUEUE_PER_TENANT`       | `4`                                         | no        | server    | The same for one tenant. A freed slot goes to the waiting tenant, then person, served longest ago; their last turn is remembered for one queue wait after they go idle.                                                                                                                                                                                                                                                                                                                       |

The `ATLAS_PDF_RENDER_*` limits are kept in memory by each atlas process,
so with N replicas the slots, queue and shares are each up to N times the
configured value.

A value the server cannot use leaves the default in place, and the server
logs a warning naming it at startup. That covers text where a number or a
duration belongs, a negative count, `0` for `ATLAS_PDF_RENDER_MAX_CONCURRENCY`,
`_MAX_PER_PERSON` or `_MAX_PER_TENANT` (it does not mean "no limit"), and `0`
or a negative `ATLAS_PDF_RENDER_TIMEOUT`. Where `0` is meaningful it is used:
`_QUEUE_PER_PERSON` and `_QUEUE_PER_TENANT` queue nothing at `0`, and so does
`ATLAS_PDF_RENDER_QUEUE_WAIT` at `0s` or less. A slot share above the number of
slots counts as that number. An empty value is the same as unset.

With the defaults an export can take up to 105 s (a 15 s queue wait and a
90 s render) before atlas answers. After a render timeout, closing the tab of
the headless Chrome that renders can add up to 5 s. Give a proxy in front of the web app a read
timeout of at least 115 s (10 s above the 105 s), and raise it if you raise
either value. A shorter one ends the export with the proxy's own 504 page
instead of the message telling the user to try again.

### Rate limits are per replica

Every rate limit above, and the fixed local-login throttle (60 attempts
per client IP, then 60/min; 10 per account, then 5/min), is kept in
memory by each atlas process. Nothing is shared between replicas. Behind
a load balancer with N atlas replicas (an HA compose setup, or a Helm
`replicaCount` above 1), a client spread across them gets up to N times
each configured limit. Divide the `*_RATE_PER_MIN` values by your replica
count if you need the stated limit cluster-wide. The login throttle's
limits are not configurable.

Per-IP limits key IPv4 clients on the full address and IPv6 clients on
their `/64` prefix, since one IPv6 customer allocation holds far more
addresses than any limiter could track. An IPv4-mapped IPv6 address
(`::ffff:198.51.100.7`) counts as its IPv4 address.

## Related references

- [Install — self-host quickstart](install.md) — the one-command
  bring-up that consumes these variables.
- [`docs/SELF_HOSTING.md`](https://github.com/mgoodric/security-atlas/blob/main/docs/SELF_HOSTING.md)
  — the deeper deploy guide.
- [`deploy/docker/.env.example`](https://github.com/mgoodric/security-atlas/blob/main/deploy/docker/.env.example)
  — the editable template this page documents.
