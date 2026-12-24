# #3393 — retry after a timeout, and the explanation reads

detection_tier_actual: manual_review
detection_tier_target: integration

The ticket's cases came from the review of #3390 (manual review). Each has an
integration or unit test now that fails on the old code.

## Decisions

- **Ingest retries after two recompute intervals** (the ticket's example). The
  interval is read from `ATLAS_EVAL_RECOMPUTE_INTERVAL` by the engine itself,
  so it also holds where no scheduler starts and for both ingest subscribers.
  Age is judged on the database clock.
- **The page sentence shows only for a timeout.** Other failures do not stop
  ingest from evaluating the control.
- **Residual race: write, derive again, write again if it moved**, at most
  three writes. A lock held across the derivation would take further pool
  connections while holding one.

## EXPLAIN of the explanation reads

Seeded scratch cluster, Postgres 16, one tenant, 2,002,000 ledger rows
(904 MB): one control with 300,000 records, one with 2,000 records all older
than the window, two with none (one declaring an unbound kind), and about 1,700
each on the rest. Run as `atlas_app` under RLS, `EXPLAIN (ANALYZE, BUFFERS)`,
custom and generic plans. Times are custom / generic, in ms.

| Control          | Read         | Before    | After       |
| ---------------- | ------------ | --------- | ----------- |
| 300,000 records  | window       | 262 / 703 | 117 / 96    |
| 300,000 records  | newest older | 642 / 835 | 166 / 152   |
| only old records | window       | 110 / 711 | 0.70 / 0.68 |
| only old records | newest older | 598 / 762 | 1.1 / 0.95  |
| no records       | window       | 107 / 698 | 0.04 / 0.03 |
| no records       | newest older | 597 / 777 | 0.02 / 0.04 |
| about 1,700      | window       | 110 / 812 | 4.5 / 1.6   |
| about 1,700      | newest older | 603 / 792 | 1.8 / 1.5   |

Before, every read walked the tenant's whole ledger (a sequential scan, or the
whole tenant range of an index): the `control_ref` arm of the `OR` could not use
`idx_evidence_records_tenant_control_ref`, which is partial on
`length(control_ref) <= 36`. The query now repeats that predicate. The ref it
passes is the control's UUID text, so the rows are the same. **No index added.**
What remains for the 300,000-record control grows with that control's own
history.

The seeded database was deleted afterwards.
