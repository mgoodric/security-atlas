//go:build integration

package backup_test

import (
	"context"
	"fmt"
	"os"
	"runtime"
	"strconv"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/mgoodric/security-atlas/internal/backup"
	"github.com/mgoodric/security-atlas/internal/dbtest"
)

// --- #3293: memory does not grow with database size ---

// The seeded table is ATLAS_BACKUP_MEMTEST_MB large (default 64). The heap
// bound stays the same however large that is.
func TestBackupVerifyMemoryIsBounded(t *testing.T) {
	migDSN := migratorDSN(t)
	pool := dbtest.NewMigratePool(t)
	cleanupBackupRuns(t, pool)
	ctx := context.Background()

	mb := 64
	if v := os.Getenv("ATLAS_BACKUP_MEMTEST_MB"); v != "" {
		n, err := strconv.Atoi(v)
		if err != nil {
			t.Fatalf("ATLAS_BACKUP_MEMTEST_MB: %v", err)
		}
		mb = n
	}

	table := "backup_memtest_" + uuid.NewString()[:8]
	if _, err := pool.Exec(ctx, fmt.Sprintf(`CREATE TABLE %s (id int, payload text)`, table)); err != nil {
		t.Fatalf("create: %v", err)
	}
	t.Cleanup(func() { _, _ = pool.Exec(context.Background(), `DROP TABLE `+table) })
	// 8 KiB rows with quotes, ';' and newlines, so the replay splitter works
	// on the same kind of text at volume.
	if _, err := pool.Exec(ctx, fmt.Sprintf(`
		INSERT INTO %s
		SELECT g, repeat(E'o''k; -- \\ \n' || md5(g::text), 200)
		FROM generate_series(1, %d) g`, table, mb*128)); err != nil {
		t.Fatalf("seed: %v", err)
	}

	targets := map[string]func(t *testing.T) backup.Target{
		"local": func(t *testing.T) backup.Target {
			tg, err := backup.NewLocalTarget(t.TempDir())
			if err != nil {
				t.Fatalf("NewLocalTarget: %v", err)
			}
			return tg
		},
		"s3": func(t *testing.T) backup.Target {
			cli, bucket := newMinioClient(t)
			tg, err := backup.NewS3Target(cli, bucket, "mem-"+uuid.NewString()[:8])
			if err != nil {
				t.Fatalf("NewS3Target: %v", err)
			}
			return tg
		},
	}
	for kind, newTarget := range targets {
		t.Run(kind, func(t *testing.T) {
			target := newTarget(t)
			cfg := backup.Config{TargetKind: kind, KeepDaily: 7, KeepWeekly: 4}

			runtime.GC()
			peak := samplePeakHeap()
			res, err := backup.NewBackuper(pool, target, cfg, nil).BackupOnce(ctx)
			if err != nil {
				t.Fatalf("BackupOnce: %v", err)
			}
			_, verr := backup.NewVerifier(pool, target, migDSN, "postgres", nil).VerifyOnce(ctx)
			grew := peak()
			t.Cleanup(func() { _ = target.Delete(context.Background(), res.Name) })
			if verr != nil {
				t.Fatalf("VerifyOnce: %v", verr)
			}
			t.Logf("artifact %d MiB, peak heap growth %d MiB", res.Size>>20, grew>>20)
			if res.Size < int64(mb)<<20 {
				t.Fatalf("artifact %d bytes is smaller than the %d MiB seeded", res.Size, mb)
			}
			if grew > 56<<20 {
				t.Fatalf("heap grew %d MiB; the backup is holding the dump in memory", grew>>20)
			}
		})
	}
}

// samplePeakHeap watches the heap until the returned function is called, which
// reports the largest growth seen.
func samplePeakHeap() func() uint64 {
	var base runtime.MemStats
	runtime.ReadMemStats(&base)
	stop := make(chan struct{})
	done := make(chan uint64)
	go func() {
		peak := base.HeapAlloc
		var m runtime.MemStats
		for {
			select {
			case <-stop:
				done <- peak - base.HeapAlloc
				return
			case <-time.After(5 * time.Millisecond):
				runtime.ReadMemStats(&m)
				peak = max(peak, m.HeapAlloc)
			}
		}
	}()
	return func() uint64 {
		close(stop)
		return <-done
	}
}
