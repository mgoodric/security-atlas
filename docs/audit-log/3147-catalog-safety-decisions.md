# #3147 — Catalog safety: deleting a stray framework, and upserts that clobber a version: decisions log

detection_tier_actual: manual_review
detection_tier_target: integration

The four hazards were found in the review of #3143, not by a test. Each is now an integration test against real Postgres.

No schema change and no migration: the latest migration on `main` is `20261317000000`, and nothing here needed a column, constraint or trigger.

## D1 — The upsert keeps the stored row wherever the import is silent or would change the lifecycle

`UpsertFrameworkVersion` now sets `effective_from = COALESCE(EXCLUDED.effective_from, stored)`, the same for `effective_to`, and `status = stored status`. A dateless re-import keeps the date; an explicit new date still wins. `status` is never rewritten by an import: a `legacy` or `withdrawn` version stays so. Promotion and revert already belong to `internal/frameworkversion`; an importer that flipped `legacy` to `current` broke the at-most-one-current invariant, because nothing demoted the version holding the slot. The cost: re-importing an old version never makes it current again. That is the intended behaviour; an operator promotes it through the admin route.

Because the returned status can now be `legacy`, both importers call `SetLatestVersion` only when the returned version is `current`. Without that, a legacy re-import would still repoint `frameworks.latest_version_id`.

## D2 — A malformed release date is an error, not a NULL

Both `parseDate` copies returned an invalid date for any parse failure, which the upsert then wrote (or, with D1, silently skipped). They now return an error and the importers refuse before writing anything, which covers `--release-date`, YAML `release_date` and a JSON catalog's `release_date` in one place. Only an exact `YYYY-MM-DD` passes; surrounding whitespace is refused.

## D3 — `--allow-code-titles` cannot add a code-only requirement to a version that already exists

The immutability trigger blocks UPDATE only, so an INSERT slips a requirement into a frozen version, and a code-only title cannot be fixed afterwards. Decision: refuse inserting a requirement whose title is its own code into a version that existed before the import. A titled requirement may still be added: a bundled YAML that gains a requirement should land on its own version, and refusing every insert would break that. A new version takes code-only titles as before. The error names `--framework-version` and `--titles`. Enforced in `importIntoTx`, since the loader has no database; no INSERT trigger, because it would block the titled case too.

## D4 — `atlas-cli catalog delete-framework <slug>` is the removal procedure

It is a CLI over a `soc2import.DeleteFramework` function, mirroring how the stray was created: no HTTP route, no authz surface, no OpenAPI entry. It is a dry run unless `--yes`, runs in one transaction, and needs the `atlas_migrate` DSN, whose `BYPASSRLS` makes the tenant counts cover every tenant (the integration test seeds a tenant scope and gets a readable refusal, not an FK error).

Refusals, all before any write: slug `scf` or a framework owning SCF anchors (the cascade would wipe every crosswalk); a tenant `audit_periods` or `control_import_batches` reference (never removed); a tenant `framework_scopes`, `framework_posture_targets`, `csf_tier_ratings`, `csf_profiles` or overlay-edge reference, unless `--delete-tenant-data`. `framework_scopes` is `ON DELETE RESTRICT` and is deleted explicitly first; the rest cascade. Not covered: `fw_to_scf_edges` and requirements need no explicit delete (they cascade). The `#3132` sibling-slug warning now names the command.
