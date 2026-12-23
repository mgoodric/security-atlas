# #3263 decisions log: failed evaluations are visible

detection_tier_actual: manual_review
detection_tier_target: integration

The defect (a failing evaluation left the old state looking current) was found
in review of #3242; an integration test through `EvaluateControl` would have
shown it.

## Scope

This change covers the ticket's "Failed evaluations are visible" list and the
three items from its follow-up comment. "One slow control can't hold up the
rest" is a second change; the ticket stays open for it.

## Calls

- **D1. A separate table, not rows in `control_evaluations`.** Every reader
  takes the ledger's latest row as the control's state, so a failure row there
  would replace the last good state and skew effectiveness.
  `control_evaluation_failures` holds one row per control: upserted on failure,
  deleted by the next successful live run in that run's transaction.
- **D2. A closed reason code, not the error text.** A database error can quote
  payload values.
- **D3. Not recorded:** an unknown control, a caller that cancelled, and a
  replay of a past instant.
- **D4. Freshness is corrected at read time on every live read**, not only
  while a failure is recorded: a stopped scheduler or a failure that could not
  be written leaves the same stale `fresh`. The current-state reads (controls
  list and count, anchor rollups, `/state`, the drift snapshot capture) apply
  it; snapshots already stored are not rewritten. Point-in-time reads
  (history, board packs, OSCAL export, `?as-of=`) do not. The freshness panel
  can differ from the controls list: it reads the newest evidence in the
  ledger, the list reads the evidence behind the last successful evaluation.
- **D5. A failing control is listed at once** in needs-attention, as its own
  band after `failing`, and not also for a long inconclusive state. An owned
  control that never had evidence keeps that item too.
- **D6. No notification is sent.** The ticket asks for the mark and the
  needs-attention item.
