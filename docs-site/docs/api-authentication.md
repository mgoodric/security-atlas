# API authentication

> How a script or an assistant calls the `/v1` API as you.

`/v1` accepts only short-lived access tokens. An API key sent to `/v1` is
refused with `401`. A script keeps a **personal API key** and exchanges it
at `/oauth/token` for a token whenever it needs one. The key goes to the
token endpoint and nowhere else.

For an AI assistant, use **Settings > AI assistants** instead; see the
[MCP server guide](mcp.md). The same keys are listed and revoked there.

## 1. Create a personal API key

Create it from a signed-in web or password session; a command-line
(`atlas-cli` device flow) login cannot create keys. [Getting started](getting-started.md#3-sign-in-and-get-credentials)
shows how to get `$TOKEN` from a script.

```sh
export ATLAS=http://localhost:8080
umask 077
RESPONSE=$(curl -fsS -X POST "$ATLAS/v1/me/api-keys" \
  -H "Authorization: Bearer $TOKEN" -H 'Content-Type: application/json' \
  -d '{"label": "reporting script", "ttl_seconds": 2592000, "roles": ["viewer"]}')
# umask does not tighten a file that already exists
touch ~/.atlas-api-key; chmod 600 ~/.atlas-api-key
printf '%s' "$RESPONSE" | jq -r .bearer_token > ~/.atlas-api-key
KEY_ID=$(printf '%s' "$RESPONSE" | jq -r .id); echo "$KEY_ID"
unset RESPONSE
```

The key is shown once. Keep the printed id: you need it to revoke the key. A
personal key cannot be rotated; revoke it and create another.

| Field         | Rule                                                                                                                              |
| ------------- | --------------------------------------------------------------------------------------------------------------------------------- |
| `ttl_seconds` | Required. At most `7776000` (90 days).                                                                                            |
| `roles`       | The most the key may do. Each role must be one you hold. Left out, the key gets your least powerful role (`viewer` for an admin). |
| `label`       | Optional, at most 100 characters.                                                                                                 |

You can hold 10 live personal keys.

## 2. Exchange the key for a token

`curl` reads the key from the file, so it stays out of your shell history
and the process list.

```sh
ACCESS=$(curl -fsS -X POST "$ATLAS/oauth/token" \
  --data-urlencode 'grant_type=urn:ietf:params:oauth:grant-type:token-exchange' \
  --data-urlencode 'subject_token_type=urn:security-atlas:oauth:token-type:api-key' \
  --data-urlencode "subject_token@$HOME/.atlas-api-key" \
  | jq -r .access_token)

curl -fsS -H "Authorization: Bearer $ACCESS" "$ATLAS/v1/risks"
```

The token lasts an hour at most, and never past the key's expiry;
`expires_in` in the response says how long. There is no refresh token:
exchange the key again.

## What the token can do

- It acts as you, in the key's tenant.
- It holds your live roles, limited to the key's `roles`. A role taken from
  you stops working on tokens already issued.
- It cannot create, rotate or revoke credentials, create a calendar feed
  URL, approve a device sign-in, or be exchanged again.
- It cannot change who can sign in, what they may do, or tenant policy:
  users, roles, invites, audit-period auditors, group role mappings, SSO
  settings, AI provider routing or tenant settings such as self-approval,
  switching a module on or off and the control import local-LLM setting.
  Sign in for that.
- It never carries super-admin.

## 3. Revoke a key

```sh
curl -fsS -X DELETE "$ATLAS/v1/me/api-keys/$KEY_ID" -H "Authorization: Bearer $TOKEN"
```

Revoking a key also ends every token issued from it. The same happens when
an admin revokes it, or when you are deactivated or removed from the tenant.

## Refusals

| Response              | Meaning                                                                                                       |
| --------------------- | ------------------------------------------------------------------------------------------------------------- |
| `401 invalid_grant`   | The key cannot be exchanged: unknown, revoked, expired, rotated out, or not a personal key.                   |
| `403 invalid_target`  | `atlas:target_tenant_id` named a tenant other than the key's.                                                 |
| `429 invalid_request` | More than 30 exchanges a minute from one address. Wait for `Retry-After`, and reuse a token until it expires. |

Keys with no owner (`atlas-cli credentials issue`, the Settings API tokens
page), calendar feed tokens and policy sync keys cannot be exchanged.

## Token endpoint limits

`POST /oauth/token` limits the `client_credentials` and device-code grants per
client address, at twice `ATLAS_OAUTH_TOKEN_RATE_PER_MIN` a minute, and API
key exchanges at 30 a minute per address. Tenant switching and SSO sign-in
have no address limit.

The authorization-code grant (used by apps that sign people in through atlas;
the web app does not start this flow today) instead limits how many codes are
looked up at once, to half the database pool in each atlas process, to bound the
database load these requests can cause. A request over that waits up to five
seconds for its turn, and a lookup gets two seconds. A request that is turned
away gets `503 temporarily_unavailable` with `Retry-After`. Its code is normally
still valid, so send it again; if the retry gets `invalid_grant`, start sign-in
again. A code that atlas could not have issued is answered `invalid_grant`
without a lookup. A flood that arrives faster than codes can be looked up still
turns some requests away, and atlas logs a warning at most once a minute while
it does.

Atlas and web must each be told which proxies to
believe, or many clients count as one address and can use up each other's
allowance. That stops assistants renewing, machine clients getting tokens and
command-line device logins:

| Deployment                        | Shared until you set it   | Setting                                                                                                                                     |
| --------------------------------- | ------------------------- | ------------------------------------------------------------------------------------------------------------------------------------------- |
| Helm, default                     | Everyone                  | `atlas.trustedProxyCIDRs` to the web pods' range; behind an Ingress also `web.trustedProxyCIDRs` to the controller's                        |
| `docker-compose.edge.yml`         | Everyone behind web       | `TRUSTED_PROXY_CIDRS`, added to `atlas-edge`'s environment, naming web                                                                      |
| A reverse proxy in front of web   | Everyone behind the proxy | `WEB_TRUSTED_PROXY_CIDRS` on web, naming the proxy                                                                                          |
| A load balancer in front of atlas | Everyone behind it        | `TRUSTED_PROXY_CIDRS` on atlas: add the load balancer and keep web's address or range in the list (the bundle's default is `10.125.0.2/32`) |
| The self-host bundle, no proxy    | Nothing: atlas trusts web |                                                                                                                                             |
