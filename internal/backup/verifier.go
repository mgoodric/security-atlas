package backup

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/mgoodric/security-atlas/internal/db/dbx"
)

// Verifier restores the latest backup into an EPHEMERAL throwaway database,
// recomputes + checks the artifact's sha256 BEFORE replay (AC-5 / D7), runs a
// smoke check, then DROPs the ephemeral database — even on failure (P0-510-2 /
// D6: no standing second copy). It records a backup_runs (kind=verify) row.
//
// migratorDSN MUST be the BYPASSRLS migrator DSN; the role needs CREATEDB.
// maintenanceDB is the cluster database the verifier connects to in order to
// CREATE/DROP the ephemeral DB (it cannot do that from within the DB being
// created).
type Verifier struct {
	pool          *pgxpool.Pool
	target        Target
	migratorDSN   string
	maintenanceDB string
	logger        *slog.Logger
	now           func() time.Time
	alert         func(ctx context.Context, summary string)
	// limit bounds one restore check, which holds the backup lock.
	limit time.Duration
	// stuckAfter is as on Backuper. Zero derives it from limit.
	stuckAfter time.Duration
	// waitClock times the wait for the lock. Nil is time.Now.
	waitClock func() time.Time
}

// NewVerifier constructs a Verifier.
func NewVerifier(pool *pgxpool.Pool, target Target, migratorDSN, maintenanceDB string, logger *slog.Logger) *Verifier {
	if logger == nil {
		logger = slog.New(slog.NewTextHandler(discardWriter{}, nil))
	}
	if maintenanceDB == "" {
		maintenanceDB = DefaultMaintenanceDB
	}
	return &Verifier{
		pool:          pool,
		target:        target,
		migratorDSN:   migratorDSN,
		maintenanceDB: maintenanceDB,
		logger:        logger,
		now:           time.Now,
		limit:         verifyLimitFactor * DefaultMaxDuration,
	}
}

// verifyLimitFactor is how many times longer than a backup a restore check may
// take: it replays every row and reads the artifact twice.
const verifyLimitFactor = 4

// SetBackupLimit derives the restore check's time limit from the limit on one
// backup (Config.MaxDuration). Zero keeps the default.
func (v *Verifier) SetBackupLimit(backup time.Duration) {
	if backup > 0 {
		v.limit = verifyLimitFactor * backup
	}
}

// SetAlertHook registers the failure-alert sink (D9).
func (v *Verifier) SetAlertHook(fn func(ctx context.Context, summary string)) { v.alert = fn }

// VerifyResult summarizes one verification for observability + tests.
type VerifyResult struct {
	RunID   string
	Name    string
	Tables  int
	Outcome string
	// NextIn, on a check that was not due, is when to look again.
	NextIn time.Duration
}

// VerifyOnce waits for the backup lock, then restores + smoke-checks the
// latest successful backup at this replica's target. It records a backup_runs
// (verify) row; on failure records outcome=failed and fires the alert hook.
//
// Outcome is "skipped", with no row and no alert, when the only successful
// backups are at other targets: they belong to other replicas.
func (v *Verifier) VerifyOnce(ctx context.Context) (VerifyResult, error) {
	return v.verify(ctx, 0)
}

// VerifyIfDue is the scheduled form: it also does nothing when this target was
// verified recently enough for the interval.
func (v *Verifier) VerifyIfDue(ctx context.Context, interval time.Duration) (VerifyResult, error) {
	return v.verify(ctx, interval)
}

func (v *Verifier) verify(ctx context.Context, interval time.Duration) (res VerifyResult, err error) {
	waiter := lockWaiter{after: v.stuckAfter, every: reportEvery(interval), report: v.reportStuck, now: v.waitClock}
	if waiter.after <= 0 {
		waiter.after = stuckAfter(v.limit)
	}
	err = withBackupLock(ctx, v.pool, v.logger, waiter, func(ctx context.Context, _ *lockHold) error {
		var werr error
		res, werr = v.verifyLocked(ctx, interval)
		return werr
	})
	return res, err
}

// reportStuck is Backuper.reportStuck for a restore check.
func (v *Verifier) reportStuck(ctx context.Context, summary string) {
	recordStuck(ctx, v.pool, v.logger, dbx.StartBackupRunParams{Kind: "verify"}, summary)
	if v.alert != nil {
		v.alert(ctx, "restore-verification failed: "+summary)
	}
}

