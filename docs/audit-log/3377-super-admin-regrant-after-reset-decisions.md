# #3377: granting super admin after a password reset link

detection_tier_actual: none
detection_tier_target: none

## Decisions

- **Refuse, not confirm.** A grant is refused with 409 while the rule holds.
  A refusal cannot lock an install out: granting already needs a super admin who
  can sign in, the person can change their password in Settings, and an operator
  can set it with `atlas-cli users reset-password`.
- **No migration.** The latest password event per account is read from
  `me_audit_log` (`local_password_change`, `local_password_reset_accept`,
  `local_password_reset_operator`). `local_password_reset_issue` is left out
  because its row names the issuer.
- **Unknown origin is allowed.** A redemption writes its audit row in the same
  transaction as the password, and reset links arrived with that row, so an
  account with no password event was never reset by a link.
- **Operator reset clears the rule.** It is not an admin's link, and it is the
  way forward for a person who cannot sign in.
- **Scope of accounts.** The target and every account sharing its identity, kept
  to those that can sign in and hold a local password.
- **Already held stays a no-op.** Re-granting returns 200.
- **Its own advisory lock.** Redemption takes `PasswordResetGrant` before any
  row lock, and the grant takes it before `SuperAdminDemote`. Redemption does
  not take `SuperAdminDemote`, so it adds no lock cycle with membership removal
  or SCIM, which take that lock around row updates. A redemption takes its
  connection before the lock, like the other paths.
- **What the check does not establish** is who chose the current password; ADR
  0030 lists that under accepted risks.
- **Other grant writers need no check.** First install (OIDC and `seed.sql`)
  writes accounts that no link has touched. Restoring a disabled account that
  holds a grant is not a new grant and already needs a super admin. The
  operator SQL in `docs-site/docs/upgrade.md` inserts a grant directly and is
  not checked: it is the recovery path, run by someone who holds the database.
- **Telling super admins that a tenant admin ended a grant** is more than a
  small change (a new read surface or notification), so it is
  [#3530](https://github.com/mgoodric/security-atlas/issues/3530).
