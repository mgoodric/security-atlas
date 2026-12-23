# 3288: membership removal and super admin grants

detection_tier_actual: manual_review
detection_tier_target: integration

The behaviour was found reading code while working on PR #3269. An
integration test that removes and re-adds a grant holder now covers it.

## D1: removal ends the grant

`remove_membership` deletes the `super_admins` row on that account.

The other option the ticket allowed was to keep the grant and require a
super admin to restore the account. It was rejected:

- every other writer of `users.status = 'active'` (SCIM provision, replace
  and patch) would need the same guard;
- `IsSuperAdmin`'s direct `user_id` match ignores account status;
- the demote rail counts grant rows, so a kept grant on a disabled account
  would let the last usable super admin be demoted.

Cost: a tenant admin can now permanently end an install-wide grant held on
an account in their tenant. Before this they could only suspend it. The
last-super-admin refusal means another active super admin exists to grant it
again.

## D2: restore guard for accounts already disabled with a grant

Accounts removed before this change, or disabled by SCIM, keep the grant.
`POST /v1/admin/users/assign` requires `super_admin` to re-enable one.

## D3: what "another super admin" means

A grant whose own `users` row is active. Grants on disabled rows and grants
with no `users` row do not count. The check takes the demote advisory lock.

## D4: scope of the outcome shown in the app

The revoke dialog had no way to remove a membership, so it gains an opt-in
checkbox. A removal that ends a grant answers 200 with
`super_admin_grant: "ended"`; every other revoke still answers 204.

Re-adding reports `restored` (D2) or `not_restored`. The latter is read from
`super_admin_audit_log`: the account's latest grant event is a revoke caused by
a membership removal.

An admin API key has no user id for that log to name, so it gets 403 when
removing a grant holder.

## Not covered

- SCIM reactivation of a grant holder that SCIM itself disabled, or that was
  removed before this change, still makes the grant usable without a super
  admin.
- SCIM deprovision can still disable the last active super admin.
- `DELETE /v1/admin/super-admins/{user_id}` counts all grant rows, including
  ones on disabled accounts, so it can leave no active super admin.
