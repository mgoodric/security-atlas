package grouprole

import "time"

// SetSignInLockWait shortens how long a sign-in waits for the admin-roster
// lock, so a test can reach the limit quickly.
func (r *Resolver) SetSignInLockWait(d time.Duration) { r.signInLockWait = d }
