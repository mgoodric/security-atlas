//go:build integration

package backup_test

import (
	"context"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/aws/aws-sdk-go-v2/service/s3"
	"github.com/aws/smithy-go"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/mgoodric/security-atlas/internal/backup"
	"github.com/mgoodric/security-atlas/internal/db/advisorylock"
	"github.com/mgoodric/security-atlas/internal/dbtest"
)

// --- #3323: two replicas against one database ---

// noon is a fixed time for tests that depend on which backup rotation keeps.
var noon = time.Date(2026, 6, 7, 12, 0, 0, 0, time.UTC)

// replica is one atlas instance's backup half: its own pool and target.
type replica struct {
	pool    *pgxpool.Pool
	target  *gatedTarget
	cfg     backup.Config
	bk      *backup.Backuper
	vf      *backup.Verifier
	waiting chan struct{}
	alerts  []string
}

// gatedTarget lets a test stop a replica inside a call on its target.
type gatedTarget struct {
	*backup.LocalTarget
	onPut    func(ctx context.Context)
	onGet    func(ctx context.Context)
	onDelete func(name string)
	// onLocation, when set, is what the target answers Location with.
	onLocation func(ctx context.Context) error
}

func (h *gatedTarget) Location(ctx context.Context) (string, error) {
	if h.onLocation != nil {
		if err := h.onLocation(ctx); err != nil {
			return "", err
		}
	}
	return h.LocalTarget.Location(ctx)
}

func (h *gatedTarget) Put(ctx context.Context, name string, write func(io.Writer) error) (int64, string, error) {
	if h.onPut != nil {
		h.onPut(ctx)
	}
	return h.LocalTarget.Put(ctx, name, write)
}

func (h *gatedTarget) Get(ctx context.Context, name string) (io.ReadCloser, error) {
	if h.onGet != nil {
		h.onGet(ctx)
	}
	return h.LocalTarget.Get(ctx, name)
}

func (h *gatedTarget) Delete(ctx context.Context, name string) error {
	if h.onDelete != nil {
		h.onDelete(name)
	}
	return h.LocalTarget.Delete(ctx, name)
}

// waitSignal closes ch the first time the replica logs that it is waiting.
type waitSignal struct {
	slog.Handler
	ch   chan struct{}
	once *sync.Once
}

func (w waitSignal) Handle(_ context.Context, r slog.Record) error {
	if strings.Contains(r.Message, "waiting for another replica") {
		w.once.Do(func() { close(w.ch) })
	}
	return nil
}

func newReplica(t *testing.T, dir string) *replica {
	t.Helper()
	dsn := migratorDSN(t)
	pool := dbtest.NewMigratePool(t)
	cleanupBackupRuns(t, pool)
	local, err := backup.NewLocalTarget(dir)
	if err != nil {
		t.Fatalf("NewLocalTarget: %v", err)
	}
	r := &replica{pool: pool, target: &gatedTarget{LocalTarget: local}, waiting: make(chan struct{})}
	r.cfg = backup.Config{TargetKind: "local", Dir: dir, KeepDaily: 7, KeepWeekly: 4}
	logger := slog.New(waitSignal{slog.NewTextHandler(io.Discard, nil), r.waiting, &sync.Once{}})
	r.bk = backup.NewBackuper(pool, r.target, r.cfg, logger)
	r.vf = backup.NewVerifier(pool, r.target, dsn, "postgres", logger)
	// An alert raised on a dead context is one that is never delivered.
	alert := func(ctx context.Context, summary string) {
		if ctx.Err() == nil {
			r.alerts = append(r.alerts, summary)
		}
	}
	r.bk.SetAlertHook(alert)
	r.vf.SetAlertHook(alert)
	return r
}

func (r *replica) backUp(t *testing.T) backup.RunResult {
	t.Helper()
	res, err := r.bk.BackupOnce(context.Background())
	if err != nil {
		t.Fatalf("BackupOnce: %v", err)
	}
	return res
}

func (r *replica) location(t *testing.T) string {
	t.Helper()
	loc, err := r.target.Location(context.Background())
	if err != nil {
		t.Fatalf("Location: %v", err)
	}
	return loc
}

func (r *replica) count(t *testing.T, where string, args ...any) int {
	t.Helper()
	var n int
	if err := r.pool.QueryRow(context.Background(), `SELECT count(*) FROM backup_runs WHERE `+where, args...).Scan(&n); err != nil {
		t.Fatalf("count backup_runs: %v", err)
	}
	return n
}

