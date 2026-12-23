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
Frozen or already generated board packs are not recomputed.

## Known edge - early alert for kind-matched evidence

A control upload does not trigger a refresh; evidence ingest and the daily sweep
do. A new version whose evidence is matched by kind (#2817) rather than by
control id counts as stale until then, so it can alert although the next refresh
finds it fresh. The claim is released at the first sweep that sees it fresh.
Carrying the previous version's row forward would avoid this, but would hide a
new version that lost its evidence for the same window.

## Not changed

`internal/metrics/eval/evidence_freshness_pct.go` and
`audit_readiness_score.go` read `evidence_freshness` with their own SQL and
still count superseded versions. The dashboard's metric card takes its headline
from the live read; its stored trend series does not.