func (v *Verifier) verifyLocked(parent context.Context, interval time.Duration) (VerifyResult, error) {
	ctx, cancel := context.WithTimeout(parent, v.limit)
	defer cancel()
	q := dbx.New(v.pool)

	var latest dbx.BackupRun
	var at *string
	location, lookupErr := v.target.Location(ctx)
	lookupReason := "reach the backup target"
	if lookupErr == nil {
		at = &location
		if interval > 0 {
			wait, due, err := nextDue(parent, q, "verify", location, interval)
			if err != nil {
				return VerifyResult{}, fmt.Errorf("verify: look for a recent check: %w", err)
			}
			if !due {
				v.logger.Info("restore-verification not due: this target was checked recently", "next_in", wait.Round(time.Second).String())
				return VerifyResult{Outcome: "skipped", NextIn: wait}, nil
			}
		}
		latest, lookupErr = q.LatestSucceededBackupAt(parent, location)
		lookupReason = "lookup latest backup"
		if errors.Is(lookupErr, pgx.ErrNoRows) {
			lookupReason = "no backup to verify"
			switch _, err := q.LatestSucceededBackup(parent); {
			case err == nil:
				v.logger.Warn("restore-verification skipped: no successful backup at this target yet", "location", location)
				return VerifyResult{Outcome: "skipped"}, nil
			case !errors.Is(err, pgx.ErrNoRows):
				lookupReason, lookupErr = "lookup latest backup", err
			}
		}
	}

	startRow, err := q.StartBackupRun(parent, dbx.StartBackupRunParams{Kind: "verify", Location: at})
	if err != nil {
		return VerifyResult{}, fmt.Errorf("verify: start run: %w", err)
	}
	runID := uuidString(startRow.ID)
	res := VerifyResult{RunID: runID, Outcome: "running"}

	fail := func(reason string, cause error) (VerifyResult, error) {
		if parent.Err() == nil && errors.Is(ctx.Err(), context.DeadlineExceeded) {
			reason = fmt.Sprintf("exceeded the %s time limit (%d times %s)", v.limit, verifyLimitFactor, envMaxDuration)
		}
		v.logger.Error("restore-verification failed", "run", runID, "reason", reason, "err", errString(cause))
		rctx, done := recordContext(parent)
		defer done()
		_, _ = q.FinishBackupRunFailed(rctx, dbx.FinishBackupRunFailedParams{
			ID:     startRow.ID,
			Detail: boundDetail(reason),
		})
		res.Outcome = "failed"
		if v.alert != nil {
			actx, adone := alertContext(parent)
			defer adone()
			v.alert(actx, "restore-verification failed: "+reason)
		}
		return res, fmt.Errorf("verify: %s: %w", reason, cause)
	}

	if errors.Is(lookupErr, pgx.ErrNoRows) {
		return fail(lookupReason, errors.New("no successful backup exists"))
	}
	if lookupErr != nil {
		return fail(lookupReason, lookupErr)
	}
	if latest.ArtifactName == nil {
		return fail("latest backup has no artifact", errors.New("nil artifact name"))
	}
	name := *latest.ArtifactName
	res.Name = name

	// Verify the artifact's sha256 BEFORE replay (AC-5 / D7). The artifact is
	// streamed twice, once to hash and once to replay, so it is never held in
	// memory.
	size, got, err := v.hashArtifact(ctx, name)
	if err != nil {
		return fail("fetch artifact", err)
	}
	if got != latest.ContentHash {
		return fail("hash mismatch", fmt.Errorf("recorded=%s computed=%s", latest.ContentHash, got))
	}

	// Restore into an ephemeral DB, smoke-check, then DROP — even on failure.
	tables, err := v.restoreAndSmoke(ctx, name, latest.ContentHash)
	if err != nil {
		reason := "restore+smoke"
		var denied *noCreateDBError
		if errors.As(err, &denied) {
			reason += ": " + denied.Error()
		}
		return fail(reason, err)
	}
	res.Tables = tables

	rctx, done := recordContext(parent)
	defer done()
	if _, err := q.FinishBackupRunSucceeded(rctx, dbx.FinishBackupRunSucceededParams{
		ID:           startRow.ID,
		ArtifactName: &name,
		SizeBytes:    size,
		ContentHash:  latest.ContentHash,
		Detail:       boundDetail(fmt.Sprintf("smoke ok: %d tables", tables)),
	}); err != nil {
		return VerifyResult{}, fmt.Errorf("verify: finish run: %w", err)
	}
	res.Outcome = "succeeded"
	v.logger.Info("restore-verification succeeded", "run", runID, "name", name, "tables", tables)
	return res, nil
}

// hashArtifact streams an artifact and returns its length and sha256.
func (v *Verifier) hashArtifact(ctx context.Context, name string) (int64, string, error) {
	body, err := v.target.Get(ctx, name)
	if err != nil {
		return 0, "", err
	}
	defer func() { _ = body.Close() }()
	h := newHashCounter()
	if _, err := io.Copy(h, body); err != nil {
		return 0, "", fmt.Errorf("backup: read %s: %w", name, err)
	}
	return h.n, h.sum(), nil
}