// await receives from ch, with a bound so a broken lock fails and does not hang.
func await[T any](t *testing.T, ch <-chan T, what string) T {
	t.Helper()
	select {
	case v := <-ch:
		return v
	case <-time.After(60 * time.Second):
		t.Fatalf("timed out waiting for %s", what)
	}
	panic("unreachable")
}

// pauseFirst returns a hook that blocks its first caller until release.
func pauseFirst() (hook func(), reached chan struct{}, release func()) {
	reached = make(chan struct{})
	gate := make(chan struct{})
	var first, open sync.Once
	hook = func() {
		first.Do(func() {
			close(reached)
			<-gate
		})
	}
	return hook, reached, func() { open.Do(func() { close(gate) }) }
}

type backupOutcome struct {
	res backup.RunResult
	err error
}

// workers runs a test's goroutines, so that none outlives it.
type workers struct {
	ctx     context.Context
	running sync.WaitGroup
}

// newWorkers cancels, releases and waits for the goroutines however the test
// ends. Call it after SetLockTimings and newReplica: cleanups run last first,
// and theirs close the pools and put the lock timings back.
func newWorkers(t *testing.T, releases ...func()) *workers {
	ctx, cancel := context.WithCancel(context.Background())
	w := &workers{ctx: ctx}
	t.Cleanup(func() {
		cancel()
		for _, release := range releases {
			release()
		}
		// Not a panic here: testing runs the remaining cleanups as one
		// unwinds, which puts the timings back and closes the pools under the
		// goroutine still running. A panic on another goroutine ends the
		// process first.
		name := t.Name()
		stuck := time.AfterFunc(60*time.Second, func() {
			panic(name + ": goroutines still running 60s after the test ended")
		})
		defer stuck.Stop()
		w.running.Wait()
	})
	return w
}

func (w *workers) goBackup(run func(context.Context) (backup.RunResult, error)) <-chan backupOutcome {
	out := make(chan backupOutcome, 1)
	w.running.Go(func() {
		res, err := run(w.ctx)
		out <- backupOutcome{res, err}
	})
	return out
}

func (w *workers) goErr(run func(context.Context) error) <-chan error {
	out := make(chan error, 1)
	w.running.Go(func() { out <- run(w.ctx) })
	return out
}

func TestReplicasSharingATargetMakeOneBackup(t *testing.T) {
	t.Cleanup(backup.SetLockTimings(20*time.Millisecond, time.Second))
	dir := t.TempDir()
	a, b := newReplica(t, dir), newReplica(t, dir)
	ctx := context.Background()

	hook, inPut, release := pauseFirst()
	w := newWorkers(t, release)
	a.target.onPut = func(context.Context) { hook() }
	aDone := w.goBackup(func(ctx context.Context) (backup.RunResult, error) { return a.bk.BackupIfDue(ctx, time.Hour) })
	await(t, inPut, "A's backup to start")
	bDone := w.goBackup(func(ctx context.Context) (backup.RunResult, error) { return b.bk.BackupIfDue(ctx, time.Hour) })
	await(t, b.waiting, "B to wait for A")
	release()

	got, other := await(t, aDone, "A"), await(t, bDone, "B")
	if got.err != nil || other.err != nil {
		t.Fatalf("A: %v, B: %v", got.err, other.err)
	}
	if got.res.Outcome != "succeeded" || other.res.Outcome != "skipped" {
		t.Fatalf("outcomes = %s, %s; want one backup", got.res.Outcome, other.res.Outcome)
	}
	if a.location(t) != b.location(t) {
		t.Fatalf("one directory has two locations: %s, %s", a.location(t), b.location(t))
	}
	// Either replica can check it, and then neither does so again.
	if res, err := b.vf.VerifyIfDue(ctx, time.Hour); err != nil || res.Name != got.res.Name {
		t.Fatalf("B verify = %+v, %v", res, err)
	}
	if res, err := a.vf.VerifyIfDue(ctx, time.Hour); err != nil || res.Outcome != "skipped" {
		t.Fatalf("A verify = %+v, %v; want skipped", res, err)
	}
}

