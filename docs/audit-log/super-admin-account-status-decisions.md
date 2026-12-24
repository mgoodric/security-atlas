# Super admin grants and account status

detection_tier_actual: manual_review
detection_tier_target: integration

An account is usable only when `status = 'active'` and `active`. Extends the
3288 decisions (D3) to every reader and writer of grants.

## D1: SCIM refuses to deactivate the last usable super admin

The #2261 rule that a deprovision is never refused still holds for tenant
admins. This one account is the exception: allowing it would leave the install
with nobody able to administer it. The person stays active. Nothing promises
that the identity provider retries, so the refusal is recorded after the
rollback, in its own transaction: a `user.deprovision_refused` row in
`scim_audit_log`, a warning in the server log and a notification to the super
admins. At a refusal the only super admin who can sign in is the account in
question, so the notification reaches that account alone; the audit row and the
log line are what reach anyone else. A tenant admin who reads the row sees
`reason: last_active_super_admin`; that is deliberate, so they know why the
deactivation was refused.

## D2: a grant is ended at reactivation, not at deactivation

A deactivated account's grant does nothing, so it stays until SCIM reactivates
the account. It is then ended if another usable grant exists. If none does it
is kept: that is how such an install gets a super admin back. The platform
audit row names the SCIM credential as the actor.

## D3: removal when no grant is usable

Removal is allowed and the grant kept. No working super admin is lost, and
deleting the row would leave nothing to restore.

## D4: decisions rest on reads made under the lock

SCIM and membership removal take the super admin lock before they read the
account or the grant. A SCIM request that sets `active` therefore takes it even
when nothing changes.

## D5: the seed writes the default account once

`seed.sql` runs on every bootstrap. The user, password and grants are written
only by the run that creates the user row, and name the fixed seed id. The row
is skipped when that id exists or the tenant has the address in any case. A
re-run cannot tell a removed grant from one never written, so it restores
neither; the upgrade notes give a query that finds missing and misplaced
grants.

## D6: SCIM keeps some addresses

An account keeps its address against SCIM when SCIM did not create it, or it
holds `admin` in the tenant or a `super_admin` grant on any of the person's
rows, however the role was granted.

A request that sets `active` to false is never refused because of the address.
The stored address stays, the rest is applied, the answer is 200 with the stored
`userName`, and the audit detail carries `address_kept: true`. So a person who
leaves does not stay active, whatever `userName` their identity provider sends.
The 409 of D1 still applies. The same holds for an account SCIM may rename when
another account has the new address, ignoring case, and for a PUT whose
`userName` is missing or blank. When the address is kept and the request gave no
name, the stored display name stays.

Any other PUT or PATCH naming a different address for a kept account, ignoring
case, answers 403, applies nothing and writes a
`user.address_change_refused` row with a warning in the server log. The 403
text does not say why the account keeps its address. The same address in
another case, or with blanks around it, is accepted and the stored spelling
kept.

This does not let a later reactivation bring a new address in: it was never
stored, deactivation removes neither role, and a request that reactivates and
renames is judged on the roles before D2 ends a grant. One case remains: an
account SCIM created that holds only `super_admin` loses the grant on
reactivation, and a later request can rename it as an ordinary account.

The roles are read under the tenant's admin roster lock and the super_admin
lock. So a PUT takes both locks, as does a PATCH naming `userName`. `emails` is
ignored on every account, as before: it never writes the address.

A PUT without `userName` answers 400 unless it sets `active` to false. A rename
to an address the unique constraint rejects answers 409. A PUT without `active` changes neither
`status` nor `active`; POST without it still creates an active account.

POST does not adopt an existing account; it answers 409 as before.

Left as is: SCIM group membership still derives roles for any member, through
the mappings an admin configured, admin included. This is documented for
operators. It also means a group-derived admin role can be removed by the IdP,
the account renamed and the role granted again; an IdP trusted to grant admin
can already do as much.
