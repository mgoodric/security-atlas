# Issue #3161 — carry a superseded control's links to its successor

Build-time calls made adding `POST /v1/controls/{id}/carry-forward` and
`atlas-cli controls carry-forward`. A superseding upload mints a new control id
and leaves every row keyed on the old id on the superseded row
(`docs/audit-log/1908-control-description-in-place-decisions.md`). The route
re-points the safe set to the bundle's current version in one transaction.

`detection_tier_actual = integration` (the first run of
`TestCarryForward` failed on an owner-assignment key collision and a
bind-argument count) · `detection_tier_target = unit`.

## D1 — Inventory: every reference to a control id, and keep or move

The inventory is the live schema, not the 1908 list: every foreign key into
`controls` (`pg_constraint`), plus every `uuid`/`uuid[]` column that names a
control without one. Whether a table can be moved was read from `pg_policies`
and `information_schema.role_table_grants`, because under FORCE ROW LEVEL
SECURITY an `UPDATE` with no UPDATE policy changes zero rows and raises no
error.

| Table                                                                                                                                                        | Decision                                                 | Reason                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                           |
| ------------------------------------------------------------------------------------------------------------------------------------------------------------ | -------------------------------------------------------- | -------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------- |
| `control_owner_assignments`                                                                                                                                  | move                                                     | An owner carries no history. PK is `(tenant, control)`, so a successor that already has an owner keeps it and the old row is left behind.                                                                                                                                                                                                                                                                                                                                                                                        |
| `risk_control_links`                                                                                                                                         | move                                                     | Pure link. PK `(tenant, risk, control)`: a link the successor already holds stays on the old row.                                                                                                                                                                                                                                                                                                                                                                                                                                |
| `decision_controls`                                                                                                                                          | move                                                     | Pure link, unique on `(decision, target)`.                                                                                                                                                                                                                                                                                                                                                                                                                                                                                       |
| `action_plan_controls`                                                                                                                                       | move, except links of a plan under a frozen audit period | Pure link, PK `(action_plan, control)`. `action_plans.audit_period_id` makes a plan part of a period's record; see D3a.                                                                                                                                                                                                                                                                                                                                                                                                          |
| `change_controls`                                                                                                                                            | move                                                     | Pure link, PK `(change, control)`.                                                                                                                                                                                                                                                                                                                                                                                                                                                                                               |
| `exceptions`                                                                                                                                                 | move                                                     | A control's standing exception. The `self_approval_requires_setting` trigger only fires on a newly set `self_approved`, so a control_id update passes it.                                                                                                                                                                                                                                                                                                                                                                        |
| `walkthroughs`                                                                                                                                               | keep                                                     | `canonical_hash` covers `control_id` (`computeHash` in `internal/audit/walkthrough`), so a moved walkthrough reads as tampered on `Get`. A walkthrough is also a record of work done against one version of the control. The integration test creates a real walkthrough, runs carry-forward, and asserts `Get` reports `TamperDetected == false` and the old control id. With the table put back in the move set the assertion fails with `tamper=true` and the control id moved to the successor. (Reviewer finding on #3178.) |
| `checklist_items`                                                                                                                                            | keep                                                     | Immutable once generated, and their citations name the control. (Reviewer finding on #3178.)                                                                                                                                                                                                                                                                                                                                                                                                                                     |
| `personnel_security_checklists`                                                                                                                              | move                                                     | Same.                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                            |
| `incident_controls`                                                                                                                                          | copy, old row stays                                      | `atlas_app` holds INSERT and SELECT only, with no UPDATE or DELETE policy. The route inserts the successor's link with `ON CONFLICT DO NOTHING`; the old row stays and is reported as left behind.                                                                                                                                                                                                                                                                                                                               |
| `evidence_records`                                                                                                                                           | keep                                                     | Append-only ledger (invariant 2): INSERT and SELECT policies only. Re-pointing it, or copying rows to the successor, would change the ledger and is not a build-time call. Evidence has to be pushed or uploaded to the new control.                                                                                                                                                                                                                                                                                             |
| `evidence_freshness`                                                                                                                                         | keep                                                     | A derived read model; a refresh rebuilds the successor's row from the ledger.                                                                                                                                                                                                                                                                                                                                                                                                                                                    |
| `control_evaluations`, `control_drift_snapshots`                                                                                                             | keep                                                     | Per-version history; no UPDATE policy.                                                                                                                                                                                                                                                                                                                                                                                                                                                                                           |
| `populations`                                                                                                                                                | keep                                                     | Audit artifacts drawn from evidence that stays on the old id; `populations_frozen_at_immutable` guards the frozen ones.                                                                                                                                                                                                                                                                                                                                                                                                          |
| `audit_period_frozen_controls.control_ids`                                                                                                                   | keep                                                     | Write-once record of the control set a freeze saw. The test asserts it still names the old id and not the new.                                                                                                                                                                                                                                                                                                                                                                                                                   |
| `policies.linked_control_ids`, `policy_audit_log.*_linked_control_ids`                                                                                       | keep                                                     | Policy links change through the policy edit path, which writes its own audit trail. A silent rewrite here would bypass it.                                                                                                                                                                                                                                                                                                                                                                                                       |
| `exceptions.compensating_controls`                                                                                                                           | keep                                                     | Free-text narrative (`TEXT[]`), not control ids.                                                                                                                                                                                                                                                                                                                                                                                                                                                                                 |
| `scf_remap_proposals`, `scf_remap_decisions`, `stock_control_holdbacks`, `control_manifest_revisions`, `control_import_*`, `control_carry_forward_audit_log` | keep                                                     | Records about one specific version.                                                                                                                                                                                                                                                                                                                                                                                                                                                                                              |
| `imported_component_claims.control_id` and `imported_catalog_controls.source_control_id`                                                                     | keep                                                     | `text` columns naming external controls, not our ids.                                                                                                                                                                                                                                                                                                                                                                                                                                                                            |

Evidence is the ticket's headline loss, and it is the one table this route
cannot move. The upgrade guide, `cli.md` and the three upgrade notes say so
instead of promising that "evidence" is carried. New pushes already land on the bundle's active version (#1910, closed), so only history stays behind, and it stays readable on the old version.

## D2 — The successor is the bundle's active version

`{id}` must be superseded (`superseded_by IS NOT NULL`). The successor is
`SELECT id FROM controls WHERE tenant_id = $1 AND bundle_id = $2 AND
superseded_by IS NULL`, so a chain v1 -> v2 -> v3 lands on v3, not on the
one-hop `superseded_by` (v2, itself superseded). The row is read `FOR UPDATE`,
so a concurrent supersede of the successor waits until the transaction ends
and rows are never moved onto a control that is superseded a moment later.

`409` when `{id}` is the active version (`ErrNoSuccessor`). `404` for an id
that does not exist in the caller's tenant, which is what another tenant's id
looks like under RLS: the route does not say whether the id exists elsewhere.

## D3 — Key collisions leave the old row; nothing is deleted

The successor may already hold a link: an operator moved some by hand, a second
call finds the first call's work, or the successor was assigned its own owner.
The move is `UPDATE ... WHERE NOT EXISTS (successor row with the same key)`.
Rows that collide stay on the old control and are reported as `left_behind`.
Nothing is deleted: `change_controls` and `incident_controls` have no DELETE
policy, and a delete would lose an owner choice made on the successor. When the
successor has an owner, it keeps it.

## D3a — Action-plan links under a frozen audit period stay on the old control

`action_plans` carries `audit_period_id` and has no database guard against an
update once the period is frozen. A link whose plan belongs to a period with
`status = 'frozen'` is excluded from the count and from the move, and is
reported as `left_behind`. `audit_period_frozen_controls` cannot show this on
its own: `atlas_app` holds no UPDATE on it, so no carry-forward could ever
change it. The integration test seeds a plan link under a frozen period and
asserts it stays on the old id. It failed with the filter removed (8 rows
moved, 7 expected: `action_plan_controls` moved 2, left behind 0) and passes with it. `walkthroughs` also carry
`audit_period_id`, but they are kept outright (D1), so they need no filter.

## D4 — A write that RLS filters cannot read as success

Each table's statement is preceded by a count of the rows it should affect. If
`RowsAffected` differs, the transaction fails. That turns a missing UPDATE
policy or grant (zero rows, no error) into a `500` and a rollback instead of a
silent no-op reported as `moved: 0`.

## D5 — Tenant-admin only, gated in the handler

The authz middleware resolves `/v1/controls/{id}/carry-forward` to
write-on-controls, which admits `grc_engineer` and `control_owner`. The
handler checks `authz.IsTenantAdmin`, the same live-role check
`GET /v1/admin/controls/held-back` uses, and returns 403 otherwise. The route
stays under `/v1/controls/{id}/` because the ticket names that path. Moving
it under `/v1/admin/controls/` would have inherited the rego
`tenant_admin_only` carve-out with no handler check, but it would not match
the requested route.

## D6 — Dry run is the real transaction, rolled back

`?dry_run=true` runs the same statements and rolls back, so the counts include
collision skips and match what a real run moves. The CLI's `--dry-run` sends
it. A dry run writes no audit row.

## D7 — Audit row: `control_carry_forward_audit_log`

A new append-only table (SELECT and INSERT policies, plus a BEFORE UPDATE OR
DELETE trigger that refuses for every role, as `vendor_audit_log` does; no
foreign keys to `controls`, because the log outlives the rows it names), one row per
committed call: actor, old id, new id, and per-table `{moved, left_behind}` as
JSONB. A second call writes a row with zero `moved`, so the log shows an
operator ran it twice. The table is not yet a source of the admin audit log,
and per-record rows are not written; both are #3179.

## D8 — Owner assignment at supersede time: declined

The ticket's optional item 4 would assign the owner inside `Store.Upload`.
Declined. It would make every supersede, including the five stock controls the
boot seed supersedes on its own, write an assignment the upload path has never
written, and the carry-forward route already moves the owner. It also changes
`Upload`'s transaction, which #1908 and #2891 shaped carefully. The command
covers the same need with an explicit step.

## D9 — Raw SQL in the store, not sqlc

The statements are generated from a fixed table spec (`carryForwardSpecs`),
with table and column names that are compile-time constants and every value a
bound parameter. One generic loop over a spec list keeps the keep/move table
above and the code in step; ten hand-written sqlc queries would not. The audit
insert is plain SQL for the same reason.

## Follow-up

- #3179: per-record audit rows and the admin audit log as a source.
