//go:build integration

package dbtest

import (
	"context"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
)

// RaceInserts runs a and b at once with inserts into table held back until
// both are waiting on a lock, so each has done its reads before either has
// written. That makes a read-then-insert race happen every time instead of
// once in a while. It returns both errors.
//
// The hold blocks every writer to table in the database, so callers must not
// run in parallel with other tests that write it.
func RaceInserts(t *testing.T, admin *pgxpool.Pool, table string, a, b func() error) (error, error) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	hold, err := admin.Begin(ctx)
	if err != nil {
		t.Fatalf("race: begin: %v", err)
	}
	defer func() { _ = hold.Rollback(context.Background()) }()
	// SHARE mode lets reads through and makes inserts wait.
	if _, err := hold.Exec(ctx, `LOCK TABLE `+table+` IN SHARE MODE`); err != nil {
		t.Fatalf("race: lock %s: %v", table, err)
	}
	errA, errB := make(chan error, 1), make(chan error, 1)
	go func() { errA <- a() }()
	go func() { errB <- b() }()
	for waiting := 0; waiting < 2; {
		if err := admin.QueryRow(ctx, `
			SELECT count(*) FROM pg_stat_activity
			WHERE datname = current_database() AND wait_event_type = 'Lock'`).Scan(&waiting); err != nil {
			t.Fatalf("race: waiting for both callers to block: %v", err)
		}
		time.Sleep(20 * time.Millisecond)
	}
	if err := hold.Rollback(ctx); err != nil {
		t.Fatalf("race: release: %v", err)
	}
	return <-errA, <-errB
}
