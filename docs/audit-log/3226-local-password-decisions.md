# #3226 — change and reset a local password: decisions

The design and its reasons are in [ADR 0030](../adr/0030-local-password-change-and-reset.md). Build-time calls not recorded there:

| Call                          | Choice                                                                                      | Why                                                                                                                                         |
| ----------------------------- | ------------------------------------------------------------------------------------------- | ------------------------------------------------------------------------------------------------------------------------------------------- |
| A super-admin as reset target | Refused unless the issuer is a super-admin, re-checked at redemption                        | Narrows "an admin can issue a reset link": a tenant admin must not be able to take over an install-wide account. **For maintainer review.** |
| Link life                     | 24 hours                                                                                    | Shorter than an invite; see ADR 0030.                                                                                                       |
| Cancel and list               | Not built; issuing again replaces the open link                                             | Smallest change that meets the criteria.                                                                                                    |
| Email delivery                | Not built                                                                                   | A copy link works on every install.                                                                                                         |
| Minimum for the new password  | The invite's policy (`password.CheckPolicy`)                                                | One rule for every local password.                                                                                                          |
| Admin menu                    | "Reset password" shows only for an active local account in the current tenant, not your own | The platform refuses the others anyway.                                                                                                     |

Token exchange did not consult the revocation list before this change, so a signed-out token could be exchanged for a fresh one. It now checks both the list and the cutoff.

- `detection_tier_actual`: manual_review
- `detection_tier_target`: integration
