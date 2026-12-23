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
3. **Three targets are refused:** yourself (use Settings, which asks for the current password), an account with no local password (SSO only), and a super-admin unless the issuer is one. Without the last rule a tenant admin could take over an install-wide account. The grant belongs to the person, so one on any of their per-tenant accounts counts. For the issuer the account carrying it must be active. For the target a disabled account counts too, because it can be enabled again with its grant still there. The last two are checked again at redemption. The check reads every tenant, so it needs the `DATABASE_URL` pool, and without it no link is issued or redeemed. Removing the membership of the account that holds a grant ends that grant ([#3288](https://github.com/mgoodric/security-atlas/issues/3288)). Ending the grant makes this an ordinary account, so a tenant admin can then issue a reset link for it, as for any local member, unless another of the person's accounts still holds a grant. Before granting super admin again, have the person change their password.
4. **Redeeming signs nobody in.** The person signs in with the password they chose.
5. **A change or reset ends the person's other sessions.** Their `sessions` rows are revoked, unredeemed OAuth codes are consumed, open reset links are cancelled, and the person's session version in `user_session_cutoffs` goes up, so every access token from an earlier version is refused by the API, introspection and token exchange (§8). A change keeps the token that made it; a reset keeps none. **API keys are not revoked**: they are separate credentials with their own revocation. A key that survives a reset can still be exchanged ([#3223](https://github.com/mgoodric/security-atlas/issues/3223)) for a new token that acts as the person, within the key's role cap. Tokens exchanged before the change are refused. A key-derived token cannot change a password or issue a reset link, since either would outlast the key.
6. **A locked-out only admin is recovered by the operator** with `atlas-cli users reset-password`, which needs the database owner's connection. It is audited as `operator:atlas-cli`.
7. **Turning local invites off does not stop resets.** That switch governs who can get an account ([ADR 0029](0029-local-accounts-for-invited-people.md) §7); accounts that already exist keep working and need recovery.

8. **Sessions end by version, not by time** ([#3285](https://github.com/mgoodric/security-atlas/issues/3285)). Each change or reset adds one to the person's session version; no row means 0. A sign-in records the version it was checked against, and it travels with everything made from that check: the `sessions` row, the authorization code, the device approval and the token's `atlas:session_version` claim. So a sign-in that passed its checks before a reset committed, and finishes after it, gets nothing that works. The password login reads the version before the hash. Token exchange and device approval take the version the presented token was accepted at, in the same read that accepted it, which also carries the kept token forward. An API key exchange takes the current version, because keys survive a reset (§5). No host's clock is involved.

Changes, link issue, link redemption and operator resets are written to `me_audit_log`.

## Accepted risks

- **An admin can open a reset link themselves** and then act as that person, including as another admin or as the second approver [ADR 0024](0024-approvals-require-a-second-person.md) relies on. The same is true of an invite link. It leaves a trace: the issue row names the issuer and the redemption row carries `issued_by`, though its actor is the target. The person is not notified; they find their old password no longer works.
- **A person in several tenants has one account per tenant**, and an admin of tenant A resets only the A account. The new sign-in can still switch to tenant B, and its token's role claim lists B's roles, but a session's roles are read from the live rows of its own account id, so none of them takes effect. A super-admin grant is different: it belongs to the person, so §3 checks every account they have.
- **A grant made after a reset** reaches an account whose password an admin may already know. The person notices their own password no longer works, unless they never use that account. Ending the grant makes this an ordinary account, so a tenant admin can then issue a reset link for it, as for any local member, unless another of the person's accounts still holds a grant. Before granting super admin again, have the person change their password.

## Alternatives considered

- **A server-side session check on every token.** Would make every request depend on a session row that token-exchange flows do not create. A per-user version is one indexed lookup beside the existing revocation check.
- **A cutoff time compared with `iat`.** The first version did this. A token signed after the reset, by a sign-in checked before it, passed, and the result depended on the writing host's clock.
- **Checking the password again when the token is signed.** Only the password login has a password to check, and a reset could still commit between that check and the signature.
- **Revoking each token by `jti`.** Atlas does not record the tokens it issues.
- **An admin sets a temporary password.** The admin then knows it. Rejected, as in ADR 0029.

## Consequences

- People who had changed or reset a password before the session version existed sign in once more.
- Every authenticated request by a user makes one more primary-key lookup.
- Self-service "forgot password" by email is not built. A person asks an admin.
