# 3251 — edge isolation and no catalog inserts by the application role

| Field                 | Value         |
| --------------------- | ------------- |
| detection_tier_actual | manual_review |
| detection_tier_target | integration   |

The defects came from the review of #3236: `atlas_app` could read another
organisation's private edges (rationale included) in `fw_to_scf_edges`, set
their tier, and insert NULL-tenant `frameworks` and `framework_versions`.
`internal/db/fw_to_scf_edges_rls_integration_test.go` now covers all three.
Supersedes 3218 D4, and the purge consequence in 3218 D2.

## D1. Edges follow their requirement; no `tenant_id` column

The SELECT and UPDATE policies are `framework_requirement_id IN (SELECT id FROM
framework_requirements)`, which runs under the caller's RLS there. A column would need a backfill, a tenant-match
trigger and changes to every edge writer, and `tenantpurge` would discover the
table and class it retained.

The tier route sets no tenant, so it now reaches bundled edges only and answers
404 for a private one.

The form matters. A correlated `EXISTS` ran per row, the planner estimated one
surviving edge, and `FrameworkPosture` went from 3 ms to 480 ms (nested loop
against the view's own visibility join). `IN` is hashed once per query.

## D2. A restrictive own-tenant INSERT policy

Mirrors 3218's `own_tenant_delete`. The catalog importers connect as
`atlas_migrate` (BYPASSRLS) and are unaffected.

## D3. `framework_requirements` is a named exception in `tenantpurge`

It has no `atlas_app` DELETE grant (3218 D2) and a BEFORE DELETE trigger (#2240),
so both signals classed it retained. Granting DELETE would add a write path for
the sake of a label, and relaxing either signal in general could make a real
ledger deletable. The exception names the one table.

The unbound-row purge now removes an all-zeros private framework. It deletes
`fw_to_scf_overlay_edges` first: an active mapping refuses its requirement's
delete, and a retired one writes to the overlay audit ledger when it goes.

It keeps the requirements of a version it keeps. Retention otherwise passes
only from a referencing row to the referenced one, so an audit period held its
version while the version was emptied.

`catalog delete-framework` changes too: an organisation's requirements in the
closure are now tenant data (`--delete-tenant-data`), no longer a blocker.

## Not closed here

- `scf_edge_remap_decide` is SECURITY DEFINER and bypasses RLS. Its super-admin
  routes can still approve a queued proposal on a private edge, which adds an
  edge on the same requirement (so visible only to its owner). Bulk approval
  does not tell private proposals apart, and its result carries their edge ids.
  Tracked as #3264, which blocks #3219.
- `fw_to_scf_edge_tier_transitions` and `scf_edge_remap_proposals` have no RLS.
  The first holds edge ids and a note, and a note can carry rationale: the
  crosswalk importer's sync records the rationale it replaced
  (`carriedSyncNote`). Only the importer writes that note, for bundled
  versions, so no private rationale reaches it today.

## D4. Query cost

Synthetic set, as `atlas_app`: 2,000 requirements, 6,000 edges, five
frameworks, median of 25 runs, against the schema without this migration.

| Query                                | Tenant controls | Before          | After           |
| ------------------------------------ | --------------- | --------------- | --------------- |
| `FrameworkPosture`                   | 0               | 2.8 to 3.0 ms   | 9.7 ms          |
| `FrameworkPosture`                   | 400             | 1.23 to 1.29 s  | 1.42 to 1.52 s  |
| `ListAnchorsForRequirementWithEdges` | 400             | 0.11 to 0.12 ms | 0.42 to 0.45 ms |

The traversal cost grows with the number of visible requirements (the hash).
The view's own visibility filter is now redundant but stays: removing it moved
`FrameworkPosture` by about 1% with controls (1.49 s to 1.48 s).

The 400-control baseline is slow without this change; that is a property of this
synthetic set (no evaluations), not measured on a real catalog. The other
queries that read the view were not timed.
