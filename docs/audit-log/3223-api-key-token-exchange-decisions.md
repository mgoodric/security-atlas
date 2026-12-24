# #3223 decisions: exchange a personal API key for an access token

detection_tier_actual: integration
detection_tier_target: integration

The one bug found while building was in the first draft of a test (an admin
route that needs a query parameter), not in the product.

## D1. The ticket also adds issue and revoke-own

No route issued a key bound to a person except the calendar feed, so nothing a
user could create was exchangeable. `POST /v1/me/api-keys` and
`DELETE /v1/me/api-keys/{id}` were added (dispatcher's call, 2026-12-22). The
Settings UI, the list with last use and the client configuration are #3224.

## D2. Personal keys are exchange-only

They carry `purpose = 'api-access'`. gRPC refuses them. Without this, a key with
no kind restriction could push evidence over gRPC whatever its role cap, so a
viewer could write to the ledger.

## D3. A key-derived token is the key, not a session

`jwtmw` gives it the credential shape of a user-bound key (`key_<id>`, the
owner's user id, the cap as the label), so the existing #2431 ceiling applies
with no second rule. Two readers of `user_roles` outside `Decide` now apply
the cap too (`authz.CapRoles`): module access and `GET /v1/me`. The unified
audit log's role probe answers a capped key from its capped live roles
(`authz.IsTenantAuditReader`, #3268).

## D4. Refused at exchange

Anything a token could not carry is refused rather than dropped: a kind list, a
scope predicate, the admin and approver flags, and any other purpose. A rotated
key stays exchangeable until its grace window ends, as it authenticates
everywhere else until then; its token expires no later than the window.

## D5. Revoking a key revokes its tokens, by trigger

`api_key_access_tokens` records each token's `jti`. A trigger on `api_keys`
(revoke and delete) writes those to `oauth_revoked_tokens`. A trigger rather
than Go code so that self, admin, gRPC, deactivation and purge paths cannot
miss it. The exchange locks the key row `FOR SHARE`, so a concurrent revoke
cannot leave a token behind.

## D6. What a key-derived token may not do

Writes on credential-minting routes answer 403
(`keyTokenRefusedPaths` in `internal/api/keytoken_gate.go`), and the JWT
token exchange refuses it. It may still do everything else its roles allow,
including approvals. Refusing AI-proposal confirmation is #3230, which can read
the `atlas:api_key` claim.

Added after review: the same refusal covers writes whose effect outlasts the
key or changes tenant policy: `/v1/admin/users` (assign, revoke, roles, module
access, invites), group role mappings, SSO settings, super-admins, tenants,
AI provider routing (it stores a cloud provider key), `PATCH /v1/tenants/{id}`
(self-approval, gate mode) and audit-period auditor assignment.
#3268 added `PATCH /v1/admin/features/{key}` (module switches) and
`PUT /v1/controls/imports/settings` (the local-LLM opt-in), both tenant policy
(dispatcher's call). `POST /v1/schemas` stays allowed: it is admin-only
tenant content, treated like `POST /v1/controls:upload-bundle`.
`POST /v1/artifacts:upload` stays allowed: it creates no credential and changes
neither access nor tenant policy.
`testdata/keytoken_writes.golden` makes every write route declare itself.
#3230 made confirming AI proposals web-only, and #3329 did the same for
approving AI drafts, mappings, imports and remaps and for writing an
organisation's own mappings. Exception, policy, framework-scope and
risk-acceptance approvals and manual attestations stay allowed; see
[`3329-web-only-approvals-decisions.md`](3329-web-only-approvals-decisions.md).

## D7. Defaults

90-day maximum expiry, required. 10 live personal keys per person. With no
roles named, the least powerful role held. 30 exchanges a minute per source IP,
counted whether they succeed or not: the limiter has no failures-only mode, and
a working client needs a few an hour.

## D8. Command-line logins cannot issue keys

A device-flow token carries `atlas:idp_issuer = atlas-oauth-client`, which the
device approval stamps and a tenant switch keeps. `POST /v1/me/api-keys`
refuses it, since it is what a tool holds. It may still revoke a key. A person
who hands a tool their browser session is not detectable (the limit #3230
documents).

## D9. Personal keys are not rotated

The admin rotate route returns the successor's secret to the caller. Its
refusal for another user's key was skipped for a super-admin or admin-key
caller, and a rotation restarts the expiry. `apikeystore.Rotate` therefore
refuses `purpose = api-access` for everyone. The owner revokes and creates.
