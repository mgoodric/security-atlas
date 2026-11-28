package githubwebhook

import "time"

// SetPushTimeout shortens the per-push bound so a test can observe it
// without waiting the production 10s.
func SetPushTimeout(h *Handler, d time.Duration) { h.pushTimeout = d }

// PushTimeout is the production per-push bound.
const PushTimeout = pushTimeout
