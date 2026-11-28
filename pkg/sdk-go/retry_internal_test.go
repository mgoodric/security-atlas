package sdk

// Pure-Go tests for the retry policy helpers (AGENTS.md "Pure-Go pre-DB
// unit convention"): the RetryConfig clamps, the backoff schedule and its
// MaxDelay cap, the retryable-status classification, and the option wiring.
// No network and no sleeps.

import (
	"errors"
	"fmt"
	"math"
	"testing"
	"time"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

func TestNormalizeRetryConfigClamps(t *testing.T) {
	t.Parallel()

	cases := []struct {
		name string
		in   RetryConfig
		want RetryConfig
	}{
		{
			name: "zero attempts becomes one",
			in:   RetryConfig{MaxAttempts: 0},
			want: RetryConfig{MaxAttempts: 1},
		},
		{
			name: "negative attempts becomes one",
			in:   RetryConfig{MaxAttempts: -3},
			want: RetryConfig{MaxAttempts: 1},
		},
		{
			name: "negative delays become zero",
			in:   RetryConfig{MaxAttempts: 2, BaseDelay: -time.Second, MaxDelay: -time.Second},
			want: RetryConfig{MaxAttempts: 2},
		},
		{
			name: "base above max is lowered to max",
			in:   RetryConfig{MaxAttempts: 2, BaseDelay: 10 * time.Second, MaxDelay: 3 * time.Second},
			want: RetryConfig{MaxAttempts: 2, BaseDelay: 3 * time.Second, MaxDelay: 3 * time.Second},
		},
		{
			name: "base above uncapped max is kept",
			in:   RetryConfig{MaxAttempts: 2, BaseDelay: 10 * time.Second},
			want: RetryConfig{MaxAttempts: 2, BaseDelay: 10 * time.Second},
		},
		{
			name: "negative jitter becomes zero",
			in:   RetryConfig{MaxAttempts: 2, Jitter: -0.5},
			want: RetryConfig{MaxAttempts: 2},
		},
		{
			name: "jitter above one becomes one",
			in:   RetryConfig{MaxAttempts: 2, Jitter: 7},
			want: RetryConfig{MaxAttempts: 2, Jitter: 1},
		},
		{
			name: "huge delays are saturated at maxBackoff",
			in:   RetryConfig{MaxAttempts: 2, BaseDelay: math.MaxInt64, MaxDelay: math.MaxInt64},
			want: RetryConfig{MaxAttempts: 2, BaseDelay: maxBackoff, MaxDelay: maxBackoff},
		},
		{
			name: "huge base with no cap is saturated at maxBackoff",
			in:   RetryConfig{MaxAttempts: 2, BaseDelay: math.MaxInt64, Jitter: 1},
			want: RetryConfig{MaxAttempts: 2, BaseDelay: maxBackoff, Jitter: 1},
		},
		{
			name: "NaN jitter becomes zero",
			in:   RetryConfig{MaxAttempts: 2, Jitter: math.NaN()},
			want: RetryConfig{MaxAttempts: 2},
		},
		{
			name: "default is unchanged",
			in:   DefaultRetryConfig,
			want: DefaultRetryConfig,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			if got := normalizeRetryConfig(tc.in); got != tc.want {
				t.Fatalf("normalizeRetryConfig(%+v) = %+v; want %+v", tc.in, got, tc.want)
			}
		})
	}
}

func TestRetryDelayScheduleWithoutJitter(t *testing.T) {
	t.Parallel()

	c := RetryConfig{MaxAttempts: 7, BaseDelay: time.Second, MaxDelay: 8 * time.Second}
	want := []time.Duration{time.Second, 2 * time.Second, 4 * time.Second, 8 * time.Second, 8 * time.Second, 8 * time.Second}
	for i, w := range want {
		if got := c.delay(i + 1); got != w {
			t.Fatalf("delay(%d) = %v; want %v", i+1, got, w)
		}
	}
}

func TestRetryDelayUncappedKeepsDoubling(t *testing.T) {
	t.Parallel()

	c := RetryConfig{BaseDelay: time.Second}
	if got, want := c.delay(6), 32*time.Second; got != want {
		t.Fatalf("delay(6) = %v; want %v", got, want)
	}
}

func TestRetryDelayUncappedDoesNotOverflow(t *testing.T) {
	t.Parallel()

	c := RetryConfig{BaseDelay: time.Second, Jitter: 1}
	for _, n := range []int{64, 1000} {
		if got := c.delay(n); got < 0 {
			t.Fatalf("delay(%d) = %v; overflowed negative", n, got)
		}
	}
	if got := (RetryConfig{BaseDelay: time.Second}).delay(1000); got > math.MaxInt64/2 || got <= 0 {
		t.Fatalf("delay(1000) = %v; want a positive value at most MaxInt64/2", got)
	}
}

