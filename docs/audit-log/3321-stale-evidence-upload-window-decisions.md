# 3321 - stale evidence: upload window and one count: decisions log

- detection_tier_actual: manual_review
- detection_tier_target: integration

(Both gaps were found by the review of PR #3320. A test that swept between an
upload and the next refresh, or compared the digest count with the dashboard
read, would have caught them.)

## D1 - An active control with no freshness row is stale

The digest and the dashboard read now start from active `controls` and LEFT JOIN
`evidence_freshness`. A missing row counts as stale, the rule
`freshness_composite` in `dashboard.sql` already uses. Superseded versions are
left out of both.

"Read model not populated" now means the tenant has no `evidence_freshness` row
for any version. It cannot be limited to active versions: a one-control tenant
just after an upload has only the superseded version's row.

## D2 - The shared freshness read changed, not only the handler

`freshness.Store.List` also feeds the dashboard export and the board brief's
freshness rate. Both describe current controls, so they follow the same rule.
Stored board briefs keep the numbers they were generated with.

## D3 - The staleness sweep refreshes before it rolls up

A routed kind (`internal/evidence/routed`) or unbound kind matches a control by
its evidence queries, so a new version has its evidence at upload and lacks only
the read-model row. Counting it stale there sent a false "is now stale" alert
(found in review of PR #3353). `Scheduler.SweepOnce` now runs
`freshness.Store.Refresh` for the tenant first. The LEFT JOIN stays as the
fallback for a version uploaded between the refresh and the rollup: the digest
counts it, but it is not alerted until a sweep finds its row. So the ticket's
"still appears in the alerts" holds at the next sweep, not in the one that
could not see its evidence. A recipient's first run claims it silently, because
that run's digest lists it. The exception: when that week's digest went out
before the upgrade, no digest follows and nothing lists it.

If the refresh fails, the tenant is skipped for that sweep: no alert and no
digest from rows that may be wrong. Nothing is claimed, so the digest is still
owed. A refresh that keeps failing therefore stops that tenant's notifications;
it is logged each sweep and counted as a tenant failure.

## D4 - Upload and import do not refresh

Partly superseded by #3360: approve-clear and the docker bootstrap now refresh
once at the end of their run. A single upload still does not.

`Refresh` recomputes every active control of the tenant. Bootstrap uploads 65
stock bundles one request at a time, so a refresh per upload would be 65 full
recomputes. A one-control refresh needs a new query and a post-commit hook in
each path that creates a version, with its own failure handling. Without it the
dashboard and a board brief generated before the next refresh can count a new
version as stale; D3 bounds that at about 6 hours, and the next evidence push
ends it sooner.

## Not changed

Superseded by #3360: both evaluators now count only active control versions.
The paragraph below records the state after #3321.

`internal/metrics/eval/evidence_freshness_pct.go` and
`audit_readiness_score.go` read `evidence_freshness` with their own SQL and
still count superseded versions. The dashboard's metric card takes its headline
from the live read; its stored trend series does not.