func TestScheduledBackupRunsAgainOnceTheLastIsOld(t *testing.T) {
	a := newReplica(t, t.TempDir())
	ctx := context.Background()
	a.backUp(t)
	if res, err := a.bk.BackupIfDue(ctx, time.Hour); err != nil || res.Outcome != "skipped" {
		t.Fatalf("right after a backup: %+v, %v", res, err)
	}
	if _, err := a.pool.Exec(ctx, `UPDATE backup_runs SET started_at = now() - interval '46 minutes'`); err != nil {
		t.Fatal(err)
	}
	if res, err := a.bk.BackupIfDue(ctx, time.Hour); err != nil || res.Outcome != "succeeded" {
		t.Fatalf("46 minutes into a 1h interval: %+v, %v", res, err)
	}
}

// The ticket's first case: B's rotation deleted A's backup, the only other one
// that day, while A was about to read it.
func TestRotationWaitsForAnotherReplicasRestoreCheck(t *testing.T) {
	t.Cleanup(backup.SetLockTimings(20*time.Millisecond, time.Second))
	dir := t.TempDir()
	a, b := newReplica(t, dir), newReplica(t, dir)
	backup.SetClock(a.bk, noon)
	backup.SetClock(b.bk, noon.Add(time.Hour))
	first := a.backUp(t)

	hook, inGet, release := pauseFirst()
	w := newWorkers(t, release)
	a.target.onGet = func(context.Context) { hook() }
	verified := w.goErr(func(ctx context.Context) error {
		_, err := a.vf.VerifyOnce(ctx)
		return err
	})
	await(t, inGet, "A's restore check to open the artifact")
	bDone := w.goBackup(b.bk.BackupOnce)
	select {
	case <-b.waiting:
	case got := <-bDone:
		t.Errorf("B backed up and rotated %v during A's restore check", got.res.Rotated)
		bDone = w.goBackup(func(context.Context) (backup.RunResult, error) { return got.res, got.err })
	}
	release()

	if err := await(t, verified, "A's restore check"); err != nil {
		t.Fatalf("A's restore check: %v", err)
	}
	got := await(t, bDone, "B")
	if got.err != nil {
		t.Fatalf("B: %v", got.err)
	}
	if len(got.res.Rotated) != 1 || got.res.Rotated[0] != first.Name {
		t.Fatalf("B rotated %v, want %s", got.res.Rotated, first.Name)
	}
}

// The ticket's second case: the newest backup is in another replica's target.
func TestReplicasWithSeparateTargetsCheckTheirOwn(t *testing.T) {
	a, b := newReplica(t, t.TempDir()), newReplica(t, t.TempDir())
	ctx := context.Background()
	mine := a.backUp(t)
	// B is due although A's backup is recent: A's is not in B's target.
	theirs, err := b.bk.BackupIfDue(ctx, time.Hour)
	if err != nil || theirs.Outcome != "succeeded" {
		t.Fatalf("B: %+v, %v", theirs, err)
	}
	for r, want := range map[*replica]string{a: mine.Name, b: theirs.Name} {
		res, err := r.vf.VerifyOnce(ctx)
		if err != nil || res.Name != want {
			t.Fatalf("verify = %+v, %v; want %s", res, err, want)
		}
		if n := r.count(t, `kind = 'backup' AND artifact_name = $1 AND location = $2`, want, r.location(t)); n != 1 {
			t.Fatalf("the run for %s does not record its location", want)
		}
	}
	if a.location(t) == b.location(t) {
		t.Fatalf("two directories share the location %s", a.location(t))
	}

	// A replica with nothing in its target yet raises no alarm.
	c := newReplica(t, t.TempDir())
	before := c.count(t, `kind = 'verify'`)
	res, err := c.vf.VerifyOnce(ctx)
	if err != nil || res.Outcome != "skipped" || len(c.alerts) != 0 {
		t.Fatalf("C verify = %+v, %v, alerts %q; want skipped", res, err, c.alerts)
	}
	if n := c.count(t, `kind = 'verify'`); n != before {
		t.Fatalf("a skipped check recorded %d rows", n-before)
	}
}

