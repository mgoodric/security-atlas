//go:build integration

package backup

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/mgoodric/security-atlas/internal/dbtest"
)

// Against real pgx: reading a table to its end leaves the connection usable,
// and cancelling the query closes it. So a closed connection shows the rest of
// the table was not read (#3303).
func TestDumpWriteFailureStopsTheQuery(t *testing.T) {
	pool := dbtest.NewMigratePool(t)
	ctx := context.Background()
	const table = "backup_cancel_probe"
	conn, err := pool.Acquire(ctx)
	if err != nil {
		t.Fatalf("acquire: %v", err)
	}
	defer conn.Release()
	// A temporary table is private to this connection and dies with it.
	if _, err := conn.Exec(ctx, `CREATE TEMP TABLE `+table+` (payload text);
		INSERT INTO `+table+` SELECT repeat('x', 1024) FROM generate_series(1, 32768)`); err != nil {
		t.Fatalf("seed: %v", err)
	}
	// tableColumns looks in public only, so the column list is faked and the
	// rows come from the real connection.
	q := columnsFaked{conn.Conn()}
	if err := dumpTableData(ctx, q, failingWriter{}, table); !errors.Is(err, errDiskFull) {
		t.Fatalf("err = %v, want the write error", err)
	}
	if !conn.Conn().IsClosed() {
		t.Fatal("the connection is still open: the rest of the table was read")
	}
}

type columnsFaked struct{ conn *pgx.Conn }

func (c columnsFaked) Query(ctx context.Context, sql string, args ...any) (pgx.Rows, error) {
	if strings.Contains(sql, "pg_attribute") {
		return &fakeRows{n: 1, scan: func(dest []any) {
			*dest[0].(*string), *dest[1].(*string) = "payload", "text"
		}}, nil
	}
	return c.conn.Query(ctx, sql, args...)
}
