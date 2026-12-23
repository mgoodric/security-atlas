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

## Part 2: one slow control can't hold up the rest

- **D7. The retry skip lives in `EvaluateOnIngest`**, which only the two ingest
  subscribers call. Manual attestation also evaluates with the `ingest` trigger
  while a person waits, so it keeps evaluating. The skip lasts until a
  scheduled or manual run succeeds; it has no timer of its own.
- **D8. A one-off timeout is treated the same.** A database stall that ends an
  evaluation as a timeout also leaves that control to the next sweep. An
  evaluation that clears a recorded failure then recalculates the stored
  residual scores of the linked risks, through a hook `internal/risk` registers
  in `eval` at init (`eval` cannot import `risk`). It runs after the
  evaluation commits; a recalculation that fails (it is logged), or a process
  that stops between the two, leaves the score
  until the next evidence or link change.
- **D9. The overall explanation limit is half the pool**, at least one, and one
  principal may hold at most one fewer than that (never more than two), so that
  one person cannot take every slot. pgx's default pool is at least four.
- **D10. JSONPath: the library is copied to `internal/jsonpath`.** It never
  looks at its context, v0.1.1 is its latest release, and a path such as
  `$..*..*` calls nothing that could be hooked. A limit on `..` and match
  counts was rejected: nested filters are quadratic without `..`, a count is
  not a time limit, and paths that work today could break. Abandoning a
  goroutine at the deadline would leave it using CPU and memory. The copy can
  go when an upstream release checks the context. `gval`, which it builds on,
  has no loop of its own over the document; its `==` and `!=` use
  `reflect.DeepEqual`, which does not check the context, but one comparison is
  bounded by the document's size and the checks here run between elements.
- **D11. The copy's licence ships with what contains it**: the server and CLI
  release archives and the `atlas`, `atlas-cli` and `bootstrap` images. The
  release SBOMs are built by `syft` from Go module data, which does not list
  code copied into our own module, so jsonpath no longer appears in them.