// A replica whose lock session ends mid-backup stops, leaves nothing that
// counts as a good backup, and does not block the next one.
func TestReplicaThatLosesTheLockStops(t *testing.T) {
	t.Cleanup(backup.SetLockTimings(20*time.Millisecond, 50*time.Millisecond))
	dir := t.TempDir()
	a, b := newReplica(t, dir), newReplica(t, dir)

	w := newWorkers(t)
	inPut := make(chan struct{})
	a.target.onPut = func(ctx context.Context) {
		close(inPut)
		<-ctx.Done()
	}
	aDone := w.goBackup(a.bk.BackupOnce)
	await(t, inPut, "A's backup to start")
	bDone := w.goBackup(b.bk.BackupOnce)
	await(t, b.waiting, "B to wait for A")

	var killed bool
	if err := a.pool.QueryRow(context.Background(), `
		SELECT pg_terminate_backend(pid) FROM pg_locks
		WHERE locktype = 'advisory' AND granted AND classid = $1 AND objsubid = 2
		  AND database = (SELECT oid FROM pg_database WHERE datname = current_database())`,
		int32(advisorylock.Backup)).Scan(&killed); err != nil || !killed {
		t.Fatalf("terminate the lock holder: %v killed=%v", err, killed)
	}

	if got := await(t, bDone, "B"); got.err != nil || got.res.Outcome != "succeeded" {
		t.Fatalf("B after A lost the lock: %+v, %v", got.res, got.err)
	}
	if got := await(t, aDone, "A"); got.err == nil {
		t.Fatalf("A kept going without the lock: %+v", got.res)
	}
	if len(a.alerts) != 1 {
		t.Fatalf("A alerted %q, want one alert", a.alerts)
	}
	if n := a.count(t, `kind = 'backup' AND outcome = 'succeeded'`); n != 1 {
		t.Fatalf("%d successful backups, want B's only", n)
	}
	if left := leftovers(dir); len(left) != 2 {
		t.Fatalf("target holds %v, want B's artifact and sidecar", left)
	}
}

// A replica killed between publishing its artifact and recording it leaves a
// run marked running. The next backup at that target marks it failed. The
// artifact stays: a database restored from it holds that same row as running.
func TestAbandonedRunIsMarkedFailed(t *testing.T) {
	dir := t.TempDir()
	a, other := newReplica(t, dir), newReplica(t, t.TempDir())
	ctx := context.Background()
	abandon := func(r *replica) (string, string) {
		// A day old, so that rotation alone would keep it.
		name := backup.ArtifactName(time.Now().Add(-24 * time.Hour))
		if _, _, err := r.target.Put(ctx, name, func(w io.Writer) error {
			_, err := io.WriteString(w, "unrecorded")
			return err
		}); err != nil {
			t.Fatalf("put: %v", err)
		}
		id := uuid.NewString()
		if _, err := r.pool.Exec(ctx, `
			INSERT INTO backup_runs (id, kind, target_kind, artifact_name, location)
			VALUES ($1, 'backup', 'local', $2, $3)`, id, name, r.location(t)); err != nil {
			t.Fatalf("insert: %v", err)
		}
		return id, name
	}
	id, name := abandon(a)
	elsewhere, _ := abandon(other)

	a.backUp(t)

	if _, err := os.Stat(filepath.Join(dir, name)); err != nil {
		t.Errorf("the artifact of an abandoned run was deleted: %v", err)
	}
	if n := a.count(t, `id = $1 AND outcome = 'failed'`, id); n != 1 {
		t.Error("the abandoned run is not marked failed")
	}
	if n := a.count(t, `id = $1 AND outcome = 'running'`, elsewhere); n != 1 {
		t.Error("a run at another target was touched")
	}
}

// A replica that stops during rotation must already have recorded its backup,
// or it may have deleted the last recorded one.
func TestBackupIsRecordedBeforeRotating(t *testing.T) {
	a := newReplica(t, t.TempDir())
	backup.SetClock(a.bk, noon)
	a.backUp(t)
	backup.SetClock(a.bk, noon.Add(time.Hour))
	recorded := -1
	a.target.onDelete = func(string) {
		recorded = a.count(t, `kind = 'backup' AND outcome = 'succeeded'`)
	}
	res := a.backUp(t)
	if recorded != 2 {
		t.Fatalf("%d backups recorded when rotation deleted, want 2", recorded)
	}
	if len(res.Rotated) != 1 {
		t.Fatalf("rotated %v, want the first backup", res.Rotated)
	}
}

