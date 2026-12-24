package oauth

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/mgoodric/security-atlas/internal/auth/oauthcode"
)

// hold fills every place in g with lookups that last until release is closed.
func hold(g *codeGate, release <-chan struct{}, wg *sync.WaitGroup) {
	for range cap(g.slots) {
		wg.Go(func() {
			_ = g.run(context.Background(), func(context.Context) error { <-release; return nil })
		})
	}
}

func TestCodeGate_CapsConcurrentLookups(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		g := newCodeGate(3)
		var running, peak, done atomic.Int64
		var wg sync.WaitGroup
		for range 50 {
			wg.Go(func() {
				err := g.run(context.Background(), func(context.Context) error {
					n := running.Add(1)
					for p := peak.Load(); n > p && !peak.CompareAndSwap(p, n); p = peak.Load() {
					}
					time.Sleep(100 * time.Millisecond)
					running.Add(-1)
					return nil
				})
				if err == nil {
					done.Add(1)
				}
			})
		}
		wg.Wait()
		// 17 rounds of 100ms fit in the 5s wait, so nobody is turned away.
		if peak.Load() != 3 || done.Load() != 50 {
			t.Fatalf("peak = %d, done = %d; want 3, 50", peak.Load(), done.Load())
		}
	})
}

func TestCodeGate_TurnsAwayWithoutALookup(t *testing.T) {
	t.Parallel()
	for name, patience := range map[string]time.Duration{
		"wait runs out":   time.Hour,
		"caller gives up": time.Second,
	} {
		synctest.Test(t, func(t *testing.T) {
			g := newCodeGate(1)
			g.lookupTimeout = time.Hour
			release := make(chan struct{})
			var wg sync.WaitGroup
			hold(g, release, &wg)
			synctest.Wait()

			ctx, cancel := context.WithTimeout(context.Background(), patience)
			defer cancel()
			start := time.Now()
			err := g.run(ctx, func(context.Context) error {
				t.Errorf("%s: lookup ran", name)
				return nil
			})
			if !errors.Is(err, errCodeLookupBusy) {
				t.Errorf("%s: err = %v; want busy", name, err)
			}
			if got, want := time.Since(start), min(patience, codeLookupWait); got != want {
				t.Errorf("%s: waited %v; want %v", name, got, want)
			}
			close(release)
			wg.Wait()
		})
	}
}

// A lookup that stalls gives its place up when its time runs out, to a waiter
// that arrived while it held it.
func TestCodeGate_BoundsTheLookup(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		g := newCodeGate(1)
		stalled := make(chan error, 1)
		go func() {
			stalled <- g.run(context.Background(), func(ctx context.Context) error {
				<-ctx.Done()
				return ctx.Err()
			})
		}()
		synctest.Wait()

		start := time.Now()
		if err := g.run(context.Background(), func(context.Context) error { return nil }); err != nil {
			t.Fatalf("waiter: %v", err)
		}
		if got := time.Since(start); got != codeLookupTimeout {
			t.Errorf("waiter admitted after %v; want %v", got, codeLookupTimeout)
		}
		if err := <-stalled; !errors.Is(err, errCodeLookupBusy) {
			t.Errorf("stalled lookup = %v; want busy", err)
		}
	})
}

func TestCodeGate_PlacesAreHalfThePool(t *testing.T) {
	t.Parallel()
	for conns, want := range map[int]int{1: 1, 4: 2, 9: 4} {
		// The pool connects on first use, so no database is needed.
		pool, err := pgxpool.New(context.Background(),
			fmt.Sprintf("postgres://app@127.0.0.1:1/app?pool_max_conns=%d", conns))
		if err != nil {
			t.Fatal(err)
		}
		defer pool.Close()
		var ep TokenEndpoint
		ep.AttachAuthCodeStore(oauthcode.New(pool))
		if got := cap(ep.codeGate.slots); got != want {
			t.Errorf("pool of %d: places = %d; want %d", conns, got, want)
		}
	}
}

func TestCodeGate_FreesThePlaceAfterAPanic(t *testing.T) {
	t.Parallel()
	g := newCodeGate(1)
	func() {
		defer func() { _ = recover() }()
		_ = g.run(context.Background(), func(context.Context) error { panic("lookup") })
	}()
	if got := len(g.slots); got != 0 {
		t.Fatalf("places held = %d; want 0", got)
	}
}

func TestCodeGate_FinishesALookupAfterAHangUp(t *testing.T) {
	t.Parallel()
	g := newCodeGate(1)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	err := g.run(ctx, func(lctx context.Context) error {
		cancel()
		return lctx.Err()
	})
	if err != nil || len(g.slots) != 0 {
		t.Fatalf("err = %v, places held = %d; want nil, 0", err, len(g.slots))
	}
}

// Not parallel: it replaces the default logger.
func TestCodeGate_LogsAtMostOnceAMinute(t *testing.T) {
	var buf bytes.Buffer
	prev := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(&buf, nil)))
	defer slog.SetDefault(prev)

	synctest.Test(t, func(t *testing.T) {
		g := newCodeGate(1)
		g.lookupTimeout = time.Hour
		release := make(chan struct{})
		var wg sync.WaitGroup
		hold(g, release, &wg)
		synctest.Wait()

		turnAway := func() {
			_ = g.run(context.Background(), func(context.Context) error { return nil })
		}
		lines := func() int { return strings.Count(buf.String(), "lookups are busy") }

		turnAway()
		turnAway()
		if got := lines(); got != 1 {
			t.Errorf("lines = %d; want 1", got)
		}
		time.Sleep(codeBusyLogEvery)
		turnAway()
		if got := lines(); got != 2 {
			t.Errorf("lines a minute later = %d; want 2", got)
		}
		close(release)
		wg.Wait()
	})
}
