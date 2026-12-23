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

The SELECT and UPDATE policies are `EXISTS` on `framework_requirements`, which
runs under the caller's RLS there. A column would need a backfill, a tenant-match
trigger and changes to every edge writer, and `tenantpurge` would discover the
table and class it retained.

The tier route sets no tenant, so it now reaches bundled edges only and answers
404 for a private one.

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

`catalog delete-framework` changes too: an organisation's requirements in the
closure are now tenant data (`--delete-tenant-data`), no longer a blocker.

## Not closed here

- `scf_edge_remap_decide` is SECURITY DEFINER and bypasses RLS. Its super-admin
  routes can still approve a queued proposal on a private edge, which adds an
  edge on the same requirement (so visible only to its owner) and returns no
  rationale. The bulk approval does not tell private proposals apart. Only the
  demo seed writes private edges today.
- `fw_to_scf_edge_tier_transitions` and `scf_edge_remap_proposals` have no RLS.
  They hold edge ids, and the former a free-text note; no rationale. A private
  edge gets a transition row only if a crosswalk import or tier change writes
  one, and neither can reach it through the application role.
