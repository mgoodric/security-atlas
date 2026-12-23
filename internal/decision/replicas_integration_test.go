//go:build integration

package decision_test

import (
	"context"
	"testing"
	"time"

	"github.com/mgoodric/security-atlas/internal/dbtest"
	"github.com/mgoodric/security-atlas/internal/decision"
)

// #3289: every replica runs the overdue notifier, so two sweeps of one
// tenant at once must still notify each decision once.
func TestOverdue_ConcurrentSweepsNotifyOnce(t *testing.T) {
	admin := dbtest.NewMigratePool(t)
	app := dbtest.NewAppPool(t)
	tenant := freshTenant(t, admin)
	in := validCreate("alice@example.com")
	past := time.Now().UTC().AddDate(0, 0, -5)
	in.RevisitBy = &past
	if _, err := decision.NewStore(app).Create(ctxFor(t, tenant), in); err != nil {
		t.Fatalf("Create overdue: %v", err)
	}

	sweep := func() error {
		_, err := decision.NewNotifier(dbtest.NewMigratePool(t), nil).SweepOnce(context.Background())
		return err
	}
	errA, errB := dbtest.RaceInserts(t, admin, "notifications", sweep, sweep)
	if errA != nil || errB != nil {
		t.Fatalf("SweepOnce: %v / %v", errA, errB)
	}

	var n int
	if err := admin.QueryRow(context.Background(),
		`SELECT count(*) FROM notifications WHERE tenant_id = $1 AND type = $2`,
		tenant, decision.NotificationTypeOverdue).Scan(&n); err != nil {
		t.Fatalf("count: %v", err)
	}
	if n != 1 {
		t.Fatalf("notifications after two concurrent sweeps = %d, want 1", n)
	}
}