func TestS3LocationFollowsThePrefix(t *testing.T) {
	cli, bucket := newMinioClient(t)
	ctx := context.Background()
	at := func(prefix string) (string, *backup.S3Target) {
		target, err := backup.NewS3Target(cli, bucket, prefix)
		if err != nil {
			t.Fatalf("NewS3Target: %v", err)
		}
		loc, err := target.Location(ctx)
		if err != nil {
			t.Fatalf("Location: %v", err)
		}
		return loc, target
	}
	prefix := "loc-" + uuid.NewString()[:8]
	first, target := at(prefix)
	again, _ := at(prefix)
	other, _ := at(prefix + "-other")
	if first != again || first == other {
		t.Fatalf("locations: %s, again %s, other prefix %s", first, again, other)
	}
	if objs, err := target.List(ctx); err != nil || len(objs) != 0 {
		t.Fatalf("the marker is listed as a backup: %v %v", objs, err)
	}
}

// Every backup holds its own run as running, so after a restore from it the
// next backup sees that run. It must not cost the artifact restored from.
func TestBackupOfItsOwnRunIsKeptAfterARestore(t *testing.T) {
	a := newReplica(t, t.TempDir())
	backup.SetClock(a.bk, noon.Add(-24*time.Hour))
	first := a.backUp(t)
	dump, err := os.ReadFile(filepath.Join(a.cfg.Dir, first.Name))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(dump), first.RunID) {
		t.Fatal("the backup does not hold its own run")
	}
	// What the restored table says about it.
	if _, err := a.pool.Exec(context.Background(),
		`UPDATE backup_runs SET outcome = 'running', finished_at = NULL WHERE id = $1`, first.RunID); err != nil {
		t.Fatal(err)
	}
	backup.SetClock(a.bk, noon)
	a.backUp(t)
	if _, err := os.Stat(filepath.Join(a.cfg.Dir, first.Name)); err != nil {
		t.Fatalf("the backup restored from is gone: %v", err)
	}
}

// One volume mounted at two paths is one location.
func TestLocationIgnoresTheMountPath(t *testing.T) {
	dir := t.TempDir()
	link := filepath.Join(t.TempDir(), "mount")
	if err := os.Symlink(dir, link); err != nil {
		t.Fatal(err)
	}
	a, b := newReplica(t, dir), newReplica(t, link)
	if a.location(t) != b.location(t) {
		t.Fatalf("one directory has two locations: %s, %s", a.location(t), b.location(t))
	}
}

// A holder that hangs without dying (a file call on a dead mount) keeps the
// lock. The replicas waiting for it say so, and go on waiting.
func TestStuckHolderIsReported(t *testing.T) {
	t.Cleanup(backup.SetLockTimings(20*time.Millisecond, time.Second))
	a, b, c := newReplica(t, t.TempDir()), newReplica(t, t.TempDir()), newReplica(t, t.TempDir())
	backup.SetStuckAfter(b.bk, 200*time.Millisecond)
	backup.SetVerifyStuckAfter(c.vf, 200*time.Millisecond)

	hook, inPut, release := pauseFirst()
	w := newWorkers(t, release)
	a.target.onPut = func(context.Context) { hook() } // ignores its context
	aDone := w.goBackup(a.bk.BackupOnce)
	await(t, inPut, "A's backup to start")

	reported := make(chan string, 8)
	report := func(ctx context.Context, summary string) {
		select {
		case reported <- summary:
		case <-ctx.Done():
		}
	}
	b.bk.SetAlertHook(report)
	c.vf.SetAlertHook(report)
	bDone := w.goBackup(b.bk.BackupOnce)
	verified := w.goErr(func(ctx context.Context) error {
		_, err := c.vf.VerifyOnce(ctx)
		return err
	})
	got := []string{await(t, reported, "the first report"), await(t, reported, "the second report")}
	sort.Strings(got)
	if !strings.HasPrefix(got[0], "backup failed: the backup lock has been held") ||
		!strings.HasPrefix(got[1], "restore-verification failed: the backup lock has been held") {
		t.Fatalf("alerts = %q", got)
	}
	for _, kind := range []string{"backup", "verify"} {
		if n := b.count(t, `kind = $1 AND outcome = 'failed' AND detail LIKE '%lock has been held%'`, kind); n != 1 {
			t.Fatalf("%d failed %s runs recorded, want 1", n, kind)
		}
	}
	// Reported once, however long the wait goes on.
	select {
	case again := <-reported:
		t.Fatalf("reported again: %s", again)
	case <-time.After(600 * time.Millisecond):
	}

	release()
	if got := await(t, aDone, "A"); got.err != nil {
		t.Fatalf("A: %v", got.err)
	}
	if got := await(t, bDone, "B"); got.err != nil || got.res.Outcome != "succeeded" {
		t.Fatalf("B did not go on waiting: %+v, %v", got.res, got.err)
	}
	if err := await(t, verified, "C"); err != nil {
		t.Fatalf("C: %v", err)
	}
}

