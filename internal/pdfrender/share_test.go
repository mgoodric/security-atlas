package pdfrender

// #3271 — fair shares of the render queue. Each test runs in a synctest
// bubble: synctest.Wait returns once every goroutine is blocked, and time only
// moves when all of them are, so nothing here depends on real time.

import (
	"context"
	"errors"
	"testing"
	"testing/synctest"
	"time"

	"github.com/mgoodric/security-atlas/internal/api/authctx"
	"github.com/mgoodric/security-atlas/internal/api/credstore"
	"github.com/mgoodric/security-atlas/internal/tenancy"
)

func as(t *testing.T, tenant, person string) context.Context {
	t.Helper()
	ctx, err := tenancy.WithTenant(context.Background(), tenant)
	if err != nil {
		t.Fatalf("WithTenant: %v", err)
	}
	return authctx.WithCredential(ctx, credstore.Credential{UserID: person})
}

const (
	tenantA = "11111111-1111-4111-8111-111111111111"
	tenantB = "22222222-2222-4222-8222-222222222222"
)

// export is one render that stays in chrome until finish is closed.
type export struct {
	started bool
	err     error // set once Do returns
	done    bool
	finish  chan struct{}
}

// start requests an export and returns once it is running, queued or refused.
func start(ctx context.Context, l *Limiter) *export {
	e := &export{finish: make(chan struct{})}
	go func() {
		_, e.err = l.Do(ctx, func(context.Context) ([]byte, error) {
			e.started = true
			<-e.finish
			return []byte("%PDF-"), nil
		})
		e.done = true
	}()
	synctest.Wait()
	return e
}

func (e *export) end() {
	close(e.finish)
	synctest.Wait()
}

func running(t *testing.T, name string, e *export) {
	t.Helper()
	if !e.started || e.done {
		t.Fatalf("%s: not running (started=%v done=%v err=%v)", name, e.started, e.done, e.err)
	}
}

func queued(t *testing.T, name string, e *export) {
	t.Helper()
	if e.started || e.done {
		t.Fatalf("%s: not queued (started=%v done=%v err=%v)", name, e.started, e.done, e.err)
	}
}

func refused(t *testing.T, name string, e *export) {
	t.Helper()
	if e.started || !e.done || !errors.Is(e.err, ErrQueueSaturated) {
		t.Fatalf("%s: not refused (started=%v done=%v err=%v)", name, e.started, e.done, e.err)
	}
}

// drain finishes every export and checks the limiter is left empty.
func drain(t *testing.T, l *Limiter, exports ...*export) {
	t.Helper()
	for _, e := range exports {
		close(e.finish)
	}
	synctest.Wait()
	if l.running != 0 || len(l.waiting) != 0 || len(l.tenants) != 0 || len(l.persons) != 0 {
		t.Fatalf("limiter not empty: running=%d waiting=%d tenants=%d persons=%d",
			l.running, len(l.waiting), len(l.tenants), len(l.persons))
	}
}

// Two people in one tenant. The default tenant share would hold both to one
// slot between them, so it is raised to show the per-person share on its own.
func TestShares_TwoPeople(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		l := NewWithShares(2, time.Minute, time.Hour,
			Shares{SlotsPerPerson: 1, SlotsPerTenant: 2, QueuePerPerson: 2, QueuePerTenant: 4})
		alice, bob := as(t, tenantA, "alice"), as(t, tenantA, "bob")

		a1 := start(alice, l)
		a2 := start(alice, l)
		a3 := start(alice, l)
		a4 := start(alice, l)
		running(t, "alice 1", a1)
		queued(t, "alice 2", a2)
		queued(t, "alice 3", a3)
		refused(t, "alice over her queue share", a4)

		b1 := start(bob, l)
		running(t, "bob, with a slot alice cannot take", b1)

		drain(t, l, a1, a2, a3, b1)
	})
}

// Two people and one slot at a time for their tenant (the default): the freed
// slot goes to the one served longest ago, not to the longer queue.
func TestShares_FreedSlotGoesToWhoWaitedTheirTurn(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		l := New(2, time.Minute, time.Hour)
		alice, bob := as(t, tenantA, "alice"), as(t, tenantA, "bob")

		a1 := start(alice, l)
		a2 := start(alice, l)
		b1 := start(bob, l)
		running(t, "alice 1", a1)
		queued(t, "alice 2", a2)
		queued(t, "bob", b1)

		a1.end()
		running(t, "bob, ahead of alice's earlier export", b1)
		queued(t, "alice 2", a2)

		b1.end()
		running(t, "alice 2", a2)
		drain(t, l, a2)
	})
}

