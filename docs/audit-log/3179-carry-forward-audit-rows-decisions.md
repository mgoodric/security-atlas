# #3179 -- carry-forward per-record audit rows and admin audit log source

Follows #3161 (`3161-control-carry-forward-decisions.md`, D7). That log said the
carry-forward table was not yet an admin audit source and that per-record rows
were not written; both are done here.

`detection_tier_actual = none` · `detection_tier_target = integration` (no bug
surfaced; the gap was found by review of #3178, and an integration test is where
a missing per-record row shows).

## D1 -- The admin audit log source is the unified log

`/v1/admin/audit-log` still reads `admin_audit_log_v` (migration 20260511000022,
last touched by 20260815000000). That view has no branch for `risk_audit_log`,
`vendor_audit_log` or any source added since, and the Activity page reads
`/v1/admin/audit-log/unified` (`internal/audit/unifiedlog`). A new source goes
where every recent one went. The view's one other reader is `dashboard.sql`
(filtered to evidence); no web or CLI caller reads it. Rewriting the stale view is a larger change and is
not what the ticket's acceptance criterion needs ("the admin audit log lists
carry-forward rows" is true on the surface the page reads).

Added: `KindControlCarryForward = "control_carry_forward"`, a branch in both
unions of `unified_audit_log.sql`, the payload-gate resource `controls` (a
tenant admin writes it, and a control import row is gated the same way), the
core-kind list, a web sentence and label. One row per call, target = the
superseded control, action = `carry_forward` (the table has no action column).

## D2 -- Per-record rows, only for the three tables the ticket names

Moved rows are captured with `UPDATE ... RETURNING`, so a row left behind by a
key collision, or a frozen-period row, gets nothing.

| Table moved                 | Audit row written                                                                          | Notes                                                                                                           |
| --------------------------- | ------------------------------------------------------------------------------------------ | --------------------------------------------------------------------------------------------------------------- |
| `risk_control_links`        | `risk_audit_log` `control_unlinked` (old id) + `control_linked` (new id), per risk         | Same before/after JSON as `risk.Store.LinkControl` / `UnlinkControl`, so History renders them. No CHECK change. |
| `control_owner_assignments` | `control_owner_assignment_audit_log`, one row, `control_ids = [successor]`                 | See D3.                                                                                                         |
| `exceptions`                | `exception_audit_log` action `control_carried_forward`, from and to state = current status | Needs migration 20261321000000 (the action CHECK). `reason` names old -> new.                                   |

The exception writer in `internal/exception` also emits to the audit sink; this
change writes the log row only and does not emit a sink event, since the
carry-forward row itself reaches the unified log.

## D3 -- Owner audit needs a user actor

`control_owner_assignment_audit_log.actor_user_id` is `UUID NOT NULL`, and the
owner-assign endpoint refuses a machine credential for the same reason. The
carry-forward handler falls back to the credential id when there is no user.
Rather than write a nil UUID or drop the owner row, a carry-forward that has an
owner assignment to move and a non-UUID actor fails with `ErrActorNotUser`
(HTTP 403) before anything moves. A carry-forward with no owner to move, or whose
owner collides with the successor's, is unaffected. This is a behavior change for
machine tenant-admin credentials that previously carried an owner; flagged in
the PR.

## D4 -- Test ordering

The unlinked/linked pair shares one `now()`, so the tests assert each row by its
content and never the order within the pair.
