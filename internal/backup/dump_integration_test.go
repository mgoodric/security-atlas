//go:build integration

package backup_test

import (
	"context"
	"errors"
	"testing"

	"github.com/google/uuid"

	"github.com/mgoodric/security-atlas/internal/backup"
	"github.com/mgoodric/security-atlas/internal/dbtest"
)

var errWriteRefused = errors.New("write refused")

type refusingWriter struct{}

func (refusingWriter) Write([]byte) (int, error) { return 0, errWriteRefused }

// Against real pgx: reading a table to its end leaves the connection usable,
// and cancelling the query closes it. So a closed connection shows the rest of
// the table was not read (#3303).
func TestDumpWriteFailureStopsTheQuery(t *testing.T) {
	pool := dbtest.NewMigratePool(t)
	ctx := context.Background()
	table := "backup_cancel_" + uuid.NewString()[:8]
	if _, err := pool.Exec(ctx, `CREATE TABLE `+table+` (payload text);
		INSERT INTO `+table+` SELECT repeat('x', 1024) FROM generate_series(1, 32768)`); err != nil {
		t.Fatalf("seed: %v", err)
	}
	t.Cleanup(func() { _, _ = pool.Exec(context.Background(), `DROP TABLE `+table) })
	conn, err := pool.Acquire(ctx)
	if err != nil {
		t.Fatalf("acquire: %v", err)
	}
	defer conn.Release()
	if err := backup.DumpTableData(ctx, conn.Conn(), refusingWriter{}, table); !errors.Is(err, errWriteRefused) {
		t.Fatalf("err = %v, want the write error", err)
	}
	if !conn.Conn().IsClosed() {
		t.Fatal("the connection is still open: the rest of the table was read")
	}
}
