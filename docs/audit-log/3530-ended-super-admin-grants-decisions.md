# #3530: showing super admins which grants ended

detection_tier_actual: none
detection_tier_target: none

## Decisions

- **The existing route carries the list.** `GET /v1/admin/super-admins` gained
  `ended`. It is already limited to super admins, and the page already refetches
  it after a demotion.
- **The 50 newest, not paged.** Grants end rarely. The page says the cap.
- **Name only.** A row names the person whose grant ended, by display name, or
  by the local part of their email when that is blank. It carries no actor,
  organisation or email, because the list does not need them. A super admin
  granted after a grant ended still sees that former holder's name.
- **A failed read of the list does not fail the request.** `ended` is `null`,
  the error is logged, and the page says the list could not be loaded. A server
  that predates the list reads the same way.
- **A demotion records a cause from now on** (`demoted`). Rows without one are
  shown as "Not recorded". Only demotions have written such rows, but the page
  shows what the record says.
- **SCIM reactivation is a third cause**, worded on its own rather than folded
  into the ticket's two.
- **No notification.** No existing notification kind says a grant ended. A new
  one needs a new kind and a writer that reaches other tenants, which in this
  codebase is a database function and so a migration. The list is where a super
  admin reviews who holds the role.
