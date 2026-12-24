package eval_test

import (
	"testing"
	"time"

	"github.com/mgoodric/security-atlas/internal/eval"
)

func TestRecomputeIntervalFromEnv(t *testing.T) {
	for _, c := range []struct {
		raw  string
		want time.Duration
		bad  bool
	}{
		{"", eval.DefaultRecomputeInterval, false},
		{"5m", 5 * time.Minute, false},
		{"0s", eval.DefaultRecomputeInterval, true},
		{"-1h", eval.DefaultRecomputeInterval, true},
		{"daily", eval.DefaultRecomputeInterval, true},
	} {
		t.Setenv("ATLAS_EVAL_RECOMPUTE_INTERVAL", c.raw)
		got, err := eval.RecomputeIntervalFromEnv()
		if got != c.want || (err != nil) != c.bad {
			t.Errorf("%q: %s, %v; want %s", c.raw, got, err, c.want)
		}
	}
}
