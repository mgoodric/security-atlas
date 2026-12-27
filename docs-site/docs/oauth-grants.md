# OAuth grants landing map

> Reference. "Which Go file handles grant X?" answered in one lookup.

The OAuth Authorization Server substrate lives under `internal/api/oauth/` and the supporting primitives under `internal/auth/`. ADR-0003 (`docs/adr/0003-oauth-authorization-server.md`) records _why_ the substrate exists; this page records _where each grant lands_ in the source tree.

The map is sourced by reading `internal/api/oauth/*.go` handler registrations directly — not by inferring from the ADR. Endpoints that are documented elsewhere but not yet registered in `main` are intentionally omitted (no aspirational rows).

## Signing in to an app

An app that signs people in through atlas sends the browser to
`/oauth/authorize` **on the web app's address**, for example
`https://atlas.example.com/oauth/authorize`. The web app forwards that path to
atlas, in the Compose bundle and behind the Helm ingress alike.

Someone already signed in goes straight back to the app with a code. Anyone
else gets the sign-in page, signs in with a password or SSO, and then goes back
to the app. On an install with several tenants, a client bound to no tenant
must send `tenant_id`. The sign-in page shows which organisation the sign-in
is for.

A password, invite or SSO sign-in leaves atlas's `atlas_session` cookie, which
lasts seven days, and `/oauth/authorize` needs only that cookie: an app can be
signed in after the web app's own session has lapsed. **Sign out** ends it.

Two sign-ins don't go back to the app:

- an SSO sign-in that takes longer than ten minutes;
- a sign-in with a pasted token (the developer sign-in), which starts no atlas
  session and so returns to the sign-in page.

After a slow SSO sign-in, start again from the app. After a pasted token, the
sign-in page still has the way back: sign in there with a password or SSO.

One thing to check:

- If your own reverse proxy sends paths straight to atlas, route exactly
  `/oauth/authorize` there on the web app's host, or leave it to the web app.
  Do not route all of `/oauth/`: `/oauth/device` and `/oauth/select-tenant`
  are web pages. The sign-in page and the session cookies are on the web
  app's host, so `/oauth/authorize` must be on it too.

## The discovery document

`/.well-known/openid-configuration` lists where an app sends its requests.

