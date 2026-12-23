//go:build integration

package backup_test

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/mgoodric/security-atlas/internal/backup"
	"github.com/mgoodric/security-atlas/internal/dbtest"
)

// --- #3303: TRUNCATE is not MVCC-safe, so every table is locked first ---

// lockFixture is two tables: the first is dumped before the second, and is big
// enough to reach the target before the second is queried.
type lockFixture struct {
	pool          *pgxpool.Pool
	first, second string
	dir           string
	target        *backup.LocalTarget
	cfg           backup.Config
}

func newLockFixture(t *testing.T) lockFixture {
	t.Helper()
	_ = migratorDSN(t)
	pool := dbtest.NewMigratePool(t)
	cleanupBackupRuns(t, pool)
	ctx := context.Background()
	id := uuid.NewString()[:8]
	f := lockFixture{pool: pool, first: "backup_lock_" + id + "_a", second: "backup_lock_" + id + "_b", dir: t.TempDir()}
	if _, err := pool.Exec(ctx, fmt.Sprintf(
		`CREATE TABLE %[1]s (v text); CREATE TABLE %[2]s (v text);
		 INSERT INTO %[1]s SELECT repeat('x', 1024) FROM generate_series(1, 512);
		 INSERT INTO %[2]s VALUES ('before')`, f.first, f.second)); err != nil {
		t.Fatalf("seed: %v", err)
	}
	t.Cleanup(func() { _, _ = pool.Exec(context.Background(), `DROP TABLE `+f.first+`, `+f.second) })
	local, err := backup.NewLocalTarget(f.dir)
	if err != nil {
		t.Fatalf("NewLocalTarget: %v", err)
	}
	f.target = local
	f.cfg = backup.Config{TargetKind: "local", Dir: f.dir, KeepDaily: 7, KeepWeekly: 4}
	return f
}

// refill empties the second table and puts one new row in it, atomically.
func (f lockFixture) refill() string {
	return fmt.Sprintf(`TRUNCATE %[1]s; INSERT INTO %[1]s VALUES ('after')`, f.second)
}

// waiting reports whether a backend is waiting for a lock on the second table.
func (f lockFixture) waiting(t *testing.T) bool {
	t.Helper()
	var n int
	if err := f.pool.QueryRow(context.Background(),
		`SELECT count(*) FROM pg_locks WHERE relation = to_regclass($1) AND NOT granted`, f.second).Scan(&n); err != nil {
		t.Errorf("pg_locks: %v", err)
	}
	return n > 0
}

// assertDumped checks the second table's one row in the artifact.
func (f lockFixture) assertDumped(t *testing.T, name, want string) {
	t.Helper()
	dump, err := os.ReadFile(filepath.Join(f.dir, name))
	if err != nil {
		t.Fatalf("read dump: %v", err)
	}
	line := fmt.Sprintf(`INSERT INTO "%s" ("v") VALUES ('%s');`, f.second, want)
	if !strings.Contains(string(dump), line) {
		t.Fatalf("the backup lacks %s", line)
	}
}

// A TRUNCATE issued while the dump is between the two tables waits for the
// backup, so the second table is not dumped empty.
func TestBackupTruncateDuringTheDump(t *testing.T) {
	f := newLockFixture(t)
	truncated := make(chan error, 1)
	fired, finished := false, false
	var early error
	target := hookTarget{f.target, []byte(`INSERT INTO "` + f.first + `"`), func() error {
		go func() {
			_, err := f.pool.Exec(context.Background(), f.refill())
			truncated <- err
		}()
		// Go on once the TRUNCATE is waiting for its lock, or has committed.
		for start := time.Now(); !f.waiting(t) && time.Since(start) < 10*time.Second; {
			select {
			case early = <-truncated:
				finished = true
				return nil
			case <-time.After(10 * time.Millisecond):
			}
		}
		return nil
	}, &fired}

	res, err := backup.NewBackuper(f.pool, target, f.cfg, nil).BackupOnce(context.Background())
	if err != nil {
		t.Fatalf("BackupOnce: %v", err)
	}
	if !fired {
		t.Fatal("the TRUNCATE was never issued, so nothing was tested")
	}
	if !finished {
		early = <-truncated
	}
	if early != nil {
		t.Fatalf("truncate: %v", early)
	}
	f.assertDumped(t, res.Name, "before")
}

// A TRUNCATE that already holds the table commits before the snapshot is
// taken, because the locks come first: the backup has the new row.
func TestBackupSnapshotFollowsTheLocks(t *testing.T) {
	f := newLockFixture(t)
	// One long wait, so the commit lands in the attempt that asked first.
	t.Cleanup(backup.SetLockWait(10*time.Second, time.Second))
	ctx := context.Background()
	tx, err := f.pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin: %v", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	if _, err := tx.Exec(ctx, f.refill()); err != nil {
		t.Fatalf("truncate: %v", err)
	}

	done := f.startBackup()
	f.untilWaiting(t, true)
	if err := tx.Commit(ctx); err != nil {
		t.Fatalf("commit: %v", err)
	}
	got := <-done
	if got.err != nil {
		t.Fatalf("BackupOnce: %v", got.err)
	}
	f.assertDumped(t, got.res.Name, "after")
}

type backupResult struct {
	res backup.RunResult
	err error
}

func (f lockFixture) startBackup() <-chan backupResult {
	done := make(chan backupResult, 1)
	go func() {
		res, err := backup.NewBackuper(f.pool, f.target, f.cfg, nil).BackupOnce(context.Background())
		done <- backupResult{res, err}
	}()
	return done
}

