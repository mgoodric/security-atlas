# Issue #1910 — pushes to a superseded control id redirect to the head

Build-time calls made fixing
[#1910](https://github.com/mgoodric/security-atlas/issues/1910), split out of
#1908. Ingest did not check `controls.superseded_by`. A connector configured
with an old control UUID kept appending evidence to the superseded row after a
re-upload superseded it. Reads join through the active row, so the evidence
was invisible and the control read as missing or failing. #1908 made this
rarer (description-only edits update in place); every other content change
still supersedes.

`detection_tier_actual = manual_review` (the #1908 review) ·
`detection_tier_target = integration` (now covered by
`superseded_redirect_integration_test.go`).

## D1 — Redirect, not refuse or accept-and-warn (Matt, 2026-11-20)

**Decision.** A push whose `control_id` is a superseded control UUID links to
the active row of that control's `bundle_id`. `control_ref` keeps the
requested id. Rejected:

- **Refuse:** drops source data until the connector is reconfigured.
- **Accept and warn:** leaves the evidence invisible on the control page,
  which is the bug.

**Ledger compatibility.** The rewrite happens at insert time, which invariant
2 / ADR 0012 allow; they forbid edits after insert. `control_id` is not in the
record hash, and verify rebuilds the hashed record from `control_ref`
(`ingest/verify.go`), so hash and verify are unchanged.

## D2 — Resolve through `bundle_id`, in one query

`ResolveSupersededControlID` (`internal/db/queries/controls.sql`) joins the
requested row to the active row of the same `(tenant_id, bundle_id)`. It does
not walk `superseded_by`, so a chain of any length lands on the head in one
round trip, the same resolution #2100 gives a pushed `bundle_id`
(`GetActiveControlByBundleID`). It returns no row when the id is not
superseded or names no control, so a push to an active control, or to a UUID
naming no control, is unchanged.

The query runs on every push with a UUID `control_id` (one indexed lookup
by primary key, inside the existing write transaction). The alternative,
reusing `GetControlByID` and then `GetActiveControlByBundleID`, costs the
same round trip on the common path and a second on the redirect path.

## D3 — No active row: keep the requested id

A superseded control whose bundle has no active row should be unreachable:
`retired` is a lifecycle state on the head, not a removal. If it happens
(the test builds one by pointing `superseded_by` at a row in another bundle),
the record is stored on the requested id, as before, and its accepted audit
row carries `reason_code = superseded_control_id_no_active_row`. Data is
never dropped.

## D4 — Surfacing

- The receipt's existing `linked_control_id` returns the head.
- The accepted `evidence_audit_log` row carries
  `reason_code = redirected_superseded_control_id`. The reason is set only on
  a fresh insert; a deduplicated replay audits `deduplicated` with no reason
  (the original insert's audit row already recorded it), while its receipt
  still reports the stored row's link.
- `atlas-cli evidence push` prints a stderr warning when `--control` is a UUID
  and the receipt's `linked_control_id` is a different UUID, telling the
  operator to configure the bundle ID. It extends `warnUnlinked` (#2165).
  Comparison is on parsed UUIDs, so case differences do not warn.
- No new provenance key (`control_ref` already holds the requested id), and no
  control-page or connector-health surface; connector health does not exist
  yet and would be its own ticket.

## D5 — Frozen periods: no special handling

`period.ControlState` reads by exact `control_id`, bounded by `frozen_at` on
both `observed_at` and `ingested_at` (#1699). A redirected push after a freeze
has `ingested_at` after `frozen_at` (#3038's lock and check), so it enters
neither the superseded id's frozen read nor the head's. Before the redirect,
such a record would have landed on the superseded id, also outside the
frozen read for the same reason. The period hash takes evidence ids from the
whole tenant, so it is unaffected. `TestPushSupersededControlIDAfterFreeze`
pins this: the superseded id's frozen read keeps exactly its pre-freeze
record, the head's frozen read stays empty, and the stored hash replays.