// restoreAndSmoke creates an ephemeral DB, replays the dump, runs the smoke
// check, and DROPs the DB in a defer (P0-510-2: torn down on every path).
// Returns the number of tables that materialized.
func (v *Verifier) restoreAndSmoke(ctx context.Context, name, wantHash string) (int, error) {
	ephemeralName := fmt.Sprintf("atlas_restore_verify_%d", v.now().UnixNano())

	admin, err := connect(ctx, replaceDBName(v.migratorDSN, v.maintenanceDB))
	if err != nil {
		return 0, fmt.Errorf("connect maintenance db: %w", err)
	}
	defer func() { _ = admin.Close(ctx) }()

	if _, err := admin.Exec(ctx, fmt.Sprintf("CREATE DATABASE %s", quoteIdent(ephemeralName))); err != nil {
		var pgErr *pgconn.PgError
		if errors.As(err, &pgErr) && pgErr.Code == insufficientPrivilege {
			err = &noCreateDBError{role: admin.Config().User, cause: err}
		}
		return 0, fmt.Errorf("create ephemeral db: %w", err)
	}
	// P0-510-2: ALWAYS drop the ephemeral DB, even if the smoke check fails
	// or panics. WITH (FORCE) terminates any lingering connection so the drop
	// never blocks (no standing second copy).
	defer func() {
		dropCtx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer cancel()
		if _, derr := admin.Exec(dropCtx, fmt.Sprintf("DROP DATABASE IF EXISTS %s WITH (FORCE)", quoteIdent(ephemeralName))); derr != nil {
			v.logger.Error("ephemeral db teardown", "db", ephemeralName, "err", errString(derr))
		}
	}()

	eph, err := connect(ctx, replaceDBName(v.migratorDSN, ephemeralName))
	if err != nil {
		return 0, fmt.Errorf("connect ephemeral db: %w", err)
	}
	defer func() { _ = eph.Close(ctx) }()

	// Replay the self-contained dump (schema + data).
	if err := v.replayArtifact(ctx, eph, name, wantHash); err != nil {
		return 0, fmt.Errorf("replay dump: %w", err)
	}

	return smokeCheck(ctx, eph)
}

// insufficientPrivilege is the SQLSTATE of a refused CREATE DATABASE.
const insufficientPrivilege = "42501"

// noCreateDBError is a restore check refused its scratch database. Its text is
// recorded on the run and alerted, so it says how to put it right (#3362).
type noCreateDBError struct {
	role  string
	cause error
}

func (e *noCreateDBError) Error() string {
	return fmt.Sprintf("role %s may not create the scratch database; as a superuser, or an admin role with CREATEDB that may alter %s, run: ALTER ROLE %s CREATEDB;",
		e.role, e.role, quoteIdent(e.role))
}

func (e *noCreateDBError) Unwrap() error { return e.cause }

// replayBatchBytes is how much SQL is gathered before it is sent to the
// server, to save a round trip per row.
const replayBatchBytes = 1 << 20

// replayArtifact streams the artifact into conn inside one transaction. It
// hashes what it replays and commits only if that still matches wantHash, so
// an artifact that changed after the first pass is not accepted.
func (v *Verifier) replayArtifact(ctx context.Context, conn *pgx.Conn, name, wantHash string) error {
	body, err := v.target.Get(ctx, name)
	if err != nil {
		return err
	}
	defer func() { _ = body.Close() }()

	tx, err := conn.Begin(ctx)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback(ctx) }()

	var batch strings.Builder
	flush := func() error {
		if batch.Len() == 0 {
			return nil
		}
		// No arguments, so pgx uses the simple protocol, which accepts
		// several statements in one message.
		_, err := tx.Exec(ctx, batch.String())
		batch.Reset()
		return err
	}

	h := newHashCounter()
	if err := splitSQL(io.TeeReader(body, h), func(stmt []byte) error {
		batch.Write(stmt)
		batch.WriteByte('\n')
		if batch.Len() < replayBatchBytes {
			return nil
		}
		return flush()
	}); err != nil {
		return err
	}
	if err := flush(); err != nil {
		return err
	}
	if got := h.sum(); got != wantHash {
		return fmt.Errorf("hash mismatch during replay: recorded=%s computed=%s", wantHash, got)
	}
	return tx.Commit(ctx)
}

// smokeCheck proves the restore is faithful: at least one table materialized,
// and a sentinel query returns. Returns the table count.
func smokeCheck(ctx context.Context, conn *pgx.Conn) (int, error) {
	var tableCount int
	if err := conn.QueryRow(ctx, `
		SELECT count(*) FROM pg_tables WHERE schemaname = 'public'`).Scan(&tableCount); err != nil {
		return 0, fmt.Errorf("smoke table count: %w", err)
	}
	if tableCount == 0 {
		return 0, errors.New("smoke check: no tables restored")
	}
	// Sentinel query: the controls table is a load-bearing primitive; a
	// restored DB must be able to answer a SELECT against it without error
	// (proving the schema + a representative table round-tripped).
	var sentinel int
	if err := conn.QueryRow(ctx, `SELECT count(*) FROM controls`).Scan(&sentinel); err != nil {
		return 0, fmt.Errorf("smoke sentinel query: %w", err)
	}
	return tableCount, nil
}
