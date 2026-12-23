# ADR 0029 — Local Accounts for Invited People

**Status:** Proposed, pending maintainer sign-off

**Date:** 2026-12-22

**Decides:** how a second person gets into an install that has no identity provider, and how that fits the "relying party only, never an IdP" position.

**Ticket:** [#3225](https://github.com/mgoodric/security-atlas/issues/3225). Builds on local sign-in for the first admin and [ADR 0003](0003-oauth-authorization-server.md).

---

## Context

A person reached the product through SSO or SCIM, or was the first admin. A team without an identity provider therefore had one user: no second approver ([ADR 0024](0024-approvals-require-a-second-person.md)), no control owners and no auditor. Atlas already verified local passwords (argon2id) for the first admin.

## Decision

1. **A tenant admin invites a person** by name, email and one role. The roles are the same canonical set role assignment accepts. The admin gets a link to copy; it is also emailed if they ask and SMTP and `ATLAS_PUBLIC_BASE_URL` are set.
2. **The link is the credential.** It carries 256 random bits, works once, expires after seven days, and only its keyed HMAC is stored. The secret sits in the URL fragment (`/login/invite#…`), which browsers do not send, so no server or proxy access log records it. The hash is the shared `bearer.Hasher` of [ADR 0002](0002-bearer-token-storage.md), keyed by `BEARER_HASH_KEY`, as for API keys and SCIM credentials; rotating that key therefore ends open links.
3. **Accepting creates an ordinary local user**: a `users` row, a `local_credentials` row and the invited role, in one transaction with the claim on the link. The person is then signed in exactly as a password login signs in.
4. **A link carries its issuer's authority.** Accepting checks, in the same transaction, that the admin who created or last reissued the link is still an active admin of the tenant; demotion, removal and deactivation by any path (the UI, SCIM, group mappings) therefore end their open links **for good** (`local_invites.ended_at`, set by a database trigger at commit). Making that person an admin again does not bring a link back. The invite stays in the pending list, marked, and a current admin can reissue it, which makes a new link, or cancel it. Only a person's own sign-in can create or reissue one: an API key, a token exchanged from one and a machine client are refused. So is an admin whose account belongs to another organisation, such as a super admin who has switched into this one.
5. **Every dead link answers alike**: used, expired, cancelled, replaced, switched off, unknown, or for an email that has since gained an account. The message says nothing about accounts.
6. **An invite never touches an existing account.** Inviting an email that already has one in the tenant is refused. No password reset is built on this path.
7. **An organisation can turn local invites off** (`tenants.local_invites_enabled`, default on, audited). Off refuses create and reissue and stops links already sent. It does not disable password sign-in for accounts that already exist.
8. **Attempts are rate limited per source IP**, and create, reissue, cancel, accept and the setting change are written to `me_audit_log`. An invite ending because its sender lost admin (point 4) writes no row of its own. Membership removal, SCIM, group mapping and SSO config changes are audited where they are made; role replacement, a hard delete, the upgrade's one-time ending and operator SQL are not. `local_invites.ended_at` keeps the date, and a reissue, which clears it, records it and the previous sender in its `before`.

## Relation to "relying party only"

Atlas is still not an identity provider. It issues no identity to any other application: no other service can authenticate a person against these accounts, and the OAuth authorization server mints atlas tokens for atlas only. A local account is a way to sign in to atlas, as the first admin's already was. SSO remains the recommended route for larger teams.

## Alternatives considered

- **An admin sets the initial password.** The admin then knows another person's password, so "approved by" no longer shows that a second person acted. Rejected.
- **Invite by email only.** A self-host install often has no SMTP relay. Rejected; email is optional.
- **A preview call that says who a link is for.** Another unauthenticated endpoint to rate limit and keep free of oracles, for a greeting. Rejected.
- **The token in the query string or path.** Both are logged by proxies. Rejected.

## Consequences

- Atlas now stores passwords for more than the first admin. Changing and resetting them is [ADR 0030](0030-local-password-change-and-reset.md). There is no multi-factor authentication; an organisation that needs it should use SSO and turn invites off.
- An SSO sign-in is not linked to an existing account that has a local password (`users.ErrIdentityConflict`, #1944). A person invited this way does not move to SSO later with the same email just by signing in. This ADR does not change that rule.
- A lost, unused link is reissued. A forgotten password is reset by an admin ([ADR 0030](0030-local-password-change-and-reset.md)).
- On an install with more than one tenant, password sign-in needs the tenant ID, as before.
