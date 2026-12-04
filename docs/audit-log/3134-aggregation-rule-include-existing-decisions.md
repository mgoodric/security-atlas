# #3134 — aggregation rules and risks that predate activation — decisions log

**Issue:** https://github.com/mgoodric/security-atlas/issues/3134

- **`detection_tier_actual`: `production`.** Adopter setup feedback (U45).
- **`detection_tier_target`: `integration`.** Added in
  `internal/risk/aggrule/include_existing_integration_test.go`.

The decision on both items was made by the dispatcher on the recommendation
(issue comment on #3134).

## D1: `include_existing`, default off, sticky once an evaluation marks the meta-risk

`PATCH /v1/aggregation-rules/{id}/activate?include_existing=true` and
`POST /v1/aggregation-rules/evaluate?include_existing=true` lift the
`activated_at` floor, so the window is the last `window_days`. The flag is
sticky (D1a): an evaluation that sets it marks the meta-risk, and that
activation's meta-risk keeps the lifted floor until the rule is re-activated.
On evaluate the flag applies to every active rule in the tenant.
Absent or `false` is the existing behaviour ("no re-fire on historical data").
A non-boolean value is a 400. Nothing is stored on the rule.

The dedupe key stays `sha256(rule_id|activated_at)`, so #1861's rolling-window
invariants hold: a repeat evaluation updates the same meta-risk.

On activate the flag only has an effect if something evaluates, so activation
with `include_existing=true` runs one evaluation of that rule in the same
transaction. Default activation does not.

### D1a: the meta-risk remembers the flag

The engine reconciles a meta-risk's child links to the current window on every
evaluation, and every risk write runs a default evaluation. Without a mark,
the first default evaluation after an `include_existing` one would unlink the
imported children and the score would fall back. So an `include_existing`
evaluation writes `include_existing: true` into the meta-risk's
`inherent_score`, and later evaluations of that meta-risk keep the floor
lifted. The mark is on the meta-risk, not the rule, and a re-activation makes
a new key and so a new meta-risk with no mark.

## D2: meta-risk org unit — deferred

The meta-risk keeps a null `org_unit_id`. Reading the code:

- No org-scoped authz exists: the Rego bundle (`internal/authz/rego_bundle/`)
  names `org_units` only as a grant resource type (`helpers.rego`,
  `viewer.rego`, `grc_engineer.rego`), not as a scope on risk visibility, so
  visibility would not change.
- The placement rule (`internal/risk/placement.go`, #1749) says a risk bound
  to an org unit sits at that unit's level. The meta-risk's level is the
  rule's `parent_level`, so a common parent of a different level would
  violate it, and the engine would have to check for that.
- `RiskCountsByOrgUnit` and the theme heatmap group by `org_unit_id`. A bound
  meta-risk would add to its parent unit's counts on top of the children it
  already aggregates. (FAIR exposure is not affected: meta-risks are
  `qualitative_5x5`.) Today it is excluded
  by the null. That is a change to rollup semantics that needs its own
  decision.
- `refreshMetaRisk` freezes level and title; a stored unit would go stale when
  children are re-placed.

Revisit with a rollup decision (does a meta-risk count in its parent unit's
rollup and heatmap?). No ticket filed: the owner of
that decision is the risk-hierarchy work. The reporter's need (a unit on the
meta-risk) may be met with `PATCH /v1/risks/{id}` placement: `placement.go`
has no refusal for rule-generated risks, but that was read, not run, so it is
unverified.
