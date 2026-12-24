// code_lookup_gate.go bounds what authorization_code requests can cost the
// database: a code must have the shape this server issues, and only so many
// codes are looked up at once.
//
// The bound is on concurrency, not on a client address. Where every client
// shares one address, a per-address allowance lets one sender refuse everybody
// else's sign-in. Here a request waits its turn (waiters are served in the
// order they arrived), and a junk code holds a place for one lookup only. The
// code of a request that is turned away is normally still valid. It may be used
// if the lookup ran out of time during commit.
//
// The bound is per process.
package oauth

import (
	"context"
	"errors"
	"log/slog"
	"net/http"
	"sync/atomic"
	"time"
)

const (
	// codeLookupTimeout bounds one lookup, including the wait for a database
	// connection and for the row lock.
	codeLookupTimeout = 2 * time.Second
	// codeLookupWait bounds the wait for a place. It is longer than
	// codeLookupTimeout, so the lookups ahead can run out of time first, and
	// far shorter than a code's lifetime.
	codeLookupWait = 5 * time.Second
	// codeBusyLogEvery is the least time between log lines about turned-away
	// requests.
	codeBusyLogEvery = time.Minute
)

// errCodeLookupBusy: the code was not looked up, or its lookup ran out of time.
// In the second case it may have been used, if time ran out during commit.
var errCodeLookupBusy = errors.New("oauth: code lookup busy")

type codeGate struct {
	slots         chan struct{}
	waiting       atomic.Int64
	wait          time.Duration
	lookupTimeout time.Duration
	lastBusyLog   atomic.Pointer[time.Time]
}

func newCodeGate(slots int) *codeGate {
	return &codeGate{
		slots:         make(chan struct{}, max(1, slots)),
		wait:          codeLookupWait,
		lookupTimeout: codeLookupTimeout,
	}
}

// run calls lookup while holding one of the gate's places.
func (g *codeGate) run(ctx context.Context, lookup func(context.Context) error) error {
	if !g.acquire(ctx) {
		// A caller that hung up was not turned away.
		if ctx.Err() == nil {
			g.logBusy(ctx)
		}
		return errCodeLookupBusy
	}
	defer func() { <-g.slots }()
	// The caller hanging up does not cancel a started lookup: cancelling a
	// query closes its connection, and the timeout already bounds it.
	lctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), g.lookupTimeout)
	defer cancel()
	err := lookup(lctx)
	if errors.Is(err, context.DeadlineExceeded) {
		g.logBusy(ctx)
		return errors.Join(errCodeLookupBusy, err)
	}
	return err
}

// acquire takes a place, waiting at most g.wait. It reports false when none
// came free in time or the caller went away.
func (g *codeGate) acquire(ctx context.Context) bool {
	if ctx.Err() != nil {
		return false
	}
	select {
	case g.slots <- struct{}{}:
		return true
	default:
	}
	g.waiting.Add(1)
	defer g.waiting.Add(-1)
	timer := time.NewTimer(g.wait)
	defer timer.Stop()
	select {
	case g.slots <- struct{}{}:
		return true
	case <-timer.C:
	case <-ctx.Done():
	}
	return false
}

// logBusy tells the operator that requests are being turned away, at most once
// every codeBusyLogEvery.
func (g *codeGate) logBusy(ctx context.Context) {
	now := time.Now()
	last := g.lastBusyLog.Load()
	if last != nil && now.Sub(*last) < codeBusyLogEvery {
		return
	}
	if g.lastBusyLog.CompareAndSwap(last, &now) {
		slog.WarnContext(ctx, "oauth token: authorization code lookups are busy; answering 503",
			"places", cap(g.slots), "waiting", g.waiting.Load())
	}
}

// writeCodeBusy tells a turned-away sign-in to try again.
func writeCodeBusy(w http.ResponseWriter) {
	w.Header().Set("Retry-After", "1")
	writeOAuthError(w, http.StatusServiceUnavailable, "temporarily_unavailable",
		"sign-in is busy; try again")
}
