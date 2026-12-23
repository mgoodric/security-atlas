package oauth

import (
	"strconv"
	"testing"
	"time"
)

func TestDevicePollTracker_PrunesByAge(t *testing.T) {
	t.Parallel()
	start := time.Unix(1_700_000_000, 0)
	p := newDevicePollTracker(nil)
	for i := range 100 {
		p.Allow(strconv.Itoa(i), start)
	}
	p.Allow("later", start.Add(time.Minute))
	if n := len(p.lastPoll); n != 1 {
		t.Errorf("entries = %d; want 1, the rest are past the poll interval", n)
	}
}

func TestDevicePollTracker_CapsEntries(t *testing.T) {
	t.Parallel()
	now := time.Unix(1_700_000_000, 0)
	p := newDevicePollTracker(nil)
	for i := range 10_001 {
		if !p.Allow(strconv.Itoa(i), now) {
			t.Fatalf("first poll %d refused", i)
		}
	}
	if n := len(p.lastPoll); n > 10_000 {
		t.Errorf("entries = %d; want at most 10000", n)
	}
}
