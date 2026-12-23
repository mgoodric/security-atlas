package backup

import (
	"context"
	"errors"
	"log/slog"
	"time"
)

// runner is the shared tick-loop driver mirroring the exception-expiry /
// metrics schedulers: fire immediately on start (so a fresh deploy gets first
// signal without waiting a full interval), then again until ctx is cancelled.
// A sweep that had nothing to do yet says when to come back; otherwise the next
// one is an interval after this one started. A sweep error is
// logged-and-dropped — one failed sweep never kills the loop (the failure is
// recorded in backup_runs + alerted).
func runner(ctx context.Context, interval time.Duration, logger *slog.Logger, name string, sweep func(context.Context) (time.Duration, error)) {
	if logger == nil {
		logger = slog.New(slog.NewTextHandler(discardWriter{}, nil))
	}
	if interval <= 0 {
		interval = DefaultInterval
	}
	logger.Info(name+" scheduler starting", "interval", interval.String())
	for {
		started := time.Now()
		wait, err := sweep(ctx)
		if err != nil && !errors.Is(err, context.Canceled) {
			logger.Error(name+" sweep", "err", err.Error())
		}
		if wait <= 0 {
			wait = interval - time.Since(started)
		}
		timer := time.NewTimer(wait)
		select {
		case <-ctx.Done():
			timer.Stop()
			logger.Info(name + " scheduler stopping")
			return
		case <-timer.C:
		}
	}
}

// RunBackup drives the backup tick-loop until ctx is cancelled.
func (b *Backuper) RunBackup(ctx context.Context, interval time.Duration) {
	if interval <= 0 {
		interval = DefaultInterval
	}
	runner(ctx, interval, b.logger, "backup", func(ctx context.Context) (time.Duration, error) {
		defer b.firstSweepOnce.Do(func() { close(b.firstSweep) })
		res, err := b.BackupIfDue(ctx, interval)
		return res.NextIn, err
	})
}

// AwaitFirstSweep waits for RunBackup's first sweep to end, so the restore
// check does not report a new target as having no backup while its first one is
// being made. It stops waiting after StuckAfter: a first sweep that hangs must
// not keep the checks, which would report it, from ever starting. False means
// ctx ended.
func (b *Backuper) AwaitFirstSweep(ctx context.Context) bool {
	select {
	case <-b.firstSweep:
	case <-time.After(b.StuckAfter()):
	case <-ctx.Done():
		return false
	}
	return true
}

// RunVerify drives the restore-verification tick-loop until ctx is cancelled.
func (v *Verifier) RunVerify(ctx context.Context, interval time.Duration) {
	if interval <= 0 {
		interval = DefaultInterval
	}
	runner(ctx, interval, v.logger, "restore-verify", func(ctx context.Context) (time.Duration, error) {
		res, err := v.VerifyIfDue(ctx, interval)
		return res.NextIn, err
	})
}
