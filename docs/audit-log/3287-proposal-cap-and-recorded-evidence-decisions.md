# 3287: proposal cap under concurrency, recorded evidence, refused values

- detection_tier_actual: manual_review
- detection_tier_target: integration

Found in review of the #3228 change. An integration test that filed
concurrently, or ended a proposal that already had a record, would have
caught both.

## Decisions

| #   | Call                                                                                                             | Why                                                                                                                                      |
| --- | ---------------------------------------------------------------------------------------------------------------- | ---------------------------------------------------------------------------------------------------------------------------------------- |
| D1  | The cap takes its own advisory lock namespace, `mcp_proposal_cap` (23), keyed by tenant and person.              | `personal_key_issue` serialises something else.                                                                                          |
| D2  | A proposal whose own evidence is already written is refused withdraw and reject with 409, and stays open.        | Confirming it adopts that record, so it can still be closed truthfully.                                                                  |
| D3  | The code is `evidence_already_recorded`, not `already_decided`.                                                  | The web app reads `already_decided` as someone else having decided. This proposal is still pending.                                      |
| D4  | Only the two evidence tools are looked up.                                                                       | The other tools write on the confirm transaction, so their writes cannot outlive it.                                                     |
| D5  | The field named is the column the database reports, or the string holding a NUL. No constraint map.              | No CHECK or FK on the tables the filing dry run writes was found reachable from `tool_input` past the Go validation.                     |
| D6  | The API-key and switched-token ownership tests are in `internal/api`, not beside the other ones.                 | The token endpoint harness is there. A raw key is not accepted on `/v1`, so a key files by exchanging.                                   |
| D7  | The record is recognised by the fields the applier writes, not by content hash.                                  | An omitted `observed_at` defaults to the run time and ingest may redact payload values; both change the hash.                            |
| D8  | A proposal whose input no record can be built from today is not held. A record that exists then is logged by id. | An earlier build took such input, so it may have written evidence. It cannot be confirmed, so holding it would leave no way to close it. |
