# #3323: backups with several replicas

Both problems in the ticket were confirmed in the code: rotation ran over the
whole target with nothing to stop two replicas at once, and the restore check
took the newest successful row from `backup_runs` whichever target held it.

- detection_tier_actual: manual_review
- detection_tier_target: integration

## D1: one session advisory lock, polled

Namespace `advisorylock.Backup` covers backup, rotation and restore check. The
other scheduled jobs use transaction locks; here that would leave a transaction
open for as long as a backup takes, so this one is a session lock on its own
connection. It is polled, because a statement blocked on a lock holds a
snapshot. A transaction-mode pooler would break it.

The holder pings the session and stops if it is gone. The session sets short TCP
keepalives so that Postgres drops a lost node's lock in about two minutes.

## D2: a run is skipped when the target is up to date

A lock alone would still give one backup per replica per interval. A scheduled
run is skipped when the same location has a success younger than three quarters
of the interval. Not the whole interval: a run that started late, after waiting
for the lock, would push the next one a full tick away. The cost is that a
restart no longer makes a backup. A run that is not due says when one interval
will have passed since the last success, and the scheduler comes back then, so
neither a restart nor another replica's backup stretches the gap past an
interval (plus the time a run waits for the lock).

This reads "one copy makes the backup" per target: replicas with their own
targets still each make their own, or their volumes would hold nothing.

## D3: the location is a marker in the target

A path is the same on two pods' separate volumes, and a hostname differs between
pods sharing one. So `Location` reads an identifier stored in the target, written
under the lock on first use. Rows from before this change have none and are not
picked. A restore check with no backup at its own location, while others exist,
is skipped without a row or alert: they belong to other replicas. A target whose
volume was wiped looks the same, until its next backup.

## D4: success is recorded before rotation

Rotating first meant a crash could delete the last recorded backup while the new
one was unrecorded. A run left `running` is marked failed by the next backup at
its location. Its artifact is not deleted: each backup holds its own run as
`running`, so after a restore that row names the artifact restored from.

## D5: the restore check has a time limit

It now holds the lock, so a hung one would block every backup. The limit is four
times `ATLAS_BACKUP_MAX_DURATION`. The factor is a judgment, not a measurement.

## D6: a holder that hangs is reported, not broken

Not every run that holds the lock is bounded: `LocalTarget` makes plain file
calls, which ignore the context and on a dead mount do not return, while the
ping keeps the session alive. So a replica that has waited on one holder for
four times `ATLAS_BACKUP_MAX_DURATION` plus five minutes records a failed run,
raises the alert and keeps waiting, repeating the report once per interval. It does not take the lock away: the hung
call could still finish and delete. The restore check stops waiting for a first
sweep after the same time, so that a lone replica hung in its first backup still
gets the report. Such a lone replica is reported after about twice that time
(8h10m at the defaults): the wait for the sweep, then the wait for the lock.
Until the hung replica is restarted, no replica backs up,
including those with healthy targets of their own.

## D7: the S3 marker is created with a conditional put

An identity without `s3:ListBucket` is refused, not told "missing", when it
reads an absent object. `If-None-Match: *` needs only `s3:PutObject` and cannot
replace a marker. A store that answers `NotImplemented` falls back to a listing
under the prefix rotation uses. A store that silently ignores the header and also
refuses the read would have its marker overwritten; that needs an identity that
cannot read its own backups, which could not restore them either.

A marker written after a refused read is read back, and what is stored there is
the identifier. That covers a write whose answer was lost and whose retry gets
`PreconditionFailed` from the first one. On a store that ignores the condition,
an identity without `s3:GetObject` still overwrites the marker on each run. The
read-back changes only that the run then fails and alerts, where it would
otherwise skip the restore check without a word (corrected in #3362).

## Left alone

- An ephemeral `atlas_restore_verify_*` database left by a killed replica is not
  dropped: advisory locks are per database, so it could belong to another
  install on the same cluster.
