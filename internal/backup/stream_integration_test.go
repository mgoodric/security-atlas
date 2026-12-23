//go:build integration

package backup_test

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"testing"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/mgoodric/security-atlas/internal/backup"
	"github.com/mgoodric/security-atlas/internal/dbtest"
)

// --- #3293: a dump that breaks off is never published ---

// hookTarget calls hook once, when the dump first writes a row of the marked
// table. The break is tied to the dump's content, not to its size or timing,
// so it happens however small the rest of the database is.
type hookTarget struct {
	backup.Target
	marker []byte
	hook   func() error
	fired  *bool
}

type hookWriter struct {
	t hookTarget
	w io.Writer
}

func (h hookWriter) Write(p []byte) (int, error) {
	n, err := h.w.Write(p)
	if err != nil || *h.t.fired || !bytes.Contains(p, h.t.marker) {
		return n, err
	}
	*h.t.fired = true
	return n, h.t.hook()
}

func (t hookTarget) Put(ctx context.Context, name string, write func(io.Writer) error) (int64, string, error) {
	return t.Target.Put(ctx, name, func(w io.Writer) error {
		return write(hookWriter{t, w})
	})
}

// seedCutTable makes a table far larger than what the dumper and the socket
// buffer between them, so most of it is still unsent when its first rows are
// written.
func seedCutTable(t *testing.T, pool *pgxpool.Pool) string {
	t.Helper()
	ctx := context.Background()
	table := "backup_cut_" + uuid.NewString()[:8]
	if _, err := pool.Exec(ctx, fmt.Sprintf(`CREATE TABLE %s (id int, payload text)`, table)); err != nil {
		t.Fatalf("create: %v", err)
	}
	t.Cleanup(func() { _, _ = pool.Exec(context.Background(), `DROP TABLE `+table) })
	if _, err := pool.Exec(ctx, fmt.Sprintf(
		`INSERT INTO %s SELECT g, repeat(md5(g::text), 256) FROM generate_series(1, 4096) g`, table)); err != nil {
		t.Fatalf("seed: %v", err)
	}
	return table
}

func TestBackupCutShortPublishesNothing(t *testing.T) {
	_ = migratorDSN(t)
	pool := dbtest.NewMigratePool(t)
	cleanupBackupRuns(t, pool)
	table := seedCutTable(t, pool)

	cases := map[string]func() error{
		"the target stops accepting bytes": func() error { return errors.New("cut") },
		// The hook returns nil: only the dumper can notice this one.
		"the database connection dies": func() error {
			var killed int
			err := pool.QueryRow(context.Background(), `
				SELECT count(*) FILTER (WHERE pg_terminate_backend(pid))
				FROM pg_stat_activity
				WHERE datname = current_database() AND pid <> pg_backend_pid()
				  AND state = 'active' AND query LIKE '%FROM "' || $1 || '"'`, table).Scan(&killed)
			if err != nil || killed != 1 {
				t.Errorf("terminate the dump's backend: killed=%d err=%v", killed, err)
			}
			return nil
		},
	}
	for name, hook := range cases {
		t.Run(name, func(t *testing.T) {
			dir := t.TempDir()
			local, err := backup.NewLocalTarget(dir)
			if err != nil {
				t.Fatalf("NewLocalTarget: %v", err)
			}
			fired := false
			target := hookTarget{local, []byte(`INSERT INTO "` + table + `"`), hook, &fired}
			cfg := backup.Config{TargetKind: "local", Dir: dir, KeepDaily: 7, KeepWeekly: 4}
			res, err := backup.NewBackuper(pool, target, cfg, nil).BackupOnce(context.Background())
			if !fired {
				t.Fatal("the dump never reached the seeded table, so nothing was cut")
			}
			if err == nil {
				t.Fatalf("BackupOnce published a cut-short dump: %+v", res)
			}
			assertLatestRun(t, pool, "backup", "failed")
			if left, _ := os.ReadDir(dir); len(left) != 0 {
				t.Fatalf("cut-short dump left files behind: %v", left)
			}
		})
	}
}
