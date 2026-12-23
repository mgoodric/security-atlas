//go:build integration

package personnelsecurity_test

import (
	"testing"
	"time"

	"github.com/mgoodric/security-atlas/connectors/hris/worker"
	"github.com/mgoodric/security-atlas/internal/dbtest"
)

// #3289: every replica runs the overdue notifier, so two replicas surfacing
// one recipient's overdue checklist at once must still notify once.
func TestOverdueSurfacingConcurrentNotifiesOnce(t *testing.T) {
	app := dbtest.NewAppPool(t)
	migrate := dbtest.NewMigratePool(t)
	tenant := freshTenantWithUsers(t, migrate)
	controlID := seedAccessControl(t, migrate, tenant)
	user := seedActiveUser(t, migrate, tenant).String()

	now := time.Date(2026, 8, 3, 12, 0, 0, 0, time.UTC)
	store := newStore(t, migrate, app, now)
	if _, err := store.HandleWorkerEvent(dbtest.WithTenantCtx(t, tenant), worker.Worker{
		SourceHRIS: worker.HRISBambooHR,
		WorkerID:   "bhr-replicas-1",
		Status:     worker.StatusTerminated,
		EndDate:    now.Add(-48 * time.Hour),
		WorkEmail:  "replicas-leaver@example.test",
	}, "evt-replicas-1", controlID); err != nil {
		t.Fatalf("HandleWorkerEvent: %v", err)
	}

	ctx := dbtest.WithTenantCtx(t, tenant)
	surface := func() error {
		_, err := store.SurfaceOverdueOffboarding(ctx, now, user)
		return err
	}
	errA, errB := dbtest.RaceInserts(t, migrate, "notifications", surface, surface)
	if errA != nil || errB != nil {
		t.Fatalf("SurfaceOverdueOffboarding: %v / %v", errA, errB)
	}
	if got := countNotifications(t, app, tenant, user); got != 1 {
		t.Fatalf("notifications after two concurrent surfacings = %d, want 1", got)
	}
}