// untilWaiting returns once the backup is, or is no longer, waiting for the
// second table.
func (f lockFixture) untilWaiting(t *testing.T, want bool) {
	t.Helper()
	for start := time.Now(); f.waiting(t) != want; time.Sleep(10 * time.Millisecond) {
		if time.Since(start) > 10*time.Second {
			t.Fatalf("the backup's wait for the lock never became %v", want)
		}
	}
}

// holdSecond locks the second table until the returned transaction ends.
func (f lockFixture) holdSecond(t *testing.T) pgx.Tx {
	t.Helper()
	ctx := context.Background()
	tx, err := f.pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin: %v", err)
	}
	t.Cleanup(func() { _ = tx.Rollback(ctx) })
	if _, err := tx.Exec(ctx, `LOCK TABLE `+f.second); err != nil {
		t.Fatalf("lock: %v", err)
	}
	return tx
}

// A migration that holds one table and asks for another the backup has is in a
// deadlock with it. The backup gives up first, so the migration never fails.
func TestBackupGivesWayToAMigration(t *testing.T) {
	cases := map[string]time.Duration{
		"asks while the backup waits": 0,
		// Past deadlock_timeout: a backup still waiting would have made its
		// one deadlock check already, leaving the migration to be aborted.
		"asks later": 1200 * time.Millisecond,
	}
	for name, delay := range cases {
		t.Run(name, func(t *testing.T) {
			f := newLockFixture(t)
			ctx := context.Background()
			migration := f.holdSecond(t)
			done := f.startBackup()
			f.untilWaiting(t, true)
			time.Sleep(delay)
			if _, err := migration.Exec(ctx, `LOCK TABLE `+f.first); err != nil {
				t.Fatalf("the migration failed: %v", err)
			}
			if err := migration.Commit(ctx); err != nil {
				t.Fatalf("commit: %v", err)
			}
			if got := <-done; got.err != nil {
				t.Fatalf("BackupOnce: %v", got.err)
			}
		})
	}
}

// An attempt that runs out of time is followed by another that succeeds.
func TestBackupRetriesAfterALockTimeout(t *testing.T) {
	f := newLockFixture(t)
	t.Cleanup(backup.SetLockWait(200*time.Millisecond, 200*time.Millisecond))
	holder := f.holdSecond(t)
	done := f.startBackup()
	f.untilWaiting(t, true)
	f.untilWaiting(t, false) // the first attempt has given up
	if err := holder.Rollback(context.Background()); err != nil {
		t.Fatalf("release: %v", err)
	}
	got := <-done
	if got.err != nil {
		t.Fatalf("BackupOnce: %v", got.err)
	}
	f.assertDumped(t, got.res.Name, "before")
}

// A table created after the listing is not locked, so that attempt is dropped
// and the next one lists it.
func TestBackupRejectsATableItDidNotLock(t *testing.T) {
	for name, attempts := range map[string]int{"one attempt fails": 1, "the retry dumps it": 2} {
		t.Run(name, func(t *testing.T) {
			f := newLockFixture(t)
			t.Cleanup(backup.SetLockWait(10*time.Second, 10*time.Millisecond))
			t.Cleanup(backup.SetSnapshotAttempts(attempts))
			ctx := context.Background()
			holder := f.holdSecond(t)
			done := f.startBackup()
			f.untilWaiting(t, true) // listed, not yet locked
			late := f.second + "_late"
			if _, err := f.pool.Exec(ctx, fmt.Sprintf(
				`CREATE TABLE %[1]s (v text); INSERT INTO %[1]s VALUES ('late')`, late)); err != nil {
				t.Fatalf("create: %v", err)
			}
			t.Cleanup(func() { _, _ = f.pool.Exec(context.Background(), `DROP TABLE `+late) })
			if err := holder.Rollback(ctx); err != nil {
				t.Fatalf("release: %v", err)
			}
			got := <-done
			if attempts == 1 {
				if got.err == nil || !strings.Contains(got.err.Error(), late+" was created") {
					t.Fatalf("err = %v, want the unlocked table refused", got.err)
				}
				return
			}
			if got.err != nil {
				t.Fatalf("BackupOnce: %v", got.err)
			}
			dump, err := os.ReadFile(filepath.Join(f.dir, got.res.Name))
			if err != nil || !strings.Contains(string(dump), `INSERT INTO "`+late+`"`) {
				t.Fatalf("the new table is not in the backup: %v", err)
			}
		})
	}
}

// A table held throughout fails the backup instead of queueing it.
func TestBackupGivesUpOnALockedTable(t *testing.T) {
	f := newLockFixture(t)
	t.Cleanup(backup.SetLockWait(100*time.Millisecond, 10*time.Millisecond))
	ctx := context.Background()
	tx, err := f.pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin: %v", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	if _, err := tx.Exec(ctx, `LOCK TABLE `+f.second); err != nil {
		t.Fatalf("lock: %v", err)
	}

	bctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	_, err = backup.NewBackuper(f.pool, f.target, f.cfg, nil).BackupOnce(bctx)
	if err == nil || !strings.Contains(err.Error(), "20 attempts: lock tables") {
		t.Fatalf("err = %v, want a bounded lock failure", err)
	}
	assertLatestRun(t, f.pool, "backup", "failed")
	if left, _ := os.ReadDir(f.dir); len(left) != 0 {
		t.Fatalf("failed backup left files behind: %v", left)
	}
}
