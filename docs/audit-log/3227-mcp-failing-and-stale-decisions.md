# 3227 — MCP: what's failing, why, and what evidence is stale

detection_tier_actual: none
detection_tier_target: none

## Decisions

| #   | Decision                                                                                                                                                                                                        | Why                                                                                                                                                       |
| --- | --------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------- | --------------------------------------------------------------------------------------------------------------------------------------------------------- |
| D1  | The explanation is computed in `internal/eval` and served as `?include=explanation` on `GET /v1/controls/{id}/state`.                                                                                           | A rego, SQL or jsonpath query can fail while every record says `pass`; a client reading evidence rows would explain it wrongly. No new route or OPA rule. |
| D2  | It is anchored to the newest stored live evaluation's `evaluated_at` and reads records with the same ingest horizon the run used. The stored state stays authoritative; `recomputed_result` is shown beside it. | The evaluator stores counts, not record ids.                                                                                                              |
| D3  | Record ids are returned only to admins, approvers and control owners, the rule `GET /v1/evidence?control_id=` uses for an unscoped read.                                                                        | Viewers and auditors read control state but not evidence. An assigned auditor still reads the period's rows through `list_evidence` with `control_id`.    |
| D4  | `?ref=` on the control list matches id, SCF code, bundle id (all case-insensitive) or the organisation's own id (exact). `tested_under` refs do not match.                                                      | An imported control's bundle id is a slug of the organisation's id, not the id.                                                                           |
| D5  | `get_control` with an SCF code returns the tenant's control, not the catalog anchor.                                                                                                                            | The ticket asks for the organisation's control; the anchor carried no state. The argument keeps its name (`anchor_id`), as the schema policy is additive. |
| D6  | `list_evidence` resolves control titles from `GET /v1/controls`; the API adds only `control_id` and `control_ref`.                                                                                              | Smallest wire change. A `control_ref` shared by two controls names neither.                                                                               |
| D7  | `list_evidence` gained `since`, `until` and `cursor`, clamps to the API's 200-row page and reports `capped` from `next_cursor`.                                                                                 | Its 30-day default hid stale evidence, and `capped` was false for results the API had cut.                                                                |

## Known limits

- The explanation reads the control's current queries. A bundle changed since
  the last evaluation shows as a `recomputed_result` that differs from the state.
- The explanation covers one instant, the newest evaluation, not one per scope
  cell. Cells differ only by exception.
