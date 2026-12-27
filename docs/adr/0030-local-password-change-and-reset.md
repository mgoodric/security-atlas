# ADR 0030 — Changing and Resetting a Local Password

**Status:** Proposed, pending maintainer sign-off

**Date:** 2026-12-23

**Decides:** how a local account's password is changed, reset and recovered, and what that does to sessions.

**Ticket:** [#3226](https://github.com/mgoodric/security-atlas/issues/3226). Follows [ADR 0029](0029-local-accounts-for-invited-people.md).

---

## Context

A local account had no way to change its password, and a forgotten one had no path at all. Atlas access tokens are stateless JWTs with a one-hour life, so deleting `sessions` rows alone does not end a signed-in browser.

## Decision

1. **A person changes their own password** in Settings by giving the current one. Only a signed-in person can: an API key or machine client cannot. Wrong guesses are rate limited per user.
2. **An admin issues a reset link**, on the same terms as an invite link: 256 random bits, only the keyed HMAC stored, the secret in the URL fragment, single use, one uniform answer for every dead link, per-IP limit, and the issuer's admin standing re-checked when the link is redeemed. It lasts **24 hours**, not the invite's seven days, because it takes over an account that already holds work. One link is open per person; issuing again replaces it. The admin never sees or chooses the password, and the product does not email the link.
3. **Three targets are refused:** yourself (use Settings, which asks for the current password), an account with no local password (SSO only), and a super-admin unless the issuer is one. Without the last rule a tenant admin could take over an install-wide account. The grant belongs to the person, so one on any of their per-tenant accounts counts. For the issuer the account carrying it must be active. For the target a disabled account counts too, because it can be enabled again with its grant still there. The last two are checked again at redemption. The check reads every tenant, so it needs the `DATABASE_URL` pool, and without it no link is issued or redeemed. Removing the membership of the account that holds a grant ends that grant ([#3288](https://github.com/mgoodric/security-atlas/issues/3288)). Ending the grant makes this an ordinary account, so a tenant admin can then issue a reset link for it, as for any local member, unless another of the person's accounts still holds a grant.

   **Super admins see that a grant ended** ([#3530](https://github.com/mgoodric/security-atlas/issues/3530)). The Super admins page lists the 50 newest `super_admin_revoke` rows of `super_admin_audit_log` with the cause each records: a demotion, a removed membership, or a SCIM reactivation. Demotions written before #3530 record none and are shown that way. The list is served only to super admins and names the person whose grant ended, by display name or, when that is blank, the local part of their email; it carries no actor, organisation or email, since a tenant admin in an organisation the reader cannot see may have ended it. No notification is sent: no existing kind says this, and a new one would need its own cross-tenant writer.

   **A new grant is refused after a reset link** ([#3377](https://github.com/mgoodric/security-atlas/issues/3377)). The server answers 409 while any account of the person's that can sign in has a password whose latest event is a redeemed link, whoever issued it. The person changing that password in Settings clears it, as does `atlas-cli users reset-password` (§6). A refusal, not a confirmation: there is always one of those two ways forward, and a confirmation would let the granter accept a risk the person can remove. The event is read from `me_audit_log`, written in the same transaction as the password, so an account with no such event has never been reset by a link. An account with no local password is not affected, and neither is a grant already held. Redeeming a link and granting take one advisory lock, so neither can miss the other; a redemption takes its connection before the lock, like the other paths.

4. **Redeeming signs nobody in.** The person signs in with the password they chose.
5. **A change or reset ends the person's other sessions.** Their `sessions` rows are revoked, unredeemed OAuth codes are consumed, open reset links are cancelled, and the person's session version in `user_session_cutoffs` goes up, so every access token from an earlier version is refused by the API, introspection and token exchange (§8). A change keeps the token that made it; a reset keeps none. **API keys are not revoked**: they are separate credentials with their own revocation. A key that survives a reset can still be exchanged ([#3223](https://github.com/mgoodric/security-atlas/issues/3223)) for a new token that acts as the person, within the key's role cap. Tokens exchanged before the change are refused. A key-derived token cannot change a password or issue a reset link, since either would outlast the key.
6. **A locked-out only admin is recovered by the operator** with `atlas-cli users reset-password`, which needs the database owner's connection. It is audited as `operator:atlas-cli`.
7. **Turning local invites off does not stop resets.** That switch governs who can get an account ([ADR 0029](0029-local-accounts-for-invited-people.md) §7); accounts that already exist keep working and need recovery.

8. **Sessions end by version, not by time** ([#3285](https://github.com/mgoodric/security-atlas/issues/3285)). Each change or reset adds one to the person's session version; no row means 0. A sign-in records the version it was checked against, and it travels with everything made from that check: the `sessions` row, the authorization code, the device approval and the token's `atlas:session_version` claim. So a sign-in that passed its checks before a reset committed, and finishes after it, gets nothing that works. The password login reads the version before the hash. Token exchange and device approval take the version the presented token was accepted at, in the same read that accepted it, which also carries the kept token forward. An API key exchange takes the current version, because keys survive a reset (§5). No host's clock is involved.

9. **Changing who has access, or how people sign in, takes a web sign-in** (`atlas:web_sign_in`: a password login, or a code issued to a browser session). This covers invites, the invite switch, password-reset links, the SSO provider, SCIM credential issue, granting and demoting super admin, assigning and revoking tenant roles, per-member module access, group-role mappings, assigning and removing audit-period auditors, signing out sessions (one or all others), changing an organisation's `allow_self_approval`, setting its `bundle_gate_mode` to `advisory` or changing it from `mandatory_tests`, and saving cloud LLM routing (`PUT /v1/admin/llm-routing`). Demoting is gated because one super admin's stolen token could remove all the others, and only a web sign-in can grant them back. A token from an API key, a machine client or a command-line login gets 403 `web_sign_in_required`, whatever its roles. Otherwise a stolen command-line token could make itself a browser sign-in, give itself more, or sign the owner out.

   `allow_self_approval` switches off the second-person rule of [ADR 0024](0024-approvals-require-a-second-person.md), so a stolen command-line token could otherwise request and approve alone. An `advisory` bundle gate accepts controls whose tests fail, a gate moved off `mandatory_tests` accepts controls with no tests (so failing tests can be removed instead), and saved LLM routing sends the tenant's drafting to whoever's provider account the caller names; clearing the routing (`DELETE`) reverts to the local model and stays open. `PATCH /v1/tenants/{id}` carries other settings that stay open, so for its two the check is in the handler: each value is compared with the stored one under a lock on the tenant row, sending the stored value is no change, and a refused request writes nothing.

   Open to a command-line login with the right role: issuing, rotating and revoking machine keys; revoking a SCIM credential; cancelling an open invite; creating a tenant, which a super admin may join as its admin; seeding the demo tenant, whose generated password the HTTP route discards; and the bootstrap reset (`POST /v1/admin/install/reset-bootstrap`), which is a way back in after a lockout and which an admin API key reaches over gRPC in any case. A rotate never hands anyone another user's key, admins included. `internal/api/testdata/websignin_writes.golden` classifies every privileged write route as web or open, with the reason, and a test fails when a new one is missing.

   **The way back in** when nobody can sign in to the web app is §6: `atlas-cli users reset-password`, then a password login, which is a web sign-in. A bootstrap or recovery key is not one, and does not sign in to the web app.

10. **Ending a session ends its tokens**, from Settings or with `POST /auth/logout`. (`POST /oauth/revoke` ends one sign-in's tokens and leaves the session row.) Each token minted from a session is recorded on the session row by its ID; ending the session puts those IDs on the revocation list, and no further code from it is redeemed. `POST /auth/logout` has only the cookie, and row-level security needs a tenant: it takes `X-Tenant-Id`, or the sole tenant of a single-tenant install, and answers 400 otherwise, keeping the cookie. Naming a tenant that does not hold the session (a switched-to one, say) ends nothing and answers 404, keeping the cookie, with the same body as for an unknown session. A request with no cookie, or a repeat in the right tenant, answers 204. A command-line login approved from the browser is its own sign-in and is not ended; a password change or "sign out other devices" ends it. **Limit:** a session that has expired is no longer listed, so a token minted shortly before it expired lasts its remaining life, up to an hour; "sign out other devices" still ends it.

Changes, link issue, link redemption and operator resets are written to `me_audit_log`.

## Accepted risks

- **The check on a new super admin grant (§3) reads the latest password event.** It establishes that the event was not a redeemed reset link. It does not establish who chose the current password, so the person granting confirms with the person that they changed it themselves.
- **An admin can open a reset link themselves** and then act as that person, including as another admin or as the second approver [ADR 0024](0024-approvals-require-a-second-person.md) relies on. The same is true of an invite link. It leaves a trace: the issue row names the issuer and the redemption row carries `issued_by`, though its actor is the target. The person is not notified; they find their old password no longer works.
- **A person in several tenants has one account per tenant**, and an admin of tenant A resets only the A account. The new sign-in can still switch to tenant B, and its token's role claim lists B's roles, but a session's roles are read from the live rows of its own account id, so none of them takes effect. A super-admin grant is different: it belongs to the person, so §3 checks every account they have.

## Alternatives considered

- **A server-side session check on every token.** Would make every request depend on a session row that token-exchange flows do not create. A per-user version is one indexed lookup beside the existing revocation check.
- **A cutoff time compared with `iat`.** The first version did this. A token signed after the reset, by a sign-in checked before it, passed, and the result depended on the writing host's clock.
- **Checking the password again when the token is signed.** Only the password login has a password to check, and a reset could still commit between that check and the signature.
- **Revoking each token by `jti`** on a password change. Atlas records only the tokens minted from a session (§10), not switched-tenant, device-grant or API-key ones.
- **An admin sets a temporary password.** The admin then knows it. Rejected, as in ADR 0029.

## Consequences

- People who had changed or reset a password before the session version existed sign in once more.
- Every authenticated request by a user makes one more primary-key lookup.
- Self-service "forgot password" by email is not built. A person asks an admin.
