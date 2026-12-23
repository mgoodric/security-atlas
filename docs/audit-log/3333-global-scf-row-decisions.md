# #3333: one global SCF framework row

detection_tier_actual: integration
detection_tier_target: integration

## D1: refuse the slug in the loader, no unique index

The ticket allowed either. The loader refusal was chosen.

- The two catalog writers derive a framework's id from its slug, each in
  its own namespace. `scf` is the one slug both can write, so refusing it
  in the crosswalk loader closes the production path.
- A partial unique index on `slug WHERE tenant_id IS NULL` would fail the
  upgrade on an install that already has a duplicate, unless the migration
  also deleted catalog rows on its own.

Cost: nothing at the database level stops a hand-written second row.

## D2: existing duplicates are left in place

The operator removes one with a rename and `catalog delete-framework`
(`docs/operator/scf-crosswalk-import.md`). Run once on a scratch cluster
against a duplicate made by the pre-fix CLI.

## D3: the SQL e2e fixtures are unchanged

`fixtures/e2e/controls-list.sql` and `evidence-list.sql` insert a fixed-id
`scf` row without looking for another. Their anchors and versions hang off
that id, and the Playwright job imports no SCF catalog, so there is only
ever one row there. Loading them into a database that holds a real catalog
still adds a second.
