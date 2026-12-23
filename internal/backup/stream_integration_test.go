//go:build integration

package backup_test

import (
	"context"
	"errors"
	"io"
	"os"
	"testing"

	"github.com/mgoodric/security-atlas/internal/backup"
	"github.com/mgoodric/security-atlas/internal/dbtest"
)

// --- #3293: a dump that breaks off is never published ---

type cutTarget struct{ backup.Target }

type cutWriter struct{ left int }

func (c *cutWriter) Write(p []byte) (int, error) {
	if c.left -= len(p); c.left < 0 {
		return 0, errors.New("cut")
	}
	return len(p), nil
}

// Put fails the dump partway through, after real bytes have reached the target.
func (c cutTarget) Put(ctx context.Context, name string, write func(io.Writer) error) (int64, string, error) {
	return c.Target.Put(ctx, name, func(w io.Writer) error {
		return write(io.MultiWriter(&cutWriter{left: 100 << 10}, w))
	})
}

func TestBackupCutShortPublishesNothing(t *testing.T) {
	_ = migratorDSN(t)
	pool := dbtest.NewMigratePool(t)
	cleanupBackupRuns(t, pool)
	ctx := context.Background()

	dir := t.TempDir()
	local, err := backup.NewLocalTarget(dir)
	if err != nil {
		t.Fatalf("NewLocalTarget: %v", err)
	}
	cfg := backup.Config{TargetKind: "local", Dir: dir, KeepDaily: 7, KeepWeekly: 4}
	if _, err := backup.NewBackuper(pool, cutTarget{local}, cfg, nil).BackupOnce(ctx); err == nil {
		t.Fatal("BackupOnce must fail when the dump breaks off")
	}
	assertLatestRun(t, pool, "backup", "failed")
	if left, _ := os.ReadDir(dir); len(left) != 0 {
		t.Fatalf("cut-short dump left files behind: %v", left)
	}
}
