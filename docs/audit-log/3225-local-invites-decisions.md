# #3225 — Invite a second person with a link and a local password — decisions log

Build-time calls. This log does not block merge. The design is in
[ADR 0029](../adr/0029-local-accounts-for-invited-people.md).

- detection_tier_actual: manual_review
- detection_tier_target: integration

(Two repo guards in vitest and ESLint caught a new `atlas_jwt` cookie writer
and a hand-read upstream error body before commit. Review then found the larger ones: a false email-failure message,
a down migration that deleted audit rows, and links that outlived their
issuer's admin role. None shipped.)

## D1 — Seven-day expiry, one role per invite

Long enough to reach someone after a weekend, short enough that a forgotten
link does not stay live. More roles are added on Admin › Users afterwards.

## D2 — Password policy is length only

12 to 128 characters, not the email address. No composition rules (NIST SP
800-63B advises against them). No breached-password list: it would need a
bundled corpus or an outside call.

## D3 — "Requires SSO" is a new per-tenant setting

Nothing on `main` expressed it. A configured IdP does not by itself mean SSO
is required, so it is an explicit switch, default on for invites.

## D4 — Rate limit is per source IP, 10 per minute

The link secret is 256 bits, so guessing is not the risk; the limit bounds
request cost. The token is looked up before any argon2id work. There is no
per-link limit. Limits are per process, as for login.

## D5 — The link's origin is the admin's browser; the emailed one is configured

The copied link uses `window.location.origin`. The emailed link uses
`ATLAS_PUBLIC_BASE_URL`, never the request's Host header.

## D6 — Not built

Password reset and change, multi-factor sign-in, linking a local account to a
later SSO sign-in.

## D7 — The issuer is checked at accept, not on each removal path

Roles change through the admin UI, SCIM and group mappings, so cancelling
links on each path would leave the next new path open. Accept checks once,
with a row lock. Reissue moves the issuer to the reissuer, who now holds the
link.

## D8 — A refused email is logged as its SMTP code only

A relay may quote the message it refused, and the message holds the link.

## D9 — One narrow email race remains

`users` is unique on the exact email. An SSO or SCIM insert of the same
address in another letter case, still uncommitted while a link is accepted,
is not seen. Closing it needs a case-insensitive unique index over existing
rows, which this change does not add.