// The restore check holds the lock, so it is time-limited.
func TestRestoreCheckPastItsTimeLimitFails(t *testing.T) {
	a := newReplica(t, t.TempDir())
	a.backUp(t)
	a.vf.SetBackupLimit(250 * time.Millisecond)
	a.target.onGet = func(ctx context.Context) { <-ctx.Done() }
	done := make(chan error, 1)
	go func() {
		_, err := a.vf.VerifyOnce(context.Background())
		done <- err
	}()
	if err := await(t, done, "the restore check to give up"); err == nil {
		t.Fatal("a restore check past its limit succeeded")
	}
	want := "restore-verification failed: exceeded the 1s time limit (4 times ATLAS_BACKUP_MAX_DURATION)"
	if len(a.alerts) != 1 || a.alerts[0] != want {
		t.Fatalf("alerts = %q, want %q", a.alerts, want)
	}
	assertLatestRun(t, a.pool, "verify", "failed")
}

// After a restart, a run that is not due yet is looked at again one interval
// after the last success, and a success dated in the future does not count.
func TestNotDueSaysWhenToLookAgain(t *testing.T) {
	a := newReplica(t, t.TempDir())
	ctx := context.Background()
	a.backUp(t)
	setAge := func(age string) {
		if _, err := a.pool.Exec(ctx, `UPDATE backup_runs SET started_at = now() - $1::interval`, age); err != nil {
			t.Fatal(err)
		}
	}
	setAge("17 hours")
	res, err := a.bk.BackupIfDue(ctx, 24*time.Hour)
	if err != nil || res.Outcome != "skipped" || res.NextIn > 7*time.Hour || res.NextIn < 7*time.Hour-time.Minute {
		t.Fatalf("17h after a backup: %+v, %v; want to look again in 7h", res, err)
	}
	setAge("-2 days")
	if res, err := a.bk.BackupIfDue(ctx, 24*time.Hour); err != nil || res.Outcome != "succeeded" {
		t.Fatalf("with a success dated in the future: %+v, %v", res, err)
	}
}

// A stuck lock that was reported is reported again, once per interval, while it
// stays stuck. Each waiter is timed by a clock that moves one step each time the
// wait reads it, so the reports fall where they should however slow the machine.
func TestStuckHolderIsReportedEveryInterval(t *testing.T) {
	t.Cleanup(backup.SetLockTimings(20*time.Millisecond, time.Second))
	a, b, c := newReplica(t, t.TempDir()), newReplica(t, t.TempDir()), newReplica(t, t.TempDir())
	const (
		step     = 100 * time.Millisecond
		after    = 2 * step
		interval = 3 * step
		reports  = 4
	)
	backup.SetStuckAfter(b.bk, after)
	backup.SetVerifyStuckAfter(c.vf, after)

	// The fake time of each report, taken in the goroutine that reads the clock.
	// Reports past the ones read below are dropped, so no waiter blocks here.
	timed := func() (func() time.Time, func(context.Context, string), chan time.Duration) {
		start := time.Now()
		var elapsed time.Duration
		raised := make(chan time.Duration, reports)
		clock := func() time.Time {
			elapsed += step
			return start.Add(elapsed)
		}
		hook := func(context.Context, string) {
			select {
			case raised <- elapsed:
			default:
			}
		}
		return clock, hook, raised
	}
	bClock, bHook, backups := timed()
	backup.SetWaitClock(b.bk, bClock)
	b.bk.SetAlertHook(bHook)
	cClock, cHook, checks := timed()
	backup.SetVerifyWaitClock(c.vf, cClock)
	c.vf.SetAlertHook(cHook)

	hook, inPut, release := pauseFirst()
	a.target.onPut = func(context.Context) { hook() }

	w := newWorkers(t, release)

	aDone := w.goErr(func(ctx context.Context) error { _, err := a.bk.BackupOnce(ctx); return err })
	await(t, inPut, "A's backup to start")
	bDone := w.goErr(func(ctx context.Context) error { _, err := b.bk.BackupIfDue(ctx, interval); return err })
	cDone := w.goErr(func(ctx context.Context) error { _, err := c.vf.VerifyIfDue(ctx, interval); return err })

	for _, waiter := range []struct {
		name   string
		raised chan time.Duration
	}{{"the backup", backups}, {"the restore check", checks}} {
		// The first read of the clock is when the holder was first seen.
		want := step + after
		for n := 1; n <= reports; n++ {
			if got := await(t, waiter.raised, waiter.name+"'s next report"); got != want {
				t.Fatalf("%s: report %d at %s, want %s", waiter.name, n, got, want)
			}
			want += interval
		}
	}
	release()
	for name, done := range map[string]<-chan error{"A": aDone, "B": bDone, "C": cDone} {
		if err := await(t, done, name); err != nil {
			t.Errorf("%s: %v", name, err)
		}
	}
}

