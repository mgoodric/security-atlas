# 3508 decisions: recording board narrative approvals

No other layer recorded an approval with its difference. `ai_generations` holds
the draft, model and prompt as generated, the request-level authorization row
names no section or model, and `approval_reset` is written only when different
text replaces an approval.

| #   | Decision                                                                                                  | Why                                                                                                                                                                                 |
| --- | --------------------------------------------------------------------------------------------------------- | ----------------------------------------------------------------------------------------------------------------------------------------------------------------------------------- |
| D1  | One `decision_audit_log` row per approval, on the approval's transaction, with a JSON object in `reason`. | The table already carries the reject and reset rows of this surface and needs no migration.                                                                                         |
| D2  | The difference is line based, from the AI draft, with no full text stored.                                | The docs promise the difference between draft and final text.                                                                                                                       |
| D3  | Capped at 16 KiB, then cut and marked. The approval is not refused.                                       | Sections are a few lines of model output. The draft and the current approved text are stored elsewhere.                                                                             |
| D4  | The difference goes to tenant admins only.                                                                | It repeats draft text, which `GET /v1/board/narrative` gives tenant admins only.                                                                                                    |
| D5  | The other fields go to callers who read decision rows or audit periods, which adds auditors.              | Dispatcher's call. Auditors receive no other decision payload, and no policy admits them to the narrative page; they learn which section and period was approved, with which model. |
| D6  | Callers other than a tenant admin get named fields, not the record minus the difference.                  | A field added later stays withheld until it is named.                                                                                                                               |

- detection_tier_actual: manual_review
- detection_tier_target: integration
