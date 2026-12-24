# 3440 — board narrative page: decisions

- detection_tier_actual: playwright
- detection_tier_target: playwright

The one bug found during the work was the new page's document title losing its
suffix; the existing route sweep caught it.

| #   | Decision                                                                                | Why                                                                                                            |
| --- | --------------------------------------------------------------------------------------- | -------------------------------------------------------------------------------------------------------------- |
| D1  | Added `GET /v1/board/narrative`                                                         | Without a read, seeing a stored draft meant regenerating it, which removes its approval.                       |
| D2  | A caller who is not a tenant admin gets approved sections only, without the draft       | A draft is not shown to anyone who cannot approve it. The platform filters; the page only hides controls.      |
| D3  | Reject deletes the unapproved draft; approved sections answer 409                       | No migration. The text stays in `ai_generations`, and a reject is refused if it is not there.                  |
| D4  | The reject is recorded in `decision_audit_log`                                          | Its action is free text, so no migration; `me_audit_log` has a closed list. It already feeds the unified view. |
| D5  | Approve controls follow `is_tenant_admin`                                               | The narrative routes are tenant-admin only; `is_approver` also includes `grc_engineer`.                        |
| D6  | An approved section shows as approved only while the text on screen is the approved one | An edit must not look approved.                                                                                |
| D7  | Reject requires the `content_hash` from the read and answers 409 when it differs        | A regeneration keeps the record id, so the id alone would delete a draft nobody looked at.                     |

Approved text does not reach the board pack yet (#3444). The page says so.