// A check whose time runs out while it is still reaching the target is recorded
// and alerted like any other failure.
func TestRestoreCheckStuckReachingTheTargetFails(t *testing.T) {
	a := newReplica(t, t.TempDir())
	a.backUp(t)
	a.vf.SetBackupLimit(250 * time.Millisecond)
	a.target.onLocation = func(ctx context.Context) error {
		<-ctx.Done()
		return ctx.Err()
	}
	if _, err := a.vf.VerifyOnce(context.Background()); err == nil {
		t.Fatal("a restore check past its limit succeeded")
	}
	want := "restore-verification failed: exceeded the 1s time limit (4 times ATLAS_BACKUP_MAX_DURATION)"
	if len(a.alerts) != 1 || a.alerts[0] != want {
		t.Fatalf("alerts = %q, want %q", a.alerts, want)
	}
	assertLatestRun(t, a.pool, "verify", "failed")
}

// refusingS3 refuses every read and takes every write, as a store that ignores
// If-None-Match does for an identity without s3:GetObject.
type refusingS3 struct{ backup.S3API }

func (refusingS3) GetObject(context.Context, *s3.GetObjectInput, ...func(*s3.Options)) (*s3.GetObjectOutput, error) {
	return nil, &smithy.GenericAPIError{Code: "AccessDenied"}
}

func (refusingS3) PutObject(context.Context, *s3.PutObjectInput, ...func(*s3.Options)) (*s3.PutObjectOutput, error) {
	return &s3.PutObjectOutput{}, nil
}

// A marker that cannot be read fails the restore check, loudly: a new marker
// each run would skip it for ever.
func TestRestoreCheckAlertsWhenTheMarkerCannotBeRead(t *testing.T) {
	a := newReplica(t, t.TempDir())
	a.backUp(t)
	target, err := backup.NewS3Target(refusingS3{}, "b", "p")
	if err != nil {
		t.Fatal(err)
	}
	vf := backup.NewVerifier(a.pool, target, migratorDSN(t), "postgres", nil)
	var alerts []string
	vf.SetAlertHook(func(_ context.Context, summary string) { alerts = append(alerts, summary) })
	res, err := vf.VerifyOnce(context.Background())
	if err == nil || res.Outcome != "failed" || len(alerts) != 1 {
		t.Fatalf("verify = %+v, %v, alerts %q; want a failed check and one alert", res, err, alerts)
	}
}

// A run dated in the future, left by a clock since set back, is not the latest.
func TestRestoreCheckIgnoresAFutureDatedBackup(t *testing.T) {
	a := newReplica(t, t.TempDir())
	older, newer := a.backUp(t), a.backUp(t)
	if _, err := a.pool.Exec(context.Background(),
		`UPDATE backup_runs SET started_at = now() + interval '2 days' WHERE id = $1`, newer.RunID); err != nil {
		t.Fatal(err)
	}
	// Rotation keeps one backup a day, so the older artifact is put back.
	if _, _, err := a.target.Put(context.Background(), older.Name, func(w io.Writer) error {
		_, err := io.WriteString(w, "x")
		return err
	}); err != nil {
		t.Fatal(err)
	}
	res, _ := a.vf.VerifyOnce(context.Background())
	if res.Name != older.Name {
		t.Fatalf("checked %q, want %q", res.Name, older.Name)
	}
}
