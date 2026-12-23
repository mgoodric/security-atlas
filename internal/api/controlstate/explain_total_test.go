package controlstate

import (
	"context"
	"testing"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/mgoodric/security-atlas/internal/eval"
)

// #3263: explanations share one overall limit, whoever asks.
func TestInFlight_OverallLimit(t *testing.T) {
	t.Parallel()
	for conns, want := range map[int32]int{1: 1, 4: 2, 16: 8} {
		if got := explainTotal(conns); got != want {
			t.Errorf("explainTotal(%d) = %d, want %d", conns, got, want)
		}
	}
	f := inFlight{limit: 2}
	first, ok1 := f.acquire("a")
	_, ok2 := f.acquire("b")
	if !ok1 || !ok2 {
		t.Fatal("the first two must run")
	}
	if _, ok := f.acquire("c"); ok {
		t.Fatal("a third principal ran past the overall limit")
	}
	first()
	if _, ok := f.acquire("c"); !ok {
		t.Fatal("a released slot must be free again, and the refusal must hold none")
	}
}

// One principal cannot hold every slot.
func TestInFlight_OnePrincipalLeavesASlot(t *testing.T) {
	t.Parallel()
	for total, want := range map[int]int{0: 2, 1: 1, 2: 1, 3: 2, 8: 2} {
		f := inFlight{limit: total}
		if got := f.perPrincipal(); got != want {
			t.Errorf("overall %d: per principal %d, want %d", total, got, want)
		}
	}
}

// New takes the overall limit from the engine's pool.
func TestNew_OverallLimitFollowsThePool(t *testing.T) {
	t.Parallel()
	cfg, err := pgxpool.ParseConfig("postgres://u@127.0.0.1:1/db?pool_max_conns=6")
	if err != nil {
		t.Fatal(err)
	}
	pool, err := pgxpool.NewWithConfig(context.Background(), cfg) // connects on first use
	if err != nil {
		t.Fatal(err)
	}
	defer pool.Close()
	h := New(eval.NewEngine(eval.NewStore(pool), nil))
	if h.explaining.limit != 3 {
		t.Fatalf("overall limit = %d, want 3 for a pool of 6", h.explaining.limit)
	}
}
