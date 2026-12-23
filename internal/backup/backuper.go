package backup

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"sync"
	"time"

	"github.com/jackc/pgx/v5/pgtype"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/mgoodric/security-atlas/internal/db/dbx"
)

// Backuper produces one backup: dump → hash → write through the Target →
// record a backup_runs status row → rotate old artifacts (D7/D5/D8).
//
// The pool MUST be the BYPASSRLS migrator pool — the dump reads all tenants'
// rows and the backup_runs table is granted to atlas_migrate ONLY (D8).
type Backuper struct {
	pool   *pgxpool.Pool
	target Target
	cfg    Config
	logger *slog.Logger
	now    func() time.Time
	// alert is invoked on a failure so the scheduler can compose with the
	// slice-445 notification/email path (D9). Optional.
	alert func(ctx context.Context, summary string)
	// firstSweep is closed when RunBackup's first sweep has ended.
	firstSweep     chan struct{}
	firstSweepOnce sync.Once
}

// NewBackuper constructs a Backuper.
func NewBackuper(pool *pgxpool.Pool, target Target, cfg Config, logger *slog.Logger) *Backuper {
	if logger == nil {
		logger = slog.New(slog.NewTextHandler(discardWriter{}, nil))
	}
	return &Backuper{pool: pool, target: target, cfg: cfg, logger: logger, now: time.Now, firstSweep: make(chan struct{})}
}

// SetAlertHook registers the failure-alert sink (D9). Wired by the scheduler.
func (b *Backuper) SetAlertHook(fn func(ctx context.Context, summary string)) { b.alert = fn }

// RunResult summarizes one backup for observability + tests.
type RunResult struct {
	RunID   string
	Name    string
	Size    int64
	Hash    string
	Rotated []string
	Outcome string
}

// BackupOnce waits for the backup lock and performs a single backup. It
// records a backup_runs row; on failure it records outcome=failed and fires the
// alert hook.
func (b *Backuper) BackupOnce(ctx context.Context) (RunResult, error) {
	return b.backup(ctx, 0)
}

// BackupIfDue is the scheduled form: it does nothing, with Outcome "skipped",
// when a backup at this target succeeded recently enough for the interval,
// whichever replica made it. So replicas sharing a target make one backup per
// interval between them, and each replica with its own target makes its own.
func (b *Backuper) BackupIfDue(ctx context.Context, interval time.Duration) (RunResult, error) {
	return b.backup(ctx, interval)
}

func (b *Backuper) backup(ctx context.Context, interval time.Duration) (res RunResult, err error) {
	err = withBackupLock(ctx, b.pool, b.logger, func(ctx context.Context, hold *lockHold) error {
		var werr error
		res, werr = b.backupLocked(ctx, hold, interval)
		return werr
	})
	return res, err
}

func (b *Backuper) limit() time.Duration {
	if b.cfg.MaxDuration <= 0 {
		return DefaultMaxDuration
	}
	return b.cfg.MaxDuration
}

