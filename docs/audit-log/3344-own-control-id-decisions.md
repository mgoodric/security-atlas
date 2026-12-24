# #3344 — own control ID in the remaining exports, reports and messages

detection_tier_actual: manual_review
detection_tier_target: none

## Decisions

1. **Export columns are appended last**, not placed beside `control_id`.
   Exports are read by other tools; appending keeps every existing column
   position, and `control_id` keeps its meaning.
2. **`GET /v1/controls/names`** returns id, title, SCF id, bundle id and own
   ID for every control version that has an own ID, superseded ones included. The screens that
   hold only a control's record ID join against it. The existing controls
   list omits superseded versions, which exceptions, risks and audits still
   point at.
3. **The add-by-ID box never picks for the user.** A UUID is used as is. Any
   other value is looked up; more than one match offers each as a choice.
   An own ID written in UUID form is therefore read as a record ID, and cannot
   be added by that ID. Accepted as an edge case.
4. **Walkthroughs export as JSON and PDF only**, so there is no column to
   add. The own ID is read at export time and is not part of the content hash.
5. **Stored text is not rewritten.** Board-pack findings stamp the own ID at
   generation; earlier packs, notifications and checklist items are unchanged.
6. **Own IDs stay out of LLM prompts and citations.**

## Surfaces left as they were

| Surface                                                                                                | Why                                                                |
| ------------------------------------------------------------------------------------------------------ | ------------------------------------------------------------------ |
| Email, Slack and webhook deliveries; policy PDF; action-plan list; `/v1/activity` archive              | name no control                                                    |
| Staleness alert and digest, audit-note reply notification                                              | their text names no control                                        |
| Gap explanation, questionnaire citations, single-control evidence summaries, board-narrative citations | not in the ticket's list; AI-assist citations resolve by record ID |
| MCP `get_control` ambiguity error                                                                      | lists record IDs so the caller can pick exactly one                |
