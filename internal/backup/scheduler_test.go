package backup

import (
	"context"
	"errors"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"
)

func TestRunnerFiresImmediatelyThenStops(t *testing.T) {
	t.Parallel()
	var calls int32
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		runner(ctx, time.Hour, nil, "test", func(context.Context) (time.Duration, error) {
			atomic.AddInt32(&calls, 1)
			return 0, nil
		})
		close(done)
	}()
	// The immediate fire happens synchronously before the ticker loop; give
	// the goroutine a moment, then cancel so the loop returns.
	deadline := time.After(2 * time.Second)
	for atomic.LoadInt32(&calls) == 0 {
		select {
		case <-deadline:
			t.Fatal("runner did not fire immediately")
		default:
			time.Sleep(time.Millisecond)
		}
	}
	cancel()
	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("runner did not stop on ctx cancel")
	}
	if got := atomic.LoadInt32(&calls); got < 1 {
		t.Fatalf("expected >=1 sweep, got %d", got)
	}
}

func TestRunnerSwallowsSweepError(t *testing.T) {
	t.Parallel()
	// Fake time: Wait returns once the runner is blocked, however slow the
	// machine.
	synctest.Test(t, func(t *testing.T) {
		ctx, cancel := context.WithCancel(context.Background())
		done := make(chan struct{})
		calls := 0
		go func() {
			runner(ctx, time.Hour, nil, "test", func(context.Context) (time.Duration, error) {
				calls++
				return 0, errors.New("boom") // must NOT kill the loop
			})
			close(done)
		}()
		synctest.Wait()
		time.Sleep(time.Hour)
		synctest.Wait()
		if calls != 2 {
			t.Errorf("%d sweeps after an interval, want 2", calls)
		}
		cancel()
		select {
		case <-done:
		case <-time.After(time.Minute):
			t.Fatal("runner did not stop on ctx cancel")
		}
	})
}

// A sweep that was not due says when to come back, and that is when the next
// one runs, not a whole interval later.
func TestRunnerComesBackWhenTheSweepAsks(t *testing.T) {
	t.Parallel()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	again := make(chan struct{})
	calls := 0
	go runner(ctx, time.Hour, nil, "test", func(context.Context) (time.Duration, error) {
		calls++
		if calls == 2 {
			close(again)
		}
		return 10 * time.Millisecond, nil
	})
	select {
	case <-again:
	case <-time.After(5 * time.Second):
		t.Fatal("runner waited for the interval")
	}
}

func TestDueInAfterARestart(t *testing.T) {
	t.Parallel()
	last := time.Date(2026, 6, 7, 12, 0, 0, 0, time.UTC)
	const day = 24 * time.Hour
	cases := []struct {
		age, wait time.Duration
		due       bool
	}{
		{0, day, false},
		// Restarted 17h after a backup: look again at 24h, not at 41h.
		{17 * time.Hour, 7 * time.Hour, false},
		{18 * time.Hour, 0, true},
		{40 * time.Hour, 0, true},
	}
	for _, tc := range cases {
		wait, due := dueIn(last, last.Add(tc.age), day)
		if wait != tc.wait || due != tc.due {
			t.Errorf("age %s: wait %s due %v; want %s %v", tc.age, wait, due, tc.wait, tc.due)
		}
	}
}

func TestStuckAfterOutlastsEveryHold(t *testing.T) {
	t.Parallel()
	bk := NewBackuper(nil, nil, Config{MaxDuration: 2 * time.Hour}, nil)
	if got := bk.StuckAfter(); got <= verifyLimitFactor*2*time.Hour {
		t.Fatalf("StuckAfter = %s, within a restore check's limit", got)
	}
}

