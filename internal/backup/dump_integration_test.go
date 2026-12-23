//go:build integration

package backup_test

import (
	"bytes"
	"context"
	"errors"
	"slices"
	"testing"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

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

// A stored JSON null is a value, not SQL NULL, and a number must not pass
// through a float64 (#3362). What the dump replays is what was stored.
func TestDumpKeepsJSONValues(t *testing.T) {
	pool := dbtest.NewMigratePool(t)
	ctx := context.Background()
	table := "backup_json_" + uuid.NewString()[:8]
	if _, err := pool.Exec(ctx, `CREATE TABLE `+table+` (id int, b jsonb, j json);
		INSERT INTO `+table+` VALUES
		  (1, 'null', 'null'),
		  (2, NULL, NULL),
		  (3, '[]', '{"b": 1, "a": 2}'),
		  (4, '{"n": 12345678901234567890.123456789}', '12345678901234567890')`); err != nil {
		t.Fatalf("seed: %v", err)
	}
	t.Cleanup(func() { _, _ = pool.Exec(context.Background(), `DROP TABLE `+table) })
	stored := func() []string {
		t.Helper()
		rows, err := pool.Query(ctx, `SELECT concat_ws(' ', id, coalesce(b::text, 'SQL NULL'), coalesce(j::text, 'SQL NULL')) FROM `+table+` ORDER BY id`)
		if err != nil {
			t.Fatalf("read: %v", err)
		}
		got, err := pgx.CollectRows(rows, pgx.RowTo[string])
		if err != nil {
			t.Fatalf("read: %v", err)
		}
		return got
	}
	want := stored()

	conn, err := pool.Acquire(ctx)
	if err != nil {
		t.Fatalf("acquire: %v", err)
	}
	defer conn.Release()
	var dump bytes.Buffer
	if err := backup.DumpTableData(ctx, conn.Conn(), &dump, table); err != nil {
		t.Fatalf("dump: %v", err)
	}
	if _, err := pool.Exec(ctx, `TRUNCATE `+table); err != nil {
		t.Fatalf("truncate: %v", err)
	}
	// No arguments, so the simple protocol takes every INSERT at once.
	if _, err := pool.Exec(ctx, dump.String()); err != nil {
		t.Fatalf("replay: %v\n%s", err, dump.String())
	}
	if got := stored(); !slices.Equal(got, want) {
		t.Fatalf("replayed rows = %q, want %q", got, want)
	}
}
