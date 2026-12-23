# 3360 - freshness counts only active control versions

detection_tier_actual: manual_review
detection_tier_target: integration

Both fields are about the defect the ticket reports: the review of PR #3353
found it; an integration test of the two evaluators with a superseded version
should have.

## D1 - One definition, in Go

Both metric evaluators and the board brief read `freshness.Store.List`
(`ListEvidenceFreshness`) and count with `freshness.Counts`. No second SQL copy
of the active-controls rule.

## D2 - A failed refresh does not block a brief

`Generate` refreshes, then assembles. On failure it still stores the brief, with
`coverage.freshness_refresh_failed` set and a sentence in the narrative and the
PDF. Refusing the brief would turn a freshness problem into no board report.
`Assemble`, which the board-narrative surface uses, stays a pure read.

## D3 - Where one refresh runs after bulk work

- Approve-clear: the handler refreshes once when it created at least one
  control, including a run that failed part-way. A failure is logged; the
  approvals stand.
- Bootstrap: `bootstrap.sh` runs `atlas-cli catalog refresh-freshness` after its
  last step that creates control versions (the re-bind, not the upload). The
  command uses the database directly, so no new endpoint or machine permission.

A folder upload run by hand over HTTP does not refresh; the operator can run the
command.

## D4 - Both metrics read inside a tenant transaction

The metrics scheduler runs evaluators on the app pool, and row-level security
shows a query without the tenant setting no rows. `freshness.Store.List` sets
it; `audit_readiness_score` now sets it for its frameworks and periods query
too. Without that the score was always "no data" on the app role. Its tests run
on the app pool for that reason.
