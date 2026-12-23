package staleness

import (
	"testing"
	"time"
)

// Pure-Go: the digest owed at an instant rolls over at Monday 09:00 UTC and
// stays owed for the seven days after it.
func TestDigestPeriod(t *testing.T) {
	t.Parallel()
	at := func(day, hour, min int) time.Time { return time.Date(2026, 6, day, hour, min, 0, 0, time.UTC) }
	cases := []struct {
		name string
		ts   time.Time
		want string
	}{
		{"monday 08:59 still owes last week", at(1, 8, 59), "digest:2026-W22"},
		{"monday 09:00 rolls over", at(1, 9, 0), "digest:2026-W23"},
		{"monday afternoon after downtime", at(1, 17, 0), "digest:2026-W23"},
		{"thursday", at(4, 3, 0), "digest:2026-W23"},
		{"sunday night", at(7, 23, 59), "digest:2026-W23"},
		{"next monday 08:59", at(8, 8, 59), "digest:2026-W23"},
		{"next monday 09:00", at(8, 9, 0), "digest:2026-W24"},
		{"non-UTC zone", time.Date(2026, 6, 1, 4, 0, 0, 0, time.FixedZone("x", -5*3600)), "digest:2026-W23"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			key, start, end := digestPeriod(tc.ts)
			if key != tc.want {
				t.Errorf("digestPeriod(%v) key = %q, want %q", tc.ts, key, tc.want)
			}
			if start.Weekday() != time.Monday || end.Sub(start) != 7*24*time.Hour {
				t.Errorf("period = %v..%v, want one ISO week", start, end)
			}
			if got := "digest:" + isoWeekKey(start); got != key {
				t.Errorf("period start is in %q, key is %q", got, key)
			}
		})
	}
}
