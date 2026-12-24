# Troubleshooting: First-time login

A first-time user installing the docker-compose self-host bundle (slice 037) or the Helm chart (slice 038) lands on `/login`. On a single-tenant install (the default) the page asks only for an email and password: sign in with `ATLAS_DEFAULT_USER_EMAIL` / `ATLAS_DEFAULT_USER_PASSWORD`, with no tenant ID. The email/password form stays available after the first sign-in. If you are locked out of that account, [set its password on the server](../install.md#change-reset-or-recover-a-password) with `atlas-cli users reset-password` (from release 3.0.0). This page walks through every common failure mode.

The bootstrap admin token is the `ATLAS_BOOTSTRAP_TOKEN` you configured, an API key. The server registers it at startup and never writes it to its log. An empty value, or a placeholder such as `changeme`, registers none. It administers API keys and other gRPC and CLI calls. **It does not sign in to the web app**: the HTTP API accepts only JWTs and answers 401 to it.

| Path                  | Command                                                                                              |
| --------------------- | ---------------------------------------------------------------------------------------------------- |
| docker-compose `.env` | `grep ^ATLAS_BOOTSTRAP_TOKEN= deploy/docker/.env`                                                    |
| Helm Secret           | `kubectl get secret <the release's Secret> -o jsonpath='{.data.ATLAS_BOOTSTRAP_TOKEN}' \| base64 -d` |
| Filesystem            | `cat ${ATLAS_DATA_DIR:-/var/lib/atlas}/bootstrap-token`                                              |

The token is **not single-use**: it is an admin API key that stays valid until you [change the configured value](https://github.com/mgoodric/security-atlas/blob/main/docs/SELF_HOSTING.md#bootstrap-credential--rotate-it). Only the file is temporary.

The **Developer sign-in** card on `/login` takes an atlas JWT only. That card is offered only while the install is in first-install state, which means no admin of the bootstrap tenant and no super admin has signed in yet, or a `--reset-bootstrap` (below) has put the install back into it. After such a sign-in (password, invite or SSO; another user's sign-in does not count), `/login` shows only the email and password form, and the web server refuses a pasted token. Set `ATLAS_WEB_DEV_TOKEN_SIGNIN=true` on the `web` service to keep the card available afterwards. See the [configuration reference](../configuration.md#web). If the web server cannot read the install state, it hides the card and refuses token sign-in. The role is checked for the tenant the sign-in names: signing in to another tenant and then switching to the bootstrap tenant does not end the state (a super admin does, from any tenant).

---

## Reading the token file

The server writes the file at each start until someone has signed in. It removes it when an admin signs in as above, and at every later start, whatever the file holds, so a replica that did not handle that sign-in drops its copy when it restarts. Until an admin has signed in, if you change the token or turn it off, delete an existing file yourself.

**Verified on docker-compose:**

```sh
docker compose exec atlas cat /var/lib/atlas/bootstrap-token
# or on the host (the volume is bind-mounted by default):
cat ./atlas-data/bootstrap-token
```

**Verified on Helm:**

```sh
kubectl exec -it deploy/atlas -- cat /var/lib/atlas/bootstrap-token
```

If the file is also gone (someone signed in already) but you have no admin session, follow [Locked out of the web app](#token-was-already-consumed-but-no-session-was-established).

---

## Locked out of the web app { #token-was-already-consumed-but-no-session-was-established }

An admin has signed in, or someone called `/v1/install/mark-first-signin`, so `platform_status.first_signin_at` is set and the file is deleted.

**To get back into the web app**, run `atlas-cli users reset-password --email <address>` on the server. The commands for docker-compose and Helm are under [Change, reset or recover a password](../install.md#change-reset-or-recover-a-password). It needs release 3.0.0 or later, and works only for an existing local account, not an SSO-only one.

**Release 2.1.0** has no such command, and nothing in it changes a local password. The seeded account keeps the `ATLAS_DEFAULT_USER_PASSWORD` it was first started with, even if you have edited `.env` since. If that value is lost, sign in through SSO if you have it configured, or upgrade to 3.0.0 and run the command. No bootstrap token or recovery key signs in on that release either.

**For API key administration only**, `--reset-bootstrap` mints a new admin key. It does not sign in to the web app.

Use the recovery flag on `atlas-cli credentials issue`, with an admin credential as `--token`. An admin API key such as `ATLAS_BOOTSTRAP_TOKEN` resets over gRPC (`--endpoint`), where API keys authenticate. The HTTP API accepts only JWTs, so `--http-endpoint` is used only when `--token` is a super_admin JWT. The atlas gRPC port serves plaintext inside the deployment network, hence `--insecure`.

**On docker-compose:**

```sh
# From a container on the atlas network:
atlas-cli credentials issue \
  --reset-bootstrap --force \
  --endpoint atlas:50051 --insecure \
  --token "$ATLAS_BOOTSTRAP_TOKEN"
```

The `--force` flag is the foot-gun gate: without it the CLI refuses because re-issuing bootstrap after a real user has signed in is rarely the right move. With it, the platform:

1. Clears `platform_status.bootstrap_token_consumed_at` and `first_signin_at`.
2. Mints a fresh admin API key for the tenant of the `--token` credential (your organisation, on a single-tenant install). `--tenant <tenant uuid>`, if you pass it, must be that same tenant. Use it over gRPC, for example with `atlas-cli credentials`.
3. Writes the new token to `${ATLAS_DATA_DIR}/bootstrap-token` (mode 0600).
4. Revokes any recovery key an earlier reset minted.
5. Returns the new bearer plaintext, its `credential_id` and its `expires_at` to stdout.
6. Logs the reset (`reset-bootstrap minted recovery admin credential`) with the new credential id, the caller's credential id and the transport, never the bearer.

`--token` must be an admin API key on an install with one tenant, or a super_admin JWT (with `--http-endpoint http://atlas:8080`) on any install. On an install with more than one tenant an admin API key is refused. `--scope` and `--kinds` are refused with `--reset-bootstrap`.

**A recovery key is not a web sign-in.** The HTTP API refuses the key.
To get into the web UI, set your password with `atlas-cli users reset-password`
(it connects to the database, see `--dsn`) and sign in with email and password.

**The recovery key expires.** It lasts 24h by default. Pass `--ttl` to change that, up to `168h` (7 days). The key cannot be made non-expiring.

**Revoke it after you sign in.** When an admin of the bootstrap tenant or a super admin signs in with a password, an invite or SSO, the platform revokes the recovery key itself. To revoke it yourself:

```sh
atlas-cli credentials revoke --id <credential_id> --endpoint atlas:50051 --insecure --token <your admin token>
```

**On Helm:**

```sh
kubectl exec -it deploy/atlas -- \
  atlas-cli credentials issue \
  --reset-bootstrap --force \
  --endpoint atlas:50051 --insecure \
  --token "$ATLAS_BOOTSTRAP_TOKEN"
```

---

## The platform is up but `/login` returns 500 in fresh-install mode

The `platform_status` singleton row is missing. The migration seeds it; if it has been deleted manually, re-create it. The row is platform-wide metadata — it has no `tenant_id`.

**Verified on docker-compose:**

```sh
docker compose exec postgres psql -U atlas_migrate atlas \
  -c "INSERT INTO platform_status (singleton_lock) VALUES (TRUE) ON CONFLICT DO NOTHING;"
```

**Verified on Helm:**

```sh
kubectl exec -it deploy/postgres -- psql -U atlas_migrate atlas \
  -c "INSERT INTO platform_status (singleton_lock) VALUES (TRUE) ON CONFLICT DO NOTHING;"
```

The CHECK constraint guarantees only one row can exist; the `ON CONFLICT DO NOTHING` makes the recovery idempotent.

---

## The bootstrap-token file shows `0600` but a different user owns it

The docker-compose bundle runs atlas-bootstrap as the container's root user (mapped to a non-root user on the host via `user:` in the compose file). The bootstrap-token file is written by the container; verify the host-side permissions match:

**Verified on docker-compose:**

```sh
ls -l ./atlas-data/bootstrap-token
# Expected: -rw------- 1 <UID> <GID> ... bootstrap-token
```

If `<UID>` is not your user, `sudo cat ./atlas-data/bootstrap-token` (or fix the compose `user:` mapping).

**Verified on Helm:**

Pods run as the non-root user configured in `deploy/helm/atlas/values.yaml`. The file inherits that ownership. `kubectl exec` runs as the pod's user, so `kubectl exec -it deploy/atlas -- cat ...` works without privilege escalation.

---

## I'm running a multi-tenant install and I don't know which tenant the bootstrap admin is in

A single-tenant install is the default (see [ADR 0023](https://github.com/mgoodric/security-atlas/blob/main/docs/adr/0023-single-tenant-experience-by-default.md)), and on one nothing on this page needs a tenant ID. An install becomes multi-tenant only when a super-admin creates a second tenant with `ATLAS_ALLOW_MULTI_TENANT=true` set; see [Tenant membership](../tenant-membership.md#opting-in-to-multi-tenant). The bootstrap admin stays in the bootstrap tenant, `ATLAS_BOOTSTRAP_TENANT`. To list the tenants:

**Verified on docker-compose:**

```sh
docker compose exec postgres psql -U atlas_migrate atlas \
  -c "SELECT id, name FROM tenants;"
```

**Verified on Helm:**

```sh
kubectl exec -it deploy/postgres -- psql -U atlas_migrate atlas \
  -c "SELECT id, name FROM tenants;"
```

One row means a single-tenant install. With several, the recovery `--reset-bootstrap --force` command refuses an admin API key such as `ATLAS_BOOTSTRAP_TOKEN`: pass a super_admin JWT as `--token`, with `--http-endpoint http://atlas:8080`, and the bootstrap tenant's ID as `--tenant` if you need to name it.

---

## See also

- [Install guide](../install.md) — full bring-up steps, the first sign-in and password recovery.
- [First audit](../first-audit.md) — what to do once the first admin is signed in.
