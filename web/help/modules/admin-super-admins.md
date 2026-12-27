---
id: admin-super-admins
title: Super admins
routes: [/admin/super-admins]
terms: [super-admin, tenant, role]
diagrams: []
---

A super admin looks after the install as a whole rather than one
tenant. Super admins open every Admin page, including the install-wide ones,
create tenants, and grant or demote other super admins. Super admin isn't a role inside a tenant: on
its own it gives no right to read or change a tenant's programme. To
work in a tenant, a super admin still needs a role there, given on the
Users page.

The first administrator of a new install becomes its first super admin.

## Common tasks

- **Grant super admin** to a user in this tenant, by picking them or
  pasting their user ID. Granting it to someone who already has it
  changes nothing.
- **Demote** a super admin from their row, and confirm.

A grant counts only while its account can sign in, and can only be given
to such an account. The last super admin who can sign in can't be demoted,
removed or deactivated by SCIM, so an install is never left with nobody able
to administer it. Grant a second super admin before the first one steps down.

Removing a super admin's membership on the Users page also ends their
grant, when the grant is on that account. A tenant admin can do this.
Grant it again from this page if it is still needed. The same applies after
SCIM reactivates an account while another super admin can sign in.

Ending the grant makes this an ordinary account,
so a tenant admin can then issue a reset link for it, as for any local member,
unless another of the person's accounts still holds a grant.

Super admin can't be granted while one of the person's accounts has a password
last set through such a link. Have the person change that password in Settings,
which also ends their other sessions, then grant again. If they can't sign in to
it, an operator can set the password with `atlas-cli users reset-password`.

The check looks at what last set the password, not at who chose it. Before you
grant, confirm with the person that they changed their password themselves.

## Ended grants

The page lists up to the 50 most recent grants that have ended, newest first:
whose it was, when it ended and why.

- **Removed by a super admin**: the holder was demoted on this page.
- **Ended with a membership**: the membership of the account holding the grant
  was removed.
- **Ended when the account was reactivated**: SCIM reactivated the account while
  another super admin could sign in.
- **Not recorded**: the record says no cause. Demotions recorded before this
  list was added read this way.

Someone listed here may hold super admin again; the table of current super
admins shows who holds it now.

The list names the person whose grant ended, not who ended it or their
organisation. A deleted account reads "Unknown". Super admins are not sent a
notification when a grant ends, so look here.

## Who can do this

Only super admins.
