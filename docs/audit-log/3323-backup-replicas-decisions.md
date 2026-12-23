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
restart no longer makes a backup, and that replicas sharing a target can leave
up to one and three quarter intervals between backups if the one that made the
last backup goes away.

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

## Left alone

- An ephemeral `atlas_restore_verify_*` database left by a killed replica is not
  dropped: advisory locks are per database, so it could belong to another
  install on the same cluster.
- A replica waiting for the lock raises no alert of its own. Every run that holds
  the lock is time-limited.
