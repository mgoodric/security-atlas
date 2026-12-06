# #3147 — Catalog safety: deleting a stray framework, and upserts that clobber a version: decisions log

detection_tier_actual: manual_review
detection_tier_target: integration

The four hazards were found in the review of #3143, not by a test. Each is now an integration test against real Postgres.

One migration, `20261318000000_tenant_data_purges_kind` (the latest on `main` was `20261317000000`): `tenant_data_purges` gains `kind` and `subject` so the framework delete is recorded in the ADR 0032 table beside the unbound-row purge.

## D1 — The upsert keeps the stored row wherever the import is silent or would change the lifecycle

`UpsertFrameworkVersion` now sets `effective_from = COALESCE(EXCLUDED.effective_from, stored)`, the same for `effective_to`, and `status = stored status`. A dateless re-import keeps the date; an explicit new date still wins. `status` is never rewritten by an import: a `legacy` or `withdrawn` version stays so. Promotion and revert already belong to `internal/frameworkversion`; an importer that flipped `legacy` to `current` broke the at-most-one-current invariant, because nothing demoted the version holding the slot. The cost: re-importing an old version never makes it current again. That is the intended behaviour; an operator promotes it through the admin route.

Because the returned status can now be `legacy`, both importers call `SetLatestVersion` only when the returned version is `current`. Without that, a legacy re-import would still repoint `frameworks.latest_version_id`.

## D2 — A malformed release date is an error, not a NULL

Both `parseDate` copies returned an invalid date for any parse failure, which the upsert then wrote (or, with D1, silently skipped). They now return an error and the importers refuse before writing anything, which covers `--release-date`, YAML `release_date` and a JSON catalog's `release_date` in one place. Only an exact `YYYY-MM-DD` passes; surrounding whitespace is refused.

## D3 — `--allow-code-titles` cannot add a code-only requirement to a version that already exists

The immutability trigger blocks UPDATE only, so an INSERT slips a requirement into a frozen version, and a code-only title cannot be fixed afterwards. Decision: refuse inserting a requirement whose title is its own code into a version that existed before the import. A titled requirement may still be added: a bundled YAML that gains a requirement should land on its own version, and refusing every insert would break that. A new version takes code-only titles as before. The error names `--framework-version` and `--titles`. Enforced in `importIntoTx`, since the loader has no database; no INSERT trigger, because it would block the titled case too.

## D4 — `atlas-cli catalog delete-framework <slug>` is the removal procedure, built on the ADR 0032 mechanism

The first cut listed the referencing tables by hand. Review found it missed tables (edge and overlay remap proposals and decisions reached through edge ids, `decision_scope_predicates`, `csf_profile_selections`, `fw_to_scf_edge_tier_transitions`), counted a remap table by the wrong column, and could be raced: a row committed between the count and the delete cascaded away uncounted. A second, hand-maintained mechanism beside `PurgeUnboundRows` is what ADR 0032 rules out, so it was replaced.

`internal/tenantpurge` is the shared code, extracted from `internal/auth/oauthclient/unboundrows.go` with no behavior change there (its tests pass unmodified apart from the moved unit tests): the runtime classification of tenant tables into append-only ledgers and delete-guarded tables, the `pg_constraint` foreign-key listing, the ledger-unchanged proof, and the `tenant_data_purges` record. `tenantpurge.PlanClosure` adds what the framework delete needs and the unbound purge did not: a closure walk rooted at the `frameworks` row. It follows every cascade, restrict and no-action foreign key to a fixpoint, so transitive cascades are covered and the next migration that adds a cascading FK is covered without an edit here. `SET NULL` referencers are not removed; the plan counts them (`frameworks.latest_version_id`).

Rows are identified by primary key, not `ctid`: a cascade that `SET NULL`s `frameworks.latest_version_id` rewrites the framework tuple, and a `ctid` captured earlier then matches nothing (found by the integration test, which left the framework behind). A table without a primary key refuses the walk.

Every closure row is locked `FOR UPDATE` as it joins. A foreign-key insert takes `FOR KEY SHARE` on its parent, so a concurrent writer blocks until the delete ends and then fails on the missing parent; `TestDeleteFramework_ConcurrentReferencerBlocksUntilDeleteEnds` holds the plan open, inserts from a second connection, and asserts it blocks and then gets a foreign-key violation. The review offered locking or `REPEATABLE READ` with a serialization failure treated as a refusal; this uses locking, which makes the delete wait instead of fail.

The ledger-unchanged proof is not-shrunk, not equal, and counts only ledgers the delete can reach (closure tables and tables with a foreign key into one). `PurgeUnboundRows` can demand equality because it runs under `REPEATABLE READ`; this delete runs under `READ COMMITTED`, where an unrelated tenant's append would otherwise fail it, and the overlay-edge guard trigger itself appends to `fw_to_scf_overlay_edge_audit_log` when a retired edge cascades (both caught by tests, `TestDeleteFramework_RetiredOverlayEdgeIsDeletedWithConsent` and `..._UnrelatedLedgerAppendDoesNotFailTheDelete`). A ledger still never loses a row. Not counting unreachable ledgers also avoids whole-table counts of tables like `evidence_records`.

`frameworkversion.DeleteFramework` (moved out of `soc2import`; the importers do not call it) wraps the walk and refuses, before any write:

- slug `scf`, or a framework owning SCF anchors;
- a tenant row in a table that is an append-only ledger or guarded by a BEFORE DELETE trigger (`audit_periods`, `framework_posture_targets`, the overlay remap tables), whatever consent is given;
- tenant rows in a deletable table (scopes, CSF ratings and profiles, overlay edges) without `--delete-tenant-data`;
- a `--confirm-rows` that is not the plan's total.

Catalog tables (`frameworks`, versions, requirements, edges) carry a NULL `tenant_id` and classify as ledgers because the app role cannot delete them. Only rows with a non-NULL `tenant_id` count toward a refusal or the ledger-unchanged proof, so the catalog rows the delete exists to remove are not mistaken for protected ledgers. A global-catalog remap proposal or decision (`scf_edge_remap_*`) has no tenant and goes with its edge; a tenant overlay remap decision blocks.

A committed delete writes a `tenant_data_purges` row (`kind = framework_delete`, `subject` = the slug) in the same transaction. It is a dry run unless `--confirm-rows N` restates the dry run's total, the same shape as `oauth unbound-rows --purge`. It needs the `atlas_migrate` DSN: `BYPASSRLS` makes the counts cover every tenant.

The `#3132` sibling-slug warning names the command. Both importers now share `catalog.ParseReleaseDate` for the strict `YYYY-MM-DD` rule.
