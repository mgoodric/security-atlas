# 3262: invites end for good — build-time decisions

detection_tier_actual: manual_review
detection_tier_target: integration

The deadlock, the reviving link and the unmarked dead links were found by
reading the #3240 diff. All three are testable against real Postgres.

## D1 — `ended_at`, not `cancelled_at`

A cancelled invite leaves the pending list and cannot be reissued. An ended
one stays listed, marked, so another admin can reissue it. Reissue is the only
thing that clears `ended_at`, and it replaces the secret.

## D2 — Deferred triggers, not a call at each removal site

The admin API, SCIM, the group-role reconciler, SSO config removal and
operator SQL all write `user_roles` or `users`. A trigger covers each, and any
later one. It runs at commit, so a role replacement that deletes and re-adds
admin ends nothing. Ending writes no audit row of its own. Membership removal,
SCIM, group mapping and SSO config changes are audited where they are made;
role replacement, a hard delete, the upgrade backfill and operator SQL are not.
`ended_at` keeps the date (for the backfill, the upgrade's). A reissue clears
it, so its audit row carries the old date and sender in `before`. A hard delete of the sender ends their invites too.

## D3 — Lock order

Create, reissue and accept take the admin-roster lock (`users.LockAdmins`)
before anything else, as every admin removal does. Accept takes it before it
claims the invite row, because the trigger updates that row while the remover
holds the roster lock. A writer that changes admin standing without the roster
lock (hand-run SQL) can still deadlock with an accept; Postgres aborts one.

The address lock (D5) comes after the roster lock and before the user row. An
SSO sign-in's upsert takes it that way by itself (the insert trigger runs
before the conflicting row is locked). A SCIM replace would lock the row
first, so it takes the address lock itself before it updates.

A tenant with no `tenants` row can no longer create or accept an invite. Every
real creation path inserts that row, and role changes already refuse without
it.

## D4 — Who may issue

`invites.Actor.SignedIn` is set only for a person's own sign-in, so the store
refuses a key bound to an admin even if a route ever accepted one. The
server's key-token gate still refuses the request first.

## D5 — Letter-case email race (3225 D9): narrowed

Every `users` insert, and every change of address beyond letter case, takes a
transaction advisory lock on (tenant, lower(email)). Accept takes the same
lock before it looks for an account, so an uncommitted SSO or SCIM insert is
waited for and then seen. A case-insensitive unique index was not added: it
can fail on existing rows.

What remains: `users` is unique on the exact address only. An SSO or SCIM
request that looked for the account before the accept committed, then inserts
it in another letter case, still creates a second account. Accept no longer
misses an uncommitted insert; closing the rest needs that unique index.
