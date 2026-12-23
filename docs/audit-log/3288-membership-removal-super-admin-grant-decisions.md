# 3288: membership removal and super admin grants

detection_tier_actual: manual_review
detection_tier_target: integration

The behaviour was found reading code while working on PR #3269. An
integration test that removes and re-adds a grant holder now covers it.

## D1: removal ends the grant

`remove_membership` deletes the `super_admins` row on that account.

The other option the ticket allowed was to keep the grant and require a
super admin to restore the account. Deleting the row was chosen because no
later change to the account can then make that grant effective again.

Cost: a tenant admin can now permanently end an install-wide grant held on
an account in their tenant. Before this they could only suspend it. The
last-super-admin refusal means another active super admin exists to grant it
again.

Ending the grant makes this an ordinary account, so a tenant admin can then issue a reset link for it, as for any local member. Before granting super admin again, have the person change their password.

## D2: restore guard for disabled accounts that hold a grant

`POST /v1/admin/users/assign` requires `super_admin` to re-enable an account
that is disabled and still holds a grant.

## D3: what counts as another super admin

A grant whose own `users` row can sign in: `status = 'active'` and `active`.
The check takes the demote advisory lock.

## D4: scope of the outcome shown in the app

The revoke dialog had no way to remove a membership, so it gains an opt-in
checkbox. A removal that ends a grant answers 200 with
`super_admin_grant: "ended"`; every other revoke still answers 204.

Re-adding reports `restored` (D2), `held_no_sign_in` when the account holds a
grant but still cannot sign in, or `not_restored`. The latter is read from
`super_admin_audit_log`: the account's latest grant event is a revoke caused by
a membership removal. It is not reported while another of the person's accounts
holds a grant.

An admin API key has no user id for that log to name, so it gets 403 when
removing a grant holder.
