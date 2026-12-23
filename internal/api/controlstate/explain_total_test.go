package controlstate

import "testing"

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
