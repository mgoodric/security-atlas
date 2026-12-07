# #3172 — delete-framework hardening (from the #3171 review): decisions log

detection_tier_actual: manual_review
detection_tier_target: integration

The findings came out of the round-2 review of #3171, not from a test. Each one that changed behaviour now has an integration test against real Postgres.

One migration, `20261320000000_tenant_data_purges_detail` (the latest on `main` was `20261319000000`): `tenant_data_purges` gains `tenant_purged`, `catalog_purged` and `nulled` (JSONB, default `[]`) and a `CHECK (kind IN ('unbound_rows','framework_delete'))`.

## D1 — A nulled tenant row is a tenant change (item 2)

`ClosurePlan.Nulled` is now `[]NulledColumn` (rows, tenant rows, tenant ids, retained reason) instead of `[]Count`, because `Count` is the shape the unbound purge records and must not change. A tenant row whose reference to a closure row is set to NULL needs `--delete-tenant-data`, like a deleted one, and in a table that is never written to (ledger or delete guard) it is a blocker. Both show in `TenantData()` and `Blockers()` as `table.column (set to NULL)`.

`countNulled` no longer skips a self-referencing key: `framework_scopes.superseded_by` points at `framework_scopes`, and a scope outside the closure that points at a closure scope is nulled. Its `NOT EXISTS` against the closure already leaves out the closure's own rows, so the skip was never needed. No SET NULL key in the schema today points from a ledger into the closure, so the retained-nulled blocker is covered by a unit test (`TestClosurePlan_NulledTenantRows`), not by an integration seed.

## D2 — The ledger proof is identity, with one declined part (item 3)

At plan time the closure copies the primary key of every tenant-owned row in each ledger table the delete can reach into a temp table; after the delete it fails if any is missing. A count balances when the delete removes one ledger row and a writer appends another; `TestClosure_LedgerProofIsIdentityNotCount` does exactly that and passes only because the check is by identity. A ledger without a primary key falls back to a not-shrunk count. `LedgerTotals` and `CompareLedgerTotals` stay: the unbound purge still uses them under `REPEATABLE READ`.

Declined: ledgers that only a trigger reaches. Neither `pg_constraint` nor `pg_depend` records what a plpgsql body writes, so no catalog signal says which ledger a trigger touches. Covering them means snapshotting every ledger (a scan of `evidence_records` on each delete), and any count of one can be moved by someone else's write. The proof is a backstop behind `Blockers()`, which refuses before any write; the comment on `ledgerProof` says so.

## D3 — Lock waits are bounded and named (item 4)

`SET LOCAL lock_timeout = '5s'` is the first statement in `PlanClosure`, `DeleteFramework`, `ListUnboundRows` and `PurgeUnboundRows`. SQLSTATE 55P03 and 40P01 anywhere in the error chain become `tenantpurge.ErrBusy` ("busy, retry"), wrapping the original. 5 seconds is long enough to ride out a short transaction and short enough that the CLI does not sit on its 5-minute deadline holding locks. The 40P01 mapping is unit-tested with a constructed `PgError`, since a deadlock cannot be provoked reliably.

## D4 — The confirmation is a digest, and the flag is renamed (item 5)

`--confirm-rows N` becomes `--confirm-digest <total>-<12 hex>`: the total, then the first 12 hex digits of a SHA-256 over the sorted per-table counts (and, for `delete-framework`, each table's tenant share and each nulled column). The total stays as a readable prefix so an operator can see the order of magnitude before pasting it. Twelve digits is 48 bits, enough against a plan that changed by accident; the digest is not a security boundary, the operator already holds the DSN.

The flag was renamed rather than overloaded: `--confirm-rows` taking a string would lie about what it is. It is a breaking change to `oauth unbound-rows --purge` only; `catalog delete-framework` is still unreleased (its changelog fragment, `3147.fixed.md`, is still in `changelog.d/`), so it never had `--confirm-rows` in a release. Both are documented in `docs/SELF_HOSTING.md` and `docs-site/docs/migration/oauth.md`, which are updated. `PurgeUnboundRows` now takes the digest string; nothing else about it changed.

## D5 — The purge record splits tenant from catalog rows (item 6)

`purged` keeps the per-table totals it always had. The new columns carry the split: `tenant_purged` (table, rows, tenant ids), `catalog_purged` (table, rows) and `nulled`. The unbound purge writes `[]` for all three, which is what the column default is, so its record is unchanged. Tenant ids come from `array_agg(DISTINCT tenant_id)` in the same query that counts the closure table.

## D6 — SCF anchors are checked on the locked plan (item 7)

The pre-lock count stays, as a cheap early refusal. The locked plan is authoritative: any `scf_anchors` row in it is a blocker. `TestDeleteFramework_AnchorAddedAfterThePreLockCheckRefuses` inserts the anchor from inside the transaction, after the pre-lock count, through a transaction wrapper.

## D7 — Every refusal is named at once (nit 3), and a blocked plan prints no command (nit 2)

`DeleteFramework` collects the active overlay edges, SCF anchors, ledger and nulled blockers, and the consent requirement, and returns one error naming all of them. `DeletePlan` gains `Digest`, `Blockers` and `NeedsConsent`. The CLI prints each blocker and no "to delete, pass" line when `Blockers` is non-empty; when only consent is missing the hint includes `--delete-tenant-data`.

## D8 — One delete-under-savepoint helper (item 10)

`tenantpurge.TryDelete` runs a DELETE under a savepoint and reports a foreign-key violation (23503) as "not yet". `deleteUnbound` and `deleteClosureRows` call it and keep their own error text (`oauthclient: delete all-zeros rows in ...`, `tenantpurge: delete rows in ...`). The no-progress loop is not merged: its error names the caller's package, and the two loops differ in what they track.

## Test changes

`PlanCoversEveryReferencer` now pins which seeded tables are blockers (`framework_posture_targets`, `scf_overlay_remap_proposals`). The unbound-row integration tests change only in the confirmation argument (`PurgeDigest(listed)` where they passed `PurgeableRows(listed)`).
