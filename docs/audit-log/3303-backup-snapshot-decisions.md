# 3303 — backup reads one snapshot: decisions

Follow-up to the review of #3301.

## Decisions

### D1 — `Dump` owns a read-only REPEATABLE READ transaction

`Dump` takes something that can begin a transaction, not something that can
query, so no caller can read the tables outside one snapshot. Nothing is written
to the database, so the transaction always ends in a rollback.

**Confidence:** high.

### D2 — What the long transaction costs the live database

The transaction stays open until the last row is written, so a slow target
lengthens it. While it is open:

- vacuum cannot remove row versions that died after the snapshot was taken, in
  any table of the cluster's `atlas` database. Busy tables grow until it ends.
- an `ACCESS SHARE` lock is held on every table read so far. Reads and writes
  continue. `ALTER TABLE`, `DROP` and `TRUNCATE` on those tables wait, and
  later queries on a table with a waiting one queue behind it. Before, each lock
  lasted one table.

**Revisit:** if a migration or a re-import is seen waiting on a backup.

### D3 — One hour, `ATLAS_BACKUP_MAX_DURATION`

One backup may take an hour by default. The limit cancels the query and the
upload, records the run as failed and raises the alert, which names the limit
and the setting. An hour is a small share of the 24-hour backup interval and
bounds the cost in D2. It is a judgment, not a measurement: a 156 GiB artifact
(the S3 cap) would need about 45 MiB/s to fit. An operator with a large
database or a slow target raises it. Postgres `transaction_timeout` was not
used because it needs PostgreSQL 17 and this project supports 16.

The limit is enforced by the atlas process. A write to a hung local filesystem
cannot be interrupted, so the alert waits until that write returns.

**Confidence:** medium.

### D4 — Cleaning up an upload whose answer was lost is best-effort

A request that publishes an S3 object can succeed and lose its response. Put
then aborts the upload and deletes the object. If the store is unreachable, or
finishes the request after the delete arrives, a complete dump can stay listed
while its run is recorded as failed. The restore check is not affected: it picks
the latest run recorded as succeeded. Rotation does count the leftover.

**Confidence:** high.

## Known bounds

`TRUNCATE` and table-rewriting DDL are not MVCC-safe: if one commits after the
snapshot is taken and before the dump reads that table, the table is dumped
empty. `pg_dump` narrows this window by locking every table first. That is not
done here; the SCF catalog import is the one place in the application that
truncates.

The catalog is read in the same transaction, but `format_type` uses the current
catalog, so concurrent DDL can still fail a backup.

## Detection-tier classification

- `detection_tier_target`: integration
- `detection_tier_actual`: manual_review — found reviewing #3301.
  `TestBackupReadsOneSnapshot` now covers it.
