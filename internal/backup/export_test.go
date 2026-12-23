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
