# 3264 — Crosswalk remap leaves private requirements alone: decisions log

detection_tier_actual: manual_review
detection_tier_target: integration

Found in the review of #3260. No test put a private requirement in front of the
definer functions, which bypass the RLS the queue's list relies on.

## Decisions

1. **One definition of a catalog edge.** `scf_edge_remap_catalog_edge_ids()`
   (requirement, version and framework all bundled, as the list joins them) is
   used by the proposals' RLS policy, both definer functions and the importer's
   edge query.
2. **A private proposal is "not found".** `scf_edge_remap_decide` raises the
   same error as for an unknown id, before the status check, for all three
   decisions.
3. **The owning organisation can't read them either.** The policy tests the
   edge's tenant columns, not only visibility. The queue has no tenant route.
4. **`scf_edge_remap_decisions` gets the same rule.** It repeats the edge ids
   and SCF codes and `atlas_app` holds SELECT on it.
5. **The importer skips private edges.** It calls `scf_edge_remap_decide` for
   carry-forward, so a private edge would otherwise abort the import.
   Consequence: a private mapping is no longer carried to a new SCF release,
   and stops counting in default (current release) coverage after the upgrade.
   Today only the demo seed creates such edges. #3220 (where it is an acceptance criterion) has to
   give private mappings their own carry-forward, as #1804 did for overlays.
6. **Rows already queued or decided are hidden, not deleted.** Edges an earlier
   bulk approval or import copied onto private requirements also stay.
7. **Purge: catalog edges are a listed count, not a delete.** They go by
   cascade from the requirement, so they enter the digest, total and record,
   and share the requirements' retained reason.
