# 3297: a failed approval leaves no evidence behind

- detection_tier_actual: manual_review
- detection_tier_target: integration

The gap was found by review and closed by #3296, which moved the evidence
appliers to `ingest.ProcessInTx`. No test forced a confirm to fail after the
ingest; `rollback_3297_integration_test.go` now does.

## Decisions

| #   | Call                                                                                             | Why                                                                                                        |
| --- | ------------------------------------------------------------------------------------------------ | ---------------------------------------------------------------------------------------------------------- |
| D1  | The record commits with the proposal's state or not at all. Nothing is written and then undone.  | The ledger is append-only, so a record from a failed confirm could not be removed.                         |
| D2  | A record an earlier build wrote for a still-pending proposal is reused by confirm, as before.    | #3287 D2. It refuses reject and withdraw, so the proposal cannot end as if nothing happened.               |
| D3  | #3287 D8 stands: a proposal whose input no record can be built from today can still be rejected. | It cannot be confirmed, so holding it would leave no way to close it. A record that exists is logged.      |
| D4  | Confirm loads the evidence kind before its transaction, as a review does. No other change to it. | A kind not yet cached is otherwise looked up on a second connection while the transaction holds the first. |
