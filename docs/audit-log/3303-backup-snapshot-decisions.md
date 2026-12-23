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
- an `ACCESS SHARE` lock is held on every table. Reads and writes
  continue. `ALTER TABLE`, `DROP` and `TRUNCATE` on those tables wait, and
  later queries on a table with a waiting one queue behind it. Before, each lock
  lasted one table; now every table is locked from the start (D5).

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

### D5 — Lock every table before the snapshot is taken

`TRUNCATE` and table-rewriting DDL are not MVCC-safe
([PostgreSQL 16, caveats](https://www.postgresql.org/docs/16/mvcc-caveats.html)):
one that commits after the snapshot shows the table as empty to it, and the
backup would count as good. `Dump` lists the tables, then locks them all in
`ACCESS SHARE` mode before the transaction's first query, which is when
REPEATABLE READ takes its snapshot
([LOCK](https://www.postgresql.org/docs/16/sql-lock.html)). A table in the
snapshot that was not locked fails that attempt.

The wait for all the locks is 500 ms, with 20 attempts 2 s apart. A migration
runs its file in one transaction, so it can hold one table and then ask for one
the backup has: a deadlock, in which Postgres aborts the session whose check
finds it. 500 ms is half the default `deadlock_timeout`, so the backup is gone
before the migration has waited long enough to check. This assumes the default
or higher; an install that sets `deadlock_timeout` to 500 ms or less can still
see a migration aborted, and it can be rerun. A table held for more than about
45 s fails that backup and raises the alert.

`TestBackupTruncateDuringTheDump`, `TestBackupSnapshotFollowsTheLocks` and
`TestBackupGivesWayToAMigration` cover it.

**Confidence:** high.

### D6 — A random suffix in the artifact name

Two replicas sharing a target could pick the same one-second name, and one's
cleanup could delete the other's backup. Names are now
`atlas-backup-<time>-<8 hex>.sql`. Names without a suffix still restore, sort
and rotate. An image older than this change does not recognise the new names,
so after a downgrade its rotation leaves them in place.

The suffix only separates the files. Replicas sharing a target are still not
safe: rotation keeps one backup a day and runs before the run is recorded as
succeeded, so one replica can delete another's new artifact, and the restore
check then looks for a file that is gone. Separate targets do not fix it: the
restore check takes the newest successful run in the shared `backup_runs` table
and looks for that file in its own target. That is open.

**Confidence:** high.

## Known bounds

The catalog is read in the same transaction, but `format_type` uses the current
catalog, so concurrent DDL on a type can still fail a backup.

## Detection-tier classification

- `detection_tier_target`: integration
- `detection_tier_actual`: manual_review — found reviewing #3301.
  `TestBackupReadsOneSnapshot` now covers it.
