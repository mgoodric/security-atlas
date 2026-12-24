package backup

import "time"

// DumpTableData, SetLockWait and SetSnapshotAttempts are seams for the integration tests.
var DumpTableData = dumpTableData

// SetLockWait shortens the wait for table locks and returns the undo.
func SetLockWait(wait, pause time.Duration) func() {
	oldWait, oldPause := lockWait, snapshotRetryPause
	lockWait, snapshotRetryPause = wait, pause
	return func() { lockWait, snapshotRetryPause = oldWait, oldPause }
}

// SetSnapshotAttempts changes how often Dump tries for its locks.
func SetSnapshotAttempts(n int) func() {
	old := snapshotAttempts
	snapshotAttempts = n
	return func() { snapshotAttempts = old }
}

// LocationMarker is the name of the target's identifier file.
const LocationMarker = locationMarker

// SetLockTimings shortens the backup lock's poll and ping and returns the undo.
func SetLockTimings(poll, ping time.Duration) func() {
	oldPoll, oldPing := lockPollInterval, lockPingInterval
	lockPollInterval, lockPingInterval = poll, ping
	return func() { lockPollInterval, lockPingInterval = oldPoll, oldPing }
}

// SetClock fixes the time a backup is named for. Names carry whole seconds, so
// two backups a test makes in one second would rotate in either order.
func SetClock(b *Backuper, at time.Time) { b.now = func() time.Time { return at } }

// SetStuckAfter and SetVerifyStuckAfter shorten the wait after which a held
// lock is reported.
func SetStuckAfter(b *Backuper, d time.Duration) { b.stuckAfter = d }

// SetVerifyStuckAfter is SetStuckAfter for the restore check.
func SetVerifyStuckAfter(v *Verifier, d time.Duration) { v.stuckAfter = d }

// SetWaitClock and SetVerifyWaitClock replace the clock a wait for the lock is
// timed by.
func SetWaitClock(b *Backuper, now func() time.Time) { b.waitClock = now }

// SetVerifyWaitClock is SetWaitClock for the restore check.
func SetVerifyWaitClock(v *Verifier, now func() time.Time) { v.waitClock = now }
