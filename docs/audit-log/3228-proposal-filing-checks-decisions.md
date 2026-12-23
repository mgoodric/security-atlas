# 3228: check AI proposals when filed, list and withdraw

- detection_tier_actual: manual_review
- detection_tier_target: integration

The original defect was seen on a running self-host bundle. An integration
test that filed an invalid proposal and confirmed it would have caught it.

## Decisions

| #   | Call                                                                                                                               | Why                                                                                                     |
| --- | ---------------------------------------------------------------------------------------------------------------------------------- | ------------------------------------------------------------------------------------------------------- |
| D1  | The filing check for the four risk tools is the applier itself, run in a transaction that is always rolled back.                   | One code path, so filing and confirming cannot disagree.                                                |
| D2  | A stand-in person takes the confirmer's place in that run.                                                                         | Who confirms is unknown at filing. The approval rule and the people-only rule still run at confirm.     |
| D3  | The evidence tools are checked by building the record, looking up the control, and `ingest.Check` (content checks, no audit rows). | `ingest.Process` commits its own transaction, so it cannot be dry-run.                                  |
| D4  | The credential kind list and scope predicate are not checked at filing.                                                            | They bind the confirmer's credential, not the filer's.                                                  |
| D5  | A push_evidence or update_control_state proposal must name an existing control, at filing and at confirm.                          | The ledger foreign key refused it as a 500.                                                             |
| D6  | At filing, a 404 or 422 refusal becomes a 400; confirm keeps its statuses.                                                         | The ticket asks for a 400 naming the field. This changes #2502's filing status for a non-numeric score. |
| D7  | `withdrawn` is its own state, not a form of `rejected`.                                                                            | The list must say who ended the proposal.                                                               |
| D8  | Withdrawals are audited in `me_audit_log` as `mcp_proposal_withdraw`.                                                              | Already in the unified audit log.                                                                       |
| D9  | The migration restates the whole `me_audit_log` CHECK list: main's list at the time, plus the new action.                          | A CHECK cannot be appended to in place. `migration-check-lists` (#3265) refuses a dropped value.        |
| D10 | A proposal filed before this change is owned by the credential that filed it; it counts toward no other token.                     | No principal was recorded.                                                                              |
| D11 | Only the filer withdraws. An admin uses reject.                                                                                    | The ticket's "someone else's" rule.                                                                     |
