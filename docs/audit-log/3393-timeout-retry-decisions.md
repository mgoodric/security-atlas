# #3393 — retry after a timeout, and the explanation reads

detection_tier_actual: manual_review
detection_tier_target: integration

The ticket's cases came from the review of #3390 (manual review). Each has an
integration or unit test now that fails on the old code.

## Decisions

- **Ingest retries after two recompute intervals** (the ticket's example). The
  age is never under ten minutes, so a very short interval keeps the
  protection of #3263. The interval is read from `ATLAS_EVAL_RECOMPUTE_INTERVAL` by the engine itself,
  so it also holds where no scheduler starts and for both ingest subscribers.
  Age is judged on the database clock.
- **The page sentence shows only for a timeout.** Other failures do not stop
  ingest from evaluating the control.
- **Residual race: write, derive again, write again if it moved**, at most
  three writes, then `ErrResidualUnsettled`. The ingest subscriber redelivers
  on it; link, unlink and PATCH have committed by then, so they answer 200 with
  the risk re-read. A lock held across the derivation would take further pool
  connections while holding one.

- **The cost of deriving twice is accepted.** The recovery hook's 30 seconds
  reaches fewer linked risks (the rest are logged), and a control with many
  linked risks reaches the residual subscriber's 60-second `AckWait` sooner,
  where a redelivery appends evaluation rows again.

## EXPLAIN of the explanation reads

Seeded scratch cluster, Postgres 16, one tenant, 2,302,000 ledger rows: one
control with 300,000 records, one with 2,000 all older than the window, one
with none, one with none that declares an unbound kind, about 1,700 each on the
rest, and 300,000 records bound to no control, all of that declared kind. Run
as `atlas_app` under RLS, `EXPLAIN (ANALYZE, BUFFERS)`, before (main) and
after on the same data. Times are custom plan / generic plan, in ms. After
repeated executions Postgres picked the generic plan.

| Control                     | Read         | Before      | After      |
| --------------------------- | ------------ | ----------- | ---------- |
| 300,000 records             | window       | 144 / 1272  | 147 / 542  |
| 300,000 records             | newest older | 1080 / 1968 | 174 / 452  |
| only old records            | window       | 145 / 1287  | 0.7 / 100  |
| only old records            | newest older | 1049 / 1746 | 1.1 / 125  |
| no records                  | window       | 148 / 1361  | 0.07 / 90  |
| no records                  | newest older | 1059 / 1946 | 0.08 / 121 |
| none, declares unbound kind | window       | 154 / 1485  | 27 / 113   |
| none, declares unbound kind | newest older | 1135 / 1953 | 596 / 569  |
| about 1,700                 | window       | 145 / 1364  | 4.6 / 98   |
| about 1,700                 | newest older | 1069 / 2011 | 1.8 / 123  |

Two arms of the `OR` could not be narrowed by an index, and both are fixed in
the query. Neither changes which rows come back. **No index added.**

- The `control_ref` arm could not use
  `idx_evidence_records_tenant_control_ref`, which is partial on
  `length(control_ref) <= 36`, so every read walked the tenant's whole ledger.
  The query now repeats the predicate; the ref it passes is the control's UUID
  text.
- The unbound arm fetched every control-free record of the tenant for every
  control and rejected them one by one. The query now also limits it to the
  kinds the control declares.

What remains: under the generic plan the unbound arm is still read through
`control_id IS NULL`, so it costs about 100 ms per 300,000 control-free records.
A control with a long history, or one declaring a kind with many control-free
records, pays in proportion to those rows.

The seeded database was deleted afterwards.
