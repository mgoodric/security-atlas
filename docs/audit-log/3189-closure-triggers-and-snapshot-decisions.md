# #3189 — closure dry run lists triggers; ledger snapshot bounded: decisions log

detection_tier_actual: manual_review
detection_tier_target: integration

Both items came from the review of #3188 (non-blocking findings 3 and 4). Each has an integration test against real Postgres (`internal/api/soc2import/catalog_closure_scope_integration_test.go`).

## D1 — Triggers are listed, not blocked, and not in the digest

`ClosurePlan.Triggers` lists enabled, user-defined (`NOT tgisinternal`) DELETE or UPDATE triggers from `pg_trigger`. It is informational: a delete-guard table such as `audit_periods` has one by design, so a blocker would refuse every delete. The digest confirms row counts and is left unchanged, so existing confirmations stay valid. `atlas-cli catalog delete-framework` prints one line per trigger.

Scope of the table set: closure members, plus tables whose reference is set to NULL (SET NULL / SET DEFAULT children). The delete UPDATEs those rows, so it fires their UPDATE triggers. That second part goes slightly past the ticket's "closure member" wording; a trigger that writes a ledger fires from there just as it does from a member. A SET NULL child counts only when its `Nulled` entry has rows, since a delete that updates none fires nothing.

A trigger matching the `RetainedDeleteTrigger` predicate (row-level BEFORE DELETE) is tagged `(delete guard)` in both printers. It is still listed: a guard can also write a ledger, so hiding it would hide the case the ticket is about.

## D2 — The unbound-rows dry run lists triggers too

`PurgeUnboundRows` has no closure and no identity snapshot: it compares whole-table ledger counts (`LedgerTotals`) before and after. A count catches a trigger that deletes a ledger row, but not one that updates a row, or deletes one and inserts another (the #3172 failure). So the same gap exists there. Ticket #3189 item 1 names the unbound-rows dry run explicitly, so this change is required by the ticket, not extra. `oauth unbound-rows` now prints a `trigger` line per user DELETE/UPDATE trigger on the tables the purge would delete from (`oauthclient.ListUnboundWithTriggers`, from the same listing as the counts; one shared `tenantpurge.UserTriggers`). It is informational and changes nothing about what the purge does or its digest.

## D3 — Snapshot narrowing

For each reachable ledger table with a primary key, the snapshot keeps tenant rows that are a closure row of that table, or that have a foreign key into a closure row (the same join as `countNulled`). `verify` still checks that each snapshot row exists; it does not re-apply the predicate, since a nulled row no longer matches it after the delete.

What this gives up: the snapshot used to hold every tenant row of a reachable ledger, so it caught a trigger on a closure member that deleted a ledger row unrelated to the closure (no foreign key into it). That case is no longer covered by the proof. It is the trade the ticket asks for, and the trigger listing (D1) is what tells the operator such a write is possible.

The foreign-key branch is tested with a throwaway SET NULL ledger child that is not a closure member (`TestClosure_LedgerSnapshotFollowsASetNullKeyFromANonMember`), since no such table exists in the schema.

A ledger table without a primary key keeps the whole-table tenant count: `verify` recounts the whole table, so a narrowed "before" would always pass.

`TestClosure_LedgerProofIsIdentityNotCount` is unchanged and passes: the row it removes references the closure through `framework_version_id`.
