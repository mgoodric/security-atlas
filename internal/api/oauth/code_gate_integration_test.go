//go:build integration

package oauth_test

import (
	"context"
	"net/http"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/mgoodric/security-atlas/internal/api/oauth"
)

// stallCodeLookups makes every lookup wait until the returned release is
// called. Mint codes first: it stops inserts too.
func stallCodeLookups(t *testing.T, pool *pgxpool.Pool) (release func()) {
	t.Helper()
	tx, err := pool.Begin(context.Background())
	if err != nil {
		t.Fatalf("begin: %v", err)
	}
	release = sync.OnceFunc(func() { _ = tx.Rollback(context.Background()) })
	t.Cleanup(release)
	if _, err := tx.Exec(context.Background(), "LOCK TABLE oauth_auth_codes IN ACCESS EXCLUSIVE MODE"); err != nil {
		t.Fatalf("lock: %v", err)
	}
	return release
}

func waitForGate(t *testing.T, ep *oauth.TokenEndpoint, running int, waiting int64) {
	t.Helper()
	for deadline := time.Now().Add(20 * time.Second); ; time.Sleep(time.Millisecond) {
		r, w := oauth.ExportCodeGateLoad(ep)
		if r == running && w == waiting {
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("gate has %d running, %d waiting; want %d, %d", r, w, running, waiting)
		}
	}
}

// sendJunk redeems n unknown codes at once; each must end up unknown.
func sendJunk(t *testing.T, f codeFixture, wg *sync.WaitGroup, n int) {
	for range n {
		wg.Go(func() {
			if status, _, body := f.redeem(wellFormedCode()); status != http.StatusBadRequest {
				t.Errorf("junk code = %d %s; want 400", status, body)
			}
		})
	}
}

// Every place taken and a queue ahead: a real sign-in waits and gets through.
func TestIntegrationCodeGrant_WaitsBehindJunk(t *testing.T) {
	pool := openTokenIntegrationPool(t)
	f := newCodeFixture(t, pool)
	oauth.ExportSetCodeGate(f.ep, 2, time.Minute, time.Minute)
	code := f.authorize()

	release := stallCodeLookups(t, pool)
	var wg sync.WaitGroup
	sendJunk(t, f, &wg, 20)
	waitForGate(t, f.ep, 2, 18)
	wg.Go(func() {
		if status, _, body := f.redeem(code); status != http.StatusOK {
			t.Errorf("real sign-in = %d %s; want 200", status, body)
		}
	})
	waitForGate(t, f.ep, 2, 19)
	release()
	wg.Wait()
}

// Turned away after the wait: told to try again, and the code still works.
func TestIntegrationCodeGrant_TurnedAwayCodeStaysValid(t *testing.T) {
	pool := openTokenIntegrationPool(t)
	f := newCodeFixture(t, pool)
	oauth.ExportSetCodeGate(f.ep, 2, 50*time.Millisecond, time.Minute)
	code := f.authorize()

	release := stallCodeLookups(t, pool)
	var wg sync.WaitGroup
	sendJunk(t, f, &wg, 2)
	waitForGate(t, f.ep, 2, 0)

	status, retryAfter, body := f.redeem(code)
	if status != http.StatusServiceUnavailable || retryAfter == "" {
		t.Fatalf("over the cap = %d (Retry-After %q) %s; want 503", status, retryAfter, body)
	}
	release()
	wg.Wait()
	if status, _, body := f.redeem(code); status != http.StatusOK {
		t.Fatalf("same code again = %d %s; want 200", status, body)
	}
}

// A lookup stuck in the database gives its place up, and consumes nothing.
func TestIntegrationCodeGrant_BoundsTheLookup(t *testing.T) {
	pool := openTokenIntegrationPool(t)
	f := newCodeFixture(t, pool)
	oauth.ExportSetCodeGate(f.ep, 1, time.Minute, 200*time.Millisecond)
	code := f.authorize()

	release := stallCodeLookups(t, pool)
	for _, c := range []string{wellFormedCode(), code} {
		if status, _, body := f.redeem(c); status != http.StatusServiceUnavailable {
			t.Fatalf("stuck lookup = %d %s; want 503", status, body)
		}
		waitForGate(t, f.ep, 0, 0)
	}
	release()
	// The gate is idle. The last redemption may need a new connection, so it
	// gets all the time it wants.
	oauth.ExportSetCodeGate(f.ep, 1, time.Minute, time.Minute)
	if status, _, body := f.redeem(code); status != http.StatusOK {
		t.Fatalf("same code again = %d %s; want 200", status, body)
	}
}

func TestIntegrationCodeGrant_RedeemsOnce(t *testing.T) {
	f := newCodeFixture(t, openTokenIntegrationPool(t))
	code := f.authorize()

	var mu sync.Mutex
	got := map[int]int{}
	var wg sync.WaitGroup
	for range 20 {
		wg.Go(func() {
			status, _, _ := f.redeem(code)
			mu.Lock()
			defer mu.Unlock()
			got[status]++
		})
	}
	wg.Wait()
	if got[http.StatusOK] != 1 || got[http.StatusBadRequest] != 19 {
		t.Fatalf("statuses = %v; want one 200 and nineteen 400", got)
	}
}
