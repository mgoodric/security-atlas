//go:build integration

package backup_test

import (
	"context"
	"strings"
	"testing"

	"github.com/mgoodric/security-atlas/internal/backup"
	"github.com/mgoodric/security-atlas/internal/dbtest"
)

// ephemeralLocal is a local target that says it is on container storage.
type ephemeralLocal struct{ *backup.LocalTarget }

func (ephemeralLocal) EphemeralWarning() string { return backup.EphemeralStorageWarning }

// #3289: a backup that will not outlive the container is not recorded as a
// bare success.
func TestBackupOnEphemeralStorageRecordsWarning(t *testing.T) {
	pool := dbtest.NewMigratePool(t)
	cleanupBackupRuns(t, pool)
	local, err := backup.NewLocalTarget(t.TempDir())
	if err != nil {
		t.Fatalf("NewLocalTarget: %v", err)
	}
	cfg := backup.Config{KeepDaily: 7, KeepWeekly: 4}
	res, err := backup.NewBackuper(pool, ephemeralLocal{local}, cfg, nil).BackupOnce(context.Background())
	if err != nil {
		t.Fatalf("BackupOnce: %v", err)
	}
	var outcome, detail string
	if err := pool.QueryRow(context.Background(),
		`SELECT outcome, detail FROM backup_runs WHERE id = $1`, res.RunID).Scan(&outcome, &detail); err != nil {
		t.Fatalf("read run: %v", err)
	}
	if outcome != "succeeded" || !strings.HasPrefix(detail, backup.EphemeralStorageWarning) {
		t.Fatalf("outcome=%q detail=%q, want succeeded with the warning first", outcome, detail)
	}
}