- `authorization_endpoint` is the one a browser opens. It is on
  [`ATLAS_PUBLIC_BASE_URL`](configuration.md#email-smtp-notification-channel),
  the web app's address. With no public URL set it is on the issuer. It never
  comes from the request's headers.
- `issuer`, `token_endpoint`, `jwks_uri` and the other endpoints are on
  `ATLAS_ISSUER_URL`. Tokens carry the issuer and are checked against it.

The web app forwards the document and `/.well-known/jwks.json` to atlas, so
both can be read from the web app's address. A client library takes the
document only from the issuer's own address. The bundles set the issuer to an
internal name (`http://atlas:8080`, `http://atlas-edge:8080` on edge,
`http://<release>-security-atlas-atlas:8080` with Helm), so there:

- an app that can reach that name discovers from it, and sends the browser to
  the public address;
- an app that can't gives its library the endpoints by hand:
  `/oauth/authorize`, `/oauth/token` and `/.well-known/jwks.json` on the web
  app's address.

On an install you configure yourself with `ATLAS_ISSUER_URL` set to the web
app's address (the bundles fix their issuer), an app can read the document
there, sign people in and request tokens. The document also lists
`/oauth/revoke`, `/oauth/introspect` and `/oauth/device_authorization` on that
address, and the web app doesn't forward them: an app that uses them needs your
reverse proxy to route exactly those paths to atlas.

Atlas issues no ID token, so a library that requires one can't
complete a sign-in.

## How to read this page

- The first table maps every registered OAuth endpoint and grant type to the file that owns its handler.
- The "Common validators" table lists cross-cutting helpers the per-grant files all call into.
- The "Where the JWT claims come from" subsection points at the canonical claim shape and explains the tenant-switch contract.
- The "Endpoints not in the OpenAPI spec" callout records a known gap (filed as a separate spillover slice).

## Endpoint and grant map

| Endpoint                                                                           | Grant / RFC                                                        | File                                                                | Common validators called                                                                                                                           | Notes                                                                                                                                                                                                                                                                                                                                                                                                       |
| ---------------------------------------------------------------------------------- | ------------------------------------------------------------------ | ------------------------------------------------------------------- | -------------------------------------------------------------------------------------------------------------------------------------------------- | ----------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------- |
| `GET /.well-known/openid-configuration`                                            | OIDC Discovery 1.0                                                 | `oauth.go` (`serveDiscovery`)                                       | none — pre-marshaled at handler construction                                                                                                       | Pre-marshaled JSON; advertises only endpoints whose handlers have been attached.                                                                                                                                                                                                                                                                                                                            |
| `GET /.well-known/jwks.json`                                                       | RFC 7517 JWKS                                                      | `oauth.go` (`serveJWKS`)                                            | `keystore.KeyStore.Get`                                                                                                                            | Exposes every verification key in the keystore; current signing key always included.                                                                                                                                                                                                                                                                                                                        |
| `GET /oauth/authorize`                                                             | RFC 6749 §4.1 (authorization code) + RFC 7636 §4 (PKCE, S256 only) | `authorize.go` (`AuthorizeEndpoint.ServeHTTP`)                      | `sessions.Store` (read), `oauthclient.Store.Lookup`, `oauthcode.Store.Insert`                                                                      | Plain PKCE method is rejected at both application and DB CHECK layers (P0-189-1). `response_type=token` (Implicit) is rejected (P0-189-4).                                                                                                                                                                                                                                                                  |
| `POST /oauth/token` (`grant_type=authorization_code`)                              | RFC 6749 §4.1.3                                                    | `token.go` (dispatch) → `pkce.go` `buildAtlasClaimsForUser`         | `oauthclient.Store.Verify`, `oauthcode.Store.Consume`, `computePKCEChallengeS256` + `constantTimeEqualString` (`pkce.go`), `tokensign.Signer.Sign` | Redeems an `oauth_auth_codes` row one-shot. PKCE verifier compared constant-time against the stored challenge.                                                                                                                                                                                                                                                                                              |
| `POST /oauth/token` (`grant_type=client_credentials`)                              | RFC 6749 §4.4                                                      | `token.go` (`handleClientCredentials`)                              | `oauthclient.Store.Verify`, `tokensign.Signer.Sign`                                                                                                | Subject becomes `oauth_client:<id>` (machine identity). Per-`client_id` token-bucket rate limit (P0-188-9).                                                                                                                                                                                                                                                                                                 |
| `POST /oauth/token` (`grant_type=urn:ietf:params:oauth:grant-type:token-exchange`) | RFC 8693 §2.1                                                      | `token.go` (`handleTokenExchange`)                                  | `oauthclient.Store.Verify`, `tokensign.Signer.Verify` (signature BEFORE allowlist read — P0-188-5), `tokensign.Signer.Sign`                        | Tenant-switch verb. `super_admin` is _copied_ from the verified subject token, never set true synthetically (P0-188-4).                                                                                                                                                                                                                                                                                     |
| `POST /oauth/token` (token exchange, `subject_token_type=…:token-type:api-key`)    | RFC 8693 §2.1                                                      | `token_apikey.go` (`handleAPIKeyExchange`)                          | `apikeystore.Store.Authenticate` and `RecordExchange`, `tokensign.Signer.Sign`                                                                     | Personal API key for an access token. Per-source-IP limit. See [API authentication](api-authentication.md).                                                                                                                                                                                                                                                                                                 |
| `POST /oauth/token` (`grant_type=urn:ietf:params:oauth:grant-type:device_code`)    | RFC 8628 §3.4                                                      | `device_code_grant.go` (`handleDeviceCode`)                         | `DeviceCodeStore.Consume`, `tokensign.Signer.Sign`                                                                                                 | A denied code answers `access_denied`. Polling-rate enforcement per RFC 8628 §3.5 (`slow_down`) keyed on `device_code` with a 5s floor. One-shot redemption guaranteed by SQL `UPDATE … RETURNING` with `consumed_at IS NULL`.                                                                                                                                                                              |
| `POST /oauth/device_authorization`                                                 | RFC 8628 §3.1, §3.2                                                | `device_authorization.go` (`DeviceAuthorizationEndpoint.ServeHTTP`) | `oauthclient.Store.Lookup`                                                                                                                         | Returns the `user_code` from the unambiguous alphabet `ABCDEFGHJKLMNPQRSTUVWXYZ23456789` (no `0/O/1/I/L`, P0-191-4). 64-byte `device_code` (512 bits of entropy).                                                                                                                                                                                                                                           |
| `POST /oauth/device_authorization/approve`                                         | atlas-internal (not in RFC 8628)                                   | `device_approve.go` (`DeviceApprovalEndpoint.ServeApprove`)         | Web sign-in JWT (`atlas:web_sign_in`); identity snapshot from `authctx`                                                                            | UI hook for the approval page. Any other token, a device-grant token included, gets `403 access_denied`. Snapshot-at-approval contract: the approving user's identity is frozen onto the device code row at approval time, with `super_admin` only when the approver's token carries it and the grant still exists. After being granted super admin, sign in again before approving a device that needs it. |
| `POST /oauth/device_authorization/deny`                                            | atlas-internal (not in RFC 8628)                                   | `device_approve.go` (`DeviceApprovalEndpoint.ServeDeny`)            | OIDC session JWT (slice 190)                                                                                                                       | Marks the device code denied so the CLI poll exits with `access_denied`.                                                                                                                                                                                                                                                                                                                                    |
| `POST /oauth/revoke`                                                               | RFC 7009 §2.1                                                      | `revoke.go` (`RevocationEndpoint.ServeHTTP`)                        | `oauthclient.Store.Verify` (machine path) OR `tokensign.Signer.Verify` (self-revoke path), `revocation.Store.RevokeSignIn`                         | Revoking a token ends its whole sign-in: every token a tenant switch made from it or that it was made from. Returns `200` for unknown / already-revoked / malformed tokens (P0-190-4 — no information disclosure). `401` is reserved for inspector auth failure.                                                                                                                                            |
| `POST /oauth/introspect`                                                           | RFC 7662 §2.1                                                      | `introspect.go` (`IntrospectionEndpoint.ServeHTTP`)                 | `oauthclient.Store.Verify`, `tokensign.Signer.Verify`, `revocation.Store.Ended`                                                                    | Resource-server-only: no self-introspection path. Returns `200 {"active": false}` for revoked / expired / invalid tokens (P0-190-5).                                                                                                                                                                                                                                                                        |

### Endpoints not in the OpenAPI spec

The endpoints listed above are wired in Go but are not currently enumerated in `docs/openapi.yaml`. The discrepancy is tracked separately (spillover from slice 325 — file as a small follow-on slice if not already filed). The OpenAPI spec MUST eventually match the wire reality; this map is the interim source of truth.

### Grants intentionally omitted

| Grant                                                                       | Why omitted                                                                                                                                                                                                                                |
| --------------------------------------------------------------------------- | ------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------ |
| `grant_type=password` (RFC 6749 §4.3 — Resource Owner Password Credentials) | Not implemented. First-party login goes through the OIDC RP and the `/oauth/authorize` + authorization-code + PKCE path. The `internal/auth/password` package hashes human credentials with argon2id but is not exposed as an OAuth grant. |
| `grant_type=refresh_token` (RFC 6749 §6)                                    | Not implemented in v1. Clients re-acquire after the 1-hour access-token lifetime expires. Deferred per ADR-0003 / P0-188-6.                                                                                                                |
| `response_type=token` (RFC 6749 §4.2 — Implicit grant)                      | Rejected at `/oauth/authorize` (P0-189-4). Industry best practice is to use authorization-code + PKCE in its place.                                                                                                                        |

## Common validators

Cross-cutting helpers the per-grant files all call into. The package + symbol names are the strings to `rg` for when navigating the source tree.

| Concern                                | Package                          | Entry-point symbols                                                                                           | Notes                                                                                                                                                       |
| -------------------------------------- | -------------------------------- | ------------------------------------------------------------------------------------------------------------- | ----------------------------------------------------------------------------------------------------------------------------------------------------------- |
| Client credential verification         | `internal/auth/oauthclient`      | `oauthclient.Store.Verify` (hot path), `oauthclient.Store.Lookup` (no-secret path), `oauthclient.Store.Issue` | argon2id `password.Verify` under the hood for constant-time secret comparison. Issuance returns the plaintext exactly once.                                 |
| PKCE S256 verification                 | `internal/api/oauth` (`pkce.go`) | `computePKCEChallengeS256`, `constantTimeEqualString`                                                         | File-local helpers; called from `authorize.go` and from the authorization-code redemption path in `token.go`. S256 is the only PKCE method accepted.        |
| JWT minting and signature verification | `internal/auth/tokensign`        | `tokensign.Signer.Sign`, `tokensign.Signer.Verify`, `tokensign.New`                                           | ES256 only (`tokensign.SignatureAlgorithm`); `AllowedAlgs` is a closed set of one. All JWT mints go through `Sign` — no direct keystore access (P0-188-10). |
| Signing-key resolution                 | `internal/auth/keystore`         | `keystore.KeyStore.Get` (returns active `SigningKey` + full `[]VerificationKey` set)                          | Current key always present in the verification set so freshly-minted tokens verify under their own `kid`. P-256 curve only (`keystore.Curve`).              |
| JWT-claim-extraction middleware        | `internal/auth/jwtmw`            | `jwtmw.Middleware(signer, revoked, opts)`, `jwtmw.FromContext`                                                | Signature verification runs FIRST (P0-190-2). Sets `jwt.AtlasClaims` on the request context. `DefaultCookieName = "atlas_jwt"`.                             |
| Revocation lookup                      | `internal/auth/revocation`       | `revocation.Store.RevokeSignIn`, `revocation.Store.Ended`                                                     | Backs `/oauth/revoke` (writes) and `/oauth/introspect` + the JWT middleware (reads).                                                                        |
| Authorization-code one-shot store      | `internal/auth/oauthcode`        | `oauthcode.Store.Insert`, `oauthcode.Store.Consume`                                                           | One-shot consumption is enforced at the SQL layer (platform-global, see P0-189-3).                                                                          |

## Where the JWT claims come from

The canonical claim shape is `jwt.AtlasClaims` in `internal/auth/jwt/claims.go`. The atlas-namespaced claims locked at canvas OQ #21 Reading D (2026-05-20):

| Claim                     | Go type                  | Meaning                                                                                                                                                                                                                                                                                                                                                                                                                                                                      |
| ------------------------- | ------------------------ | ---------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------- |
| `atlas:idp_issuer`        | `string`                 | The upstream OIDC issuer that authenticated the human. Pinned at code-redemption time; carried unchanged across tenant switches.                                                                                                                                                                                                                                                                                                                                             |
| `atlas:current_tenant_id` | `uuid.UUID`              | The tenant the bearer is currently scoped to. THIS is the only claim that changes on tenant switch — and only via the RFC 8693 token-exchange grant.                                                                                                                                                                                                                                                                                                                         |
| `atlas:available_tenants` | `[]uuid.UUID`            | The set the user is a member of, captured at code-redemption from the `users` table via the BYPASSRLS pool (slice 192). A client bound to a tenant gets a code for that tenant: only it, the person's roles there, and no `atlas:super_admin`.                                                                                                                                                                                                                               |
| `atlas:roles`             | `map[uuid.UUID][]string` | RBAC roles per tenant. Keyed by tenant UUID, value is the role list.                                                                                                                                                                                                                                                                                                                                                                                                         |
| `atlas:api_key`           | `{id, roles}`            | Set only on a token exchanged from a personal API key: the key and its role cap. Its absence means the token is not key-derived.                                                                                                                                                                                                                                                                                                                                             |
| `atlas:web_sign_in`       | `bool`                   | Set only on a web-app sign-in (local password, or `authorization_code` from a browser session) and copied by a tenant switch. Confirming AI proposals, approving AI drafts, mappings, imports and remaps, writing mappings, approving a device, signing out sessions, changing who has access or how people sign in, saving cloud LLM routing, turning Allow self-approval on or off, and setting the bundle gate to advisory or moving it off `mandatory_tests` require it. |
| `atlas:sign_in_id`        | `string`                 | The sign-in a tenant-switched token descends from. Absent on the first token of a sign-in, whose ID is its own `jti`. Sign-out ends every token that shares it. Introspection reports it for every token.                                                                                                                                                                                                                                                                    |
| `atlas:super_admin`       | `bool`                   | Platform-wide super-admin flag. Membership lives in the no-RLS `super_admins` table per slice 198; the claim is _copied_ from the verified subject and can never be synthesized true (P0-188-4).                                                                                                                                                                                                                                                                             |
| `atlas:session_version`   | `int64`                  | The person's session version when the sign-in was checked. A password change or reset raises the version, and an older token is refused. Absent means 0. Introspection reports it too.                                                                                                                                                                                                                                                                                       |

Validation runs in this fixed order in `jwt.Validate`: `iss` → `aud` → `exp` → `nbf` → tenant-scope (`current_tenant_id ∈ available_tenants`). Each check has a named sentinel error (`ErrIssuerMismatch`, `ErrAudienceMismatch`, `ErrExpired`, `ErrNotYetValid`, `ErrTenantOutOfScope`) so the JWT middleware can discriminate.

### Tenant switching never mutates an in-flight claim

`atlas:current_tenant_id` is the only claim that changes when the operator switches tenants in the UI. The change happens by minting a NEW JWT via the RFC 8693 token-exchange grant against `/oauth/token` — never by editing an existing token. The old JWT continues to verify until its `exp`, or until `/oauth/revoke` is called against it or against any token of the same sign-in; the new JWT carries the new `current_tenant_id` and the same `available_tenants[]`. This is the eventual-eviction contract documented in `docs-site/docs/tenant-membership.md`.

## See also

- ADR-0003 — [Internal OAuth Authorization Server](https://github.com/mgoodric/security-atlas/blob/main/docs/adr/0003-oauth-authorization-server.md) (the architectural decision)
- `internal/auth/jwt/claims.go` — canonical claim shape
- `Plans/canvas/09-tech-stack.md` — Authorization Server row (RFC list)
- RFC 9068 — JWT Profile for OAuth 2.0 Access Tokens
- RFC 8693 — OAuth 2.0 Token Exchange
- RFC 8628 — OAuth 2.0 Device Authorization Grant
- RFC 7636 — PKCE
- RFC 7662 — OAuth 2.0 Token Introspection
- RFC 7009 — OAuth 2.0 Token Revocation
- RFC 6749 — OAuth 2.0 Authorization Framework