func (b *Backuper) backupLocked(ctx context.Context, hold *lockHold, interval time.Duration) (RunResult, error) {
	limit := b.limit()
	tk := b.target.Kind()
	q := dbx.New(b.pool)

	locCtx, locCancel := context.WithTimeout(ctx, limit)
	defer locCancel()
	location, locErr := b.target.Location(locCtx)
	var at *string
	if locErr == nil {
		at = &location
		if interval > 0 {
			recent, err := q.HasSucceededRunSince(ctx, dbx.HasSucceededRunSinceParams{
				Kind: "backup", Location: location, WithinSeconds: dueAfter(interval).Seconds(),
			})
			if err != nil {
				return RunResult{}, fmt.Errorf("backup: look for a recent backup: %w", err)
			}
			if recent {
				b.logger.Info("backup not due: this target has a recent one")
				return RunResult{Outcome: "skipped"}, nil
			}
		}
		b.discardAbandoned(locCtx, location)
	}

	name := uniqueArtifactName(b.now())
	startRow, err := q.StartBackupRun(ctx, dbx.StartBackupRunParams{
		Kind:         "backup",
		TargetKind:   &tk,
		ArtifactName: &name,
		Location:     at,
	})
	if err != nil {
		return RunResult{}, fmt.Errorf("backup: start run: %w", err)
	}
	runID := uuidString(startRow.ID)
	res := RunResult{RunID: runID, Name: name, Outcome: "running"}

	fail := func(reason string, cause error) (RunResult, error) {
		b.logger.Error("backup failed", "run", runID, "reason", reason, "err", errString(cause))
		rctx, done := recordContext(ctx)
		defer done()
		_, _ = q.FinishBackupRunFailed(rctx, dbx.FinishBackupRunFailedParams{
			ID:     startRow.ID,
			Detail: boundDetail(reason),
		})
		res.Outcome = "failed"
		if b.alert != nil {
			actx, adone := alertContext(ctx)
			defer adone()
			b.alert(actx, "backup failed: "+reason)
		}
		return res, fmt.Errorf("backup: %s: %w", reason, cause)
	}
	if locErr != nil {
		return fail("reach the backup target", locErr)
	}

	// The dump streams straight into the target; a dump error reaches Put,
	// which then publishes nothing. The time limit covers Put as well, so an
	// upload that hangs cannot hold the dump's snapshot open.
	dumpCtx, cancel := context.WithTimeout(ctx, limit)
	defer cancel()
	size, hash, err := b.target.Put(dumpCtx, name, func(w io.Writer) error {
		if err := Dump(dumpCtx, b.pool, w); err != nil {
			return err
		}
		return dumpCtx.Err()
	})
	if err != nil {
		// Recorded and alerted on ctx: dumpCtx has expired.
		if ctx.Err() == nil && errors.Is(dumpCtx.Err(), context.DeadlineExceeded) {
			return fail(fmt.Sprintf("exceeded the %s time limit (%s)", limit, envMaxDuration), err)
		}
		return fail("dump and write artifact", err)
	}
	res.Size, res.Hash = size, hash

	// Without the lock another replica may already have treated this run as
	// abandoned and deleted its artifact.
	if err := hold.check(); err != nil {
		dctx, done := recordContext(ctx)
		defer done()
		_ = b.target.Delete(dctx, name)
		return fail("lost the backup lock", err)
	}

	warning := ""
	if et, ok := b.target.(ephemeralTarget); ok {
		if warning = et.EphemeralWarning(); warning != "" {
			b.logger.Warn("backup will not outlive this container", "name", name, "warning", warning)
			warning += "; "
		}
	}
	// Recorded before rotating: a replica that stops during rotation must not
	// have deleted the last recorded backup while this one is unrecorded.
	record := func(detail string) error {
		rctx, done := recordContext(ctx)
		defer done()
		_, err := q.FinishBackupRunSucceeded(rctx, dbx.FinishBackupRunSucceededParams{
			ID:           startRow.ID,
			ArtifactName: &name,
			SizeBytes:    res.Size,
			ContentHash:  hash,
			Detail:       boundDetail(warning + detail),
		})
		return err
	}
	if err := record("rotation unfinished"); err != nil {
		return RunResult{}, fmt.Errorf("backup: finish run: %w", err)
	}
	res.Outcome = "succeeded"

	res.Rotated = b.rotate(ctx, hold, name, limit)
	if err := record(fmt.Sprintf("rotated %d", len(res.Rotated))); err != nil {
		b.logger.Warn("backup rotation count not recorded", "run", runID, "err", errString(err))
	}
	b.logger.Info("backup succeeded", "run", runID, "name", name, "size", res.Size, "rotated", len(res.Rotated))
	return res, nil
}

// rotate applies the retention window (P0-510-3) and returns what it deleted.
// A rotation error does NOT fail the backup — the artifact is already durably
// written; it is logged, so a transient delete error never loses a good backup.
func (b *Backuper) rotate(ctx context.Context, hold *lockHold, newest string, limit time.Duration) []string {
	ctx, cancel := context.WithTimeout(ctx, limit)
	defer cancel()
	objs, err := b.target.List(ctx)
	if err != nil {
		b.logger.Warn("backup rotation list", "err", errString(err))
		return nil
	}
	var rotated []string
	for _, dead := range SelectForDeletion(objs, b.cfg.KeepDaily, b.cfg.KeepWeekly) {
		if dead == newest {
			continue
		}
		if err := hold.check(); err != nil {
			b.logger.Warn("backup rotation stopped", "err", errString(err))
			break
		}
		if err := b.target.Delete(ctx, dead); err != nil {
			b.logger.Warn("backup rotation delete", "name", dead, "err", errString(err))
			continue
		}
		rotated = append(rotated, dead)
	}
	return rotated
}

// discardAbandoned clears runs left "running" by a replica that stopped during
// a backup: their artifacts were never recorded as good, so they are deleted
// and the runs marked failed. The caller holds the backup lock, so no such run
// is still being made. A run whose artifact cannot be deleted is left for the
// next attempt.
func (b *Backuper) discardAbandoned(ctx context.Context, location string) {
	q := dbx.New(b.pool)
	rows, err := q.ListRunningBackupsAt(ctx, location)
	if err != nil {
		b.logger.Warn("backup: list abandoned runs", "err", errString(err))
		return
	}
	for _, row := range rows {
		if row.ArtifactName != nil {
			if err := b.target.Delete(ctx, *row.ArtifactName); err != nil {
				b.logger.Warn("backup: delete abandoned artifact", "name", *row.ArtifactName, "err", errString(err))
				continue
			}
		}
		if _, err := q.FinishBackupRunFailed(ctx, dbx.FinishBackupRunFailedParams{
			ID:     row.ID,
			Detail: "abandoned: the replica stopped during this backup",
		}); err != nil {
			b.logger.Warn("backup: mark abandoned run failed", "err", errString(err))
		}
	}
}

// recordContext is for writing what happened to a run, which must still be
// possible once the run's own context is cancelled.
func recordContext(ctx context.Context) (context.Context, context.CancelFunc) {
	return context.WithTimeout(context.WithoutCancel(ctx), 30*time.Second)
}

func uuidString(u pgtype.UUID) string {
	if !u.Valid {
		return ""
	}
	return fmtUUID(u.Bytes)
}