// Two tenants: several people in one cannot take the slot the other needs.
func TestShares_TwoTenants(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		l := New(2, time.Minute, time.Hour)

		var flood []*export
		for _, person := range []string{"p1", "p2", "p3", "p4", "p5"} {
			flood = append(flood, start(as(t, tenantA, person), l))
		}
		running(t, "tenant A, first", flood[0])
		for _, e := range flood[1:] {
			queued(t, "tenant A, within its queue share", e)
		}
		over := start(as(t, tenantA, "p6"), l)
		refused(t, "tenant A over its queue share", over)

		b := start(as(t, tenantB, "carol"), l)
		running(t, "tenant B, while tenant A's first render is still going", b)

		drain(t, l, append(flood, b)...)
	})
}

// With more tenants than slots, a tenant's backlog does not go ahead of a
// tenant that has not been served.
func TestShares_TenantsTakeTurns(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		l := New(1, time.Minute, time.Hour)
		a1 := start(as(t, tenantA, "alice"), l)
		a2 := start(as(t, tenantA, "alice"), l)
		b1 := start(as(t, tenantB, "carol"), l)

		a1.end()
		running(t, "tenant B", b1)
		queued(t, "tenant A backlog", a2)
		drain(t, l, a2, b1)
	})
}

// A queued render that times out or is abandoned gives up its place, and its
// share of the queue with it.
func TestShares_LeavingTheQueue(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		l := New(1, time.Hour, time.Minute)
		alice := as(t, tenantA, "alice")
		a1 := start(alice, l)

		timedOut := start(alice, l)
		time.Sleep(time.Minute) // fake clock
		synctest.Wait()
		refused(t, "after the queue wait", timedOut)

		ctx, cancel := context.WithCancel(alice)
		gone := start(ctx, l)
		cancel()
		synctest.Wait()
		if !errors.Is(gone.err, context.Canceled) {
			t.Fatalf("abandoned: err = %v, want context.Canceled", gone.err)
		}

		a2 := start(alice, l)
		a3 := start(alice, l)
		queued(t, "alice's queue share is free again", a2)
		queued(t, "alice's queue share is free again", a3)
		drain(t, l, a1, a2, a3)
	})
}

// A request with no identity counts against a shared bucket.
func TestShares_NoIdentityIsStillBounded(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		l := New(2, time.Minute, time.Hour)
		first := start(context.Background(), l)
		second := start(context.Background(), l)
		running(t, "first", first)
		queued(t, "second", second)
		drain(t, l, first, second)
	})
}

func TestShares_Defaults(t *testing.T) {
	t.Parallel()
	for slots, want := range map[int]int{1: 1, 2: 1, 8: 7} {
		got := DefaultShares(slots)
		if got.SlotsPerPerson != want || got.SlotsPerTenant != want {
			t.Errorf("DefaultShares(%d) slots = %d/%d, want %d", slots, got.SlotsPerPerson, got.SlotsPerTenant, want)
		}
	}
	got := Shares{SlotsPerPerson: 9, SlotsPerTenant: 0, QueuePerPerson: -1}.clamp(2)
	if want := (Shares{SlotsPerPerson: 2, SlotsPerTenant: 1}); got != want {
		t.Errorf("clamp = %+v, want %+v", got, want)
	}
}

func TestShares_Env(t *testing.T) {
	// Not parallel: mutates process env.
	t.Setenv(envMaxPerPerson, "3")
	t.Setenv(envMaxPerTenant, "4")
	t.Setenv(envQueuePerPerson, "0")
	t.Setenv(envQueuePerTenant, "9")
	want := Shares{SlotsPerPerson: 3, SlotsPerTenant: 4, QueuePerPerson: 0, QueuePerTenant: 9}
	if got := envSharesValue(5); got != want {
		t.Errorf("envSharesValue = %+v, want %+v", got, want)
	}
	for _, name := range []string{envMaxPerPerson, envMaxPerTenant} {
		t.Setenv(name, "0")
	}
	for _, name := range []string{envQueuePerPerson, envQueuePerTenant} {
		t.Setenv(name, "-1")
	}
	if got := envSharesValue(2); got != DefaultShares(2) {
		t.Errorf("invalid values: %+v, want the defaults %+v", got, DefaultShares(2))
	}
}
