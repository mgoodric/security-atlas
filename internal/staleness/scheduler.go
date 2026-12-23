package staleness

import (
	"context"
	"errors"
	"log/slog"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/mgoodric/security-atlas/internal/db/dbx"
	"github.com/mgoodric/security-atlas/internal/freshness"
	"github.com/mgoodric/security-atlas/internal/tenancy"
)

// DefaultRecomputeInterval is the staleness-rollup cadence (P0-439-1 — named
// HONESTLY, never "continuous"). 6 hours: frequent enough that a solo operator
// learns about a freshly-stale control the same business day, infrequent
// enough that the alert is plainly periodic, not real-time. The matching
// human copy is staleness.RecomputeIntervalText ("every 6 hours"). Overridable
// for dev loops via the caller passing a smaller interval to Run.
const DefaultRecomputeInterval = 6 * time.Hour

// Scheduler drives the per-tenant staleness rollup on a fixed cadence,
// reusing the slice-076 metrics/scheduler shape:
//
//   - migratorPool (BYPASSRLS) enumerates tenants once per tick (the only
//     cross-tenant read — it returns tenant IDs only, never notification
//     content).
//   - appPool (NOBYPASSRLS) runs each tenant's rollup under
//     tenancy.WithTenant, so every read + write is RLS-scoped to that tenant.
//     Tenant A's stale evidence can NEVER reach Tenant B's notifications
//     (canvas invariant #6 / threat-model I).
//
// Every tick attempts both the alerts and the weekly digest; the claim ledger
// decides what is still owed (see Store.RollupTenant), so the digest goes out
// on the first tick after Monday 09:00 UTC whatever time the server started.
type Scheduler struct {
	migratorPool *pgxpool.Pool
	appPool      *pgxpool.Pool
	logger       *slog.Logger
	now          func() time.Time
	// refresh brings the read model of the tenant in ctx up to date.
	refresh func(context.Context) error
}

// New constructs a Scheduler. migratorPool MUST be the migrator role
// (BYPASSRLS); appPool MUST be atlas_app (NOBYPASSRLS).
func New(migratorPool, appPool *pgxpool.Pool, logger *slog.Logger) *Scheduler {
	if logger == nil {
		logger = slog.New(slog.NewTextHandler(discardWriter{}, nil))
	}
	fresh := freshness.NewStore(appPool)
	return &Scheduler{
		refresh: func(ctx context.Context) error {
			_, err := fresh.Refresh(ctx)
			return err
		},
		migratorPool: migratorPool,
		appPool:      appPool,
		logger:       logger,
		now:          func() time.Time { return time.Now().UTC() },
	}
}

// SweepReport aggregates one full sweep across all tenants.
type SweepReport struct {
	TenantsSwept   int
	AlertsWritten  int
	DigestsWritten int
	TenantFailures int
}

// Run executes the cron until ctx is cancelled. Fires a sweep immediately on
// start (so a fresh deploy surfaces staleness without waiting a full interval)
// then on every tick.
func (s *Scheduler) Run(ctx context.Context, interval time.Duration) error {
	if interval <= 0 {
		interval = DefaultRecomputeInterval
	}
	s.logger.Info("staleness scheduler starting", "interval", interval.String())

	sweep := func() SweepReport {
		rep, err := s.SweepOnce(ctx)
		if err != nil && !errors.Is(err, context.Canceled) {
			s.logger.Error("staleness scheduler sweep", "err", err.Error())
		}
		return rep
	}

	// First sweep fires inline so a fresh deploy surfaces staleness without
	// waiting a full interval; subsequent sweeps run on the ticker.
	sweep()

	ticker := time.NewTicker(interval)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			s.logger.Info("staleness scheduler stopping")
			return nil
		case <-ticker.C:
			sweep()
		}
	}
}

// SweepOnce runs one cycle: enumerate tenants, refresh each tenant's freshness
// read model and run its rollup under its own GUC, tally. Per-tenant try/log/continue — one failing tenant
// does not abort the others.
func (s *Scheduler) SweepOnce(ctx context.Context) (SweepReport, error) {
	now := s.now()
	rep := SweepReport{}

	tenantIDs, err := dbx.New(s.migratorPool).ListTenantsForMetricsScheduler(ctx)
	if err != nil {
		return rep, err
	}
	store := NewStore(s.appPool)
	store.now = func() time.Time { return now }

	for _, t := range tenantIDs {
		if !t.Valid {
			continue
		}
		tenantID := uuid.UUID(t.Bytes)
		tctx, err := tenancy.WithTenant(ctx, tenantID.String())
		if err != nil {
			s.logger.Error("staleness scheduler: tenant ctx", "tenant", tenantID, "err", err.Error())
			rep.TenantFailures++
			continue
		}
		// Refresh first: a new control version has no read-model row yet, even
		// when its evidence is already there (#3321). On failure the tenant is
		// skipped, so nothing is sent from rows that may be wrong; the digest
		// stays owed to the next sweep.
		if err := s.refresh(tctx); err != nil {
			s.logger.Error("staleness scheduler: freshness refresh", "tenant", tenantID, "err", err.Error())
			rep.TenantFailures++
			continue
		}
		tr, err := store.RollupTenant(tctx)
		if err != nil {
			s.logger.Error("staleness scheduler: tenant rollup", "tenant", tenantID, "err", err.Error())
			rep.TenantFailures++
			continue
		}
		rep.TenantsSwept++
		rep.AlertsWritten += tr.AlertsWritten
		rep.DigestsWritten += tr.DigestsWritten
	}
	s.logger.Info("staleness scheduler sweep complete",
		"tenants", rep.TenantsSwept,
		"alerts", rep.AlertsWritten,
		"digests", rep.DigestsWritten,
		"failures", rep.TenantFailures,
	)
	return rep, nil
}

type discardWriter struct{}

func (discardWriter) Write(p []byte) (int, error) { return len(p), nil }