func TestAwaitFirstSweep(t *testing.T) {
	t.Parallel()
	// Fake time: Wait returns once AwaitFirstSweep has returned or blocked, so
	// "not yet" means blocked, not merely not scheduled.
	synctest.Test(t, func(t *testing.T) {
		newBk := func(stuck time.Duration) *Backuper {
			bk := NewBackuper(nil, nil, Config{}, nil)
			bk.stuckAfter = stuck
			return bk
		}
		ctx, stop := context.WithCancel(context.Background())
		defer stop()
		await := func(bk *Backuper, ctx context.Context) <-chan bool {
			out := make(chan bool, 1)
			go func() { out <- bk.AwaitFirstSweep(ctx) }()
			return out
		}
		want := func(out <-chan bool, ok bool) {
			t.Helper()
			select {
			case got := <-out:
				if got != ok {
					t.Fatalf("AwaitFirstSweep = %v, want %v", got, ok)
				}
			// Shorter than the hour-long stuckAfter below, so that only the
			// signal it waits for can end that wait in time.
			case <-time.After(time.Minute):
				// synctest panics if a goroutine outlives the test.
				stop()
				<-out
				t.Fatal("AwaitFirstSweep did not return")
			}
		}

		waiting := newBk(time.Hour)
		out := await(waiting, ctx)
		synctest.Wait()
		select {
		case <-out:
			t.Fatal("returned before the first sweep ended")
		default:
		}
		close(waiting.firstSweep)
		want(out, true)

		// A first sweep that never ends does not hold the restore checks for ever.
		want(await(newBk(10*time.Millisecond), ctx), true)

		cancelled, cancel := context.WithCancel(ctx)
		cancel()
		want(await(newBk(time.Hour), cancelled), false)
	})
}

func TestAlertConfigFromEnv(t *testing.T) {
	t.Parallel()
	// Explicit alert tenant wins.
	env := map[string]string{
		"ATLAS_BACKUP_ALERT_TENANT":    "tenant-A",
		"ATLAS_BOOTSTRAP_TENANT":       "tenant-B",
		"ATLAS_BACKUP_ALERT_RECIPIENT": "admin-1",
	}
	tid, rec := AlertConfigFromEnv(func(k string) (string, bool) { v, ok := env[k]; return v, ok })
	if tid != "tenant-A" || rec != "admin-1" {
		t.Fatalf("explicit alert tenant: got %q/%q", tid, rec)
	}

	// Falls back to bootstrap tenant.
	env2 := map[string]string{
		"ATLAS_BOOTSTRAP_TENANT":       "tenant-B",
		"ATLAS_BACKUP_ALERT_RECIPIENT": "admin-2",
	}
	tid, rec = AlertConfigFromEnv(func(k string) (string, bool) { v, ok := env2[k]; return v, ok })
	if tid != "tenant-B" || rec != "admin-2" {
		t.Fatalf("bootstrap fallback: got %q/%q", tid, rec)
	}

	// Unconfigured -> empty (alerter goes log-only).
	tid, rec = AlertConfigFromEnv(func(string) (string, bool) { return "", false })
	if tid != "" || rec != "" {
		t.Fatalf("unconfigured: got %q/%q", tid, rec)
	}
}

func TestNotificationAlerterInertWhenUnconfigured(t *testing.T) {
	t.Parallel()
	// nil pool is safe to pass because the early return fires before any DB
	// access when tenant/recipient are empty.
	alert := NewNotificationAlerter(nil, "", "", nil)
	alert(context.Background(), "backup failed: dump") // must not panic / touch DB
}

func TestIsS3NotFound(t *testing.T) {
	t.Parallel()
	if !isS3NotFound(errors.New("operation error S3: GetObject, NoSuchKey: ...")) {
		t.Error("NoSuchKey should be not-found")
	}
	if !isS3NotFound(errors.New("https response error StatusCode: 404")) {
		t.Error("404 should be not-found")
	}
	if isS3NotFound(nil) {
		t.Error("nil is not not-found")
	}
	if isS3NotFound(errors.New("AccessDenied")) {
		t.Error("AccessDenied is not not-found")
	}
}
