//go:build integration

package backup_test

import (
	"context"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/mgoodric/security-atlas/internal/backup"
	"github.com/mgoodric/security-atlas/internal/dbtest"
)

// --- #3303: every table is read from one snapshot ---

// A parent and a child row committed while the dump is between the two tables
// must not leave the child in the backup without its parent.
func TestBackupReadsOneSnapshot(t *testing.T) {
	migDSN := migratorDSN(t)
	pool := dbtest.NewMigratePool(t)
	cleanupBackupRuns(t, pool)
	ctx := context.Background()

	// The parent sorts, and so is dumped, before the child.
	id := uuid.NewString()[:8]
	parent, child := "backup_snap_"+id+"_a", "backup_snap_"+id+"_b"
	if _, err := pool.Exec(ctx, fmt.Sprintf(
		`CREATE TABLE %s (id int PRIMARY KEY, payload text);
		 CREATE TABLE %s (parent_id int REFERENCES %[1]s (id))`, parent, child)); err != nil {
		t.Fatalf("create: %v", err)
	}
	t.Cleanup(func() { _, _ = pool.Exec(context.Background(), `DROP TABLE `+child+`, `+parent) })
	// More than the dumper buffers, so the parent's rows reach the target
	// while the child has not been queried yet.
	if _, err := pool.Exec(ctx, fmt.Sprintf(
		`INSERT INTO %s SELECT g, repeat('x', 1024) FROM generate_series(1, 512) g`, parent)); err != nil {
		t.Fatalf("seed: %v", err)
	}

	dir := t.TempDir()
	local, err := backup.NewLocalTarget(dir)
	if err != nil {
		t.Fatalf("NewLocalTarget: %v", err)
	}
	fired := false
	target := hookTarget{local, []byte(`INSERT INTO "` + parent + `"`), func() error {
		_, err := pool.Exec(context.Background(), fmt.Sprintf(
			`INSERT INTO %s VALUES (1000, 'late'); INSERT INTO %s VALUES (1000)`, parent, child))
		return err
	}, &fired}
	cfg := backup.Config{TargetKind: "local", Dir: dir, KeepDaily: 7, KeepWeekly: 4}
	res, err := backup.NewBackuper(pool, target, cfg, nil).BackupOnce(ctx)
	if err != nil {
		t.Fatalf("BackupOnce: %v", err)
	}
	if !fired {
		t.Fatal("the rows were never inserted, so nothing was tested")
	}
	if _, err := backup.NewVerifier(pool, local, migDSN, "postgres", nil).VerifyOnce(ctx); err != nil {
		t.Fatalf("VerifyOnce: %v", err)
	}

	// The dump carries no foreign keys, so the restore check cannot see a
	// missing parent. Restore the two tables and add the key back.
	dump, err := os.ReadFile(filepath.Join(dir, res.Name))
	if err != nil {
		t.Fatalf("read dump: %v", err)
	}
	var rows strings.Builder
	for _, line := range strings.Split(string(dump), "\n") {
		if strings.HasPrefix(line, `INSERT INTO "backup_snap_`+id) {
			rows.WriteString(line + "\n")
		}
	}
	scratch := "backup_snap_restore_" + id
	admin, err := pgx.Connect(ctx, migDSN)
	if err != nil {
		t.Fatalf("connect: %v", err)
	}
	defer func() { _ = admin.Close(ctx) }()
	tx, err := admin.Begin(ctx)
	if err != nil {
		t.Fatalf("begin: %v", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	if _, err := tx.Exec(ctx, fmt.Sprintf(
		`CREATE SCHEMA %[1]s; SET LOCAL search_path = %[1]s;
		 CREATE TABLE %[2]s (id int PRIMARY KEY, payload text);
		 CREATE TABLE %[3]s (parent_id int);`, scratch, parent, child)+rows.String()); err != nil {
		t.Fatalf("restore: %v", err)
	}
	if _, err := tx.Exec(ctx, fmt.Sprintf(
		`ALTER TABLE %s ADD FOREIGN KEY (parent_id) REFERENCES %s (id)`, child, parent)); err != nil {
		t.Fatalf("restored data is inconsistent: %v", err)
	}
}

// expiringTarget holds the first write until the backup's time limit passes.
type expiringTarget struct{ backup.Target }

func (t expiringTarget) Put(ctx context.Context, name string, write func(io.Writer) error) (int64, string, error) {
	return t.Target.Put(ctx, name, func(w io.Writer) error {
		return write(writerFunc(func(p []byte) (int, error) {
			<-ctx.Done()
			return w.Write(p)
		}))
	})
}

type writerFunc func([]byte) (int, error)

func (f writerFunc) Write(p []byte) (int, error) { return f(p) }

func TestBackupPastItsTimeLimitFailsAndAlerts(t *testing.T) {
	_ = migratorDSN(t)
	pool := dbtest.NewMigratePool(t)
	cleanupBackupRuns(t, pool)

	dir := t.TempDir()
	local, err := backup.NewLocalTarget(dir)
	if err != nil {
		t.Fatalf("NewLocalTarget: %v", err)
	}
	cfg := backup.Config{TargetKind: "local", Dir: dir, KeepDaily: 7, KeepWeekly: 4, MaxDuration: time.Second}
	bk := backup.NewBackuper(pool, expiringTarget{local}, cfg, nil)
	var alerts []string
	bk.SetAlertHook(func(ctx context.Context, summary string) {
		if ctx.Err() != nil {
			t.Errorf("alert raised on a dead context: %v", ctx.Err())
		}
		alerts = append(alerts, summary)
	})

	if res, err := bk.BackupOnce(context.Background()); err == nil {
		t.Fatalf("BackupOnce past its limit succeeded: %+v", res)
	}
	want := "backup failed: exceeded the 1s time limit (ATLAS_BACKUP_MAX_DURATION)"
	if len(alerts) != 1 || alerts[0] != want {
		t.Fatalf("alerts = %q, want %q", alerts, want)
	}
	assertLatestRun(t, pool, "backup", "failed")
	if left, _ := os.ReadDir(dir); len(left) != 0 {
		t.Fatalf("expired backup left files behind: %v", left)
	}
}
