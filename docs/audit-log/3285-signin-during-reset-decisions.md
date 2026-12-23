# #3285 — a sign-in in progress during a reset: decisions

The design is [ADR 0030](../adr/0030-local-password-change-and-reset.md) §8. Build-time calls not recorded there:

| Call                            | Choice                                                         | Why                                                                                                                        |
| ------------------------------- | -------------------------------------------------------------- | -------------------------------------------------------------------------------------------------------------------------- |
| Version or re-check             | Version                                                        | A re-check before signing still leaves a gap without a lock held across it, and only the password login has a password.    |
| `not_before` column             | Kept, written with the database's `now()`, compared by nothing | A record of when; the down migration returns to comparing it.                                                              |
| Existing cutoff rows            | Migrate to version 1                                           | Fails closed: anyone who reset before the upgrade signs in once more, rather than a token from before that reset reviving. |
| `sessions.Read`                 | Refuses a row with an old version                              | A login overtaken by a reset inserts its row after the reset revoked the others.                                           |
| Stale rows in the Settings list | Not filtered                                                   | Such a row needs the race, cannot be used, and can be revoked.                                                             |
| Two migration files             | The OAuth columns are separate                                 | `sqlc.yaml` does not read the OAuth tables.                                                                                |

Found and left alone: `/oauth/authorize` reads the session with no tenant on the request context, so through the production router it always redirects to sign-in. It does the same on `main`. The test sets the tenant itself.

- `detection_tier_actual`: manual_review
- `detection_tier_target`: integration
