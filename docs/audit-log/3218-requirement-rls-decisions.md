# 3218 — requirement isolation for organisation-owned frameworks

| Field                 | Value         |
| --------------------- | ------------- |
| detection_tier_actual | manual_review |
| detection_tier_target | integration   |

The defect: `atlas_app` could delete a bundled `framework_versions` row (HIPAA's
67 requirements cascaded to 0, in a rolled-back transaction) or re-tenant it.
The `tenant_or_catalog` policy and the table-wide UPDATE grant from `init` both
allowed it. `TestFrameworkRequirementsRLS_AppRoleCannotChange` now covers it.

## D1. A stored `tenant_id`, checked by trigger

The column mirrors the version's. A composite foreign key cannot enforce that:
MATCH SIMPLE skips the check when the child's `tenant_id` is NULL. The trigger
refuses a mismatch and does not fill the value in, so a writer that omits it
for a private version fails loudly.

## D2. No new write grant

`atlas_app` keeps SELECT only on requirements. The write policies exist so a
later grant (the "add your own framework" work) is bounded from the start.

Consequence: `tenantpurge` discovers tables by `tenant_id` and classes this one
as retained (no DELETE grant). Bundled rows have no tenant, so deleting a
bundled framework with bundled versions is unaffected. A tenant-owned version
under a bundled framework (no product path creates one) has tenant rows in a
retained table, which would likely block that delete even with
`--delete-tenant-data`; this case was not run. The unbound-row purge now keeps a private framework of the
all-zeros tenant if it has requirements, instead of cascading through them. The
change that grants writes should revisit this.

## D3. The parents' grants and delete policies

Criterion 2 ("the application role can't change them") needs them. UPDATE is
narrowed to the two columns 20260612090000 already meant to grant; DELETE gets a
RESTRICTIVE own-tenant policy. The alternative, a trigger per verb, would also
bind the owner role and block catalog maintenance.

## D4. The view filters; the base table does not

`effective_fw_to_scf_edges` now joins requirement visibility. `fw_to_scf_edges`
itself has no `tenant_id` and stays readable by `atlas_app`, so a query written
against it directly, without joining requirements, would see the ids and
rationale of private requirements' edges. The crosswalk-tier queries do read
one edge by id without that join; their endpoints require super_admin and
return no requirement text or rationale. Only the demo seed writes private
edges today. Close this before "add your own framework" writes any.

## D5. Query plans

Measured with a 1,591-control catalog (the pinned SCF 2026.3 ids and titles),
all five bundled crosswalks and the demo tenant, as `atlas_app`, median of 25
runs, alternating the down and up migrations. Differences changed sign between
rounds. Buffer hits rose by 3 to 20 blocks on queries that read the view. The
plan change is the view's visibility filter: one added scan (FrameworkPosture)
or primary-key probe (requirement traversal) of `framework_requirements`.