// TestRetryDelayExtremeConfigsStayBounded covers #3116: a BaseDelay or
// MaxDelay near MaxInt64 with full jitter used to panic in rand.Int64N
// (2*spread+1 overflowed) or wrap d+jitter negative past the cap.
func TestRetryDelayExtremeConfigsStayBounded(t *testing.T) {
	t.Parallel()

	raw := []RetryConfig{
		{BaseDelay: math.MaxInt64, Jitter: 1},
		{BaseDelay: math.MaxInt64, MaxDelay: math.MaxInt64, Jitter: 1},
		{BaseDelay: math.MaxInt64 / 2, MaxDelay: math.MaxInt64 / 2, Jitter: 1},
		{BaseDelay: 1 << 62, Jitter: 1},
		{BaseDelay: time.Second, MaxDelay: math.MaxInt64, Jitter: 1},
	}
	for _, in := range raw {
		for _, c := range []RetryConfig{in, normalizeRetryConfig(in)} {
			upper := 2 * maxBackoff
			if c.MaxDelay > 0 {
				upper = c.MaxDelay
			}
			for _, n := range []int{1, 2, 3, 64, 1000} {
				for range 50 {
					got := c.delay(n)
					if got < 0 || got > upper {
						t.Fatalf("%+v.delay(%d) = %v; want within [0, %v]", c, n, got, upper)
					}
				}
			}
		}
	}
}

func TestRetryDelayJitterStaysInBand(t *testing.T) {
	t.Parallel()

	// Uncapped: 4s +/- 20% is [3.2s, 4.8s].
	c := RetryConfig{BaseDelay: time.Second, Jitter: 0.2}
	for range 200 {
		got := c.delay(3)
		if got < 3200*time.Millisecond || got > 4800*time.Millisecond {
			t.Fatalf("delay(3) = %v; want within [3.2s, 4.8s]", got)
		}
	}
}

func TestRetryDelayMaxDelayCapsJitter(t *testing.T) {
	t.Parallel()

	// The default schedule's fourth retry is 8s +/- 20%; the upper half of
	// the band must be capped back to MaxDelay.
	for range 200 {
		got := DefaultRetryConfig.delay(4)
		if got > DefaultRetryConfig.MaxDelay {
			t.Fatalf("delay(4) = %v; exceeds MaxDelay %v", got, DefaultRetryConfig.MaxDelay)
		}
		if got < 6400*time.Millisecond {
			t.Fatalf("delay(4) = %v; below the 20%% jitter floor 6.4s", got)
		}
	}
}

func TestRetryDelayZeroBase(t *testing.T) {
	t.Parallel()

	c := RetryConfig{Jitter: 1}
	if got := c.delay(3); got != 0 {
		t.Fatalf("delay(3) with zero BaseDelay = %v; want 0", got)
	}
}

// TestRetryFromOptionsNormalizesMutatedDefault covers #3116: reassigning
// the exported DefaultRetryConfig must not get around the clamps. Not
// parallel: it mutates package state, and parallel tests only resume after
// every sequential top-level test has returned.
func TestRetryFromOptionsNormalizesMutatedDefault(t *testing.T) {
	saved := DefaultRetryConfig
	t.Cleanup(func() { DefaultRetryConfig = saved })

	DefaultRetryConfig = RetryConfig{MaxAttempts: -1, BaseDelay: math.MaxInt64, MaxDelay: -time.Second, Jitter: 9}
	want := RetryConfig{MaxAttempts: 1, BaseDelay: maxBackoff, Jitter: 1}
	if got := retryFromOptions(nil); got != want {
		t.Fatalf("retryFromOptions(nil) = %+v; want normalized %+v", got, want)
	}
	if got := NewClientFromConn(nil, "bearer").retry; got != want {
		t.Fatalf("NewClientFromConn retry = %+v; want normalized %+v", got, want)
	}
}

func TestIsRetryable(t *testing.T) {
	t.Parallel()

	retryable := map[codes.Code]bool{
		codes.Unavailable:      true,
		codes.DeadlineExceeded: true,
	}
	for c := codes.OK; c <= codes.Unauthenticated; c++ {
		err := fmt.Errorf("wrapped: %w", status.Error(c, "x"))
		if got := isRetryable(err); got != retryable[c] {
			t.Errorf("isRetryable(%v) = %v; want %v", c, got, retryable[c])
		}
	}
	if isRetryable(errors.New("not a status")) {
		t.Errorf("isRetryable(plain error) = true; want false")
	}
}

func TestRetryOptionWiring(t *testing.T) {
	t.Parallel()

	c, err := NewClient("127.0.0.1:1", "bearer", WithInsecure())
	if err != nil {
		t.Fatalf("NewClient: %v", err)
	}
	t.Cleanup(func() { _ = c.Close() })
	if c.retry != DefaultRetryConfig {
		t.Fatalf("NewClient retry = %+v; want DefaultRetryConfig %+v", c.retry, DefaultRetryConfig)
	}

	custom, err := NewClient("127.0.0.1:1", "bearer", WithInsecure(), WithRetryConfig(RetryConfig{MaxAttempts: 0, Jitter: 2}))
	if err != nil {
		t.Fatalf("NewClient: %v", err)
	}
	t.Cleanup(func() { _ = custom.Close() })
	if want := (RetryConfig{MaxAttempts: 1, Jitter: 1}); custom.retry != want {
		t.Fatalf("NewClient WithRetryConfig retry = %+v; want normalized %+v", custom.retry, want)
	}

	if got := NewClientFromConn(c.conn, "bearer").retry; got != DefaultRetryConfig {
		t.Fatalf("NewClientFromConn retry = %+v; want DefaultRetryConfig", got)
	}
}
