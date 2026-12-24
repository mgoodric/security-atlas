//go:build integration

// #3278 — the evaluators' windows are the same length whatever the session
// TimeZone. Each case uses a reference time whose window starts and ends in
// different daylight saving offsets, once across each change, with rows 30
// minutes inside and outside the boundary.

package eval_test

import (
	"context"
	"strconv"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/mgoodric/security-atlas/internal/dbtest"
	"github.com/mgoodric/security-atlas/internal/metrics/eval"
)

const half = 30 * time.Minute

// compute runs the named evaluator for tenant at asOf on the app role, with
// every session in a daylight saving zone.
func compute(t *testing.T, tenant uuid.UUID, name string, asOf time.Time) eval.Result {
	t.Helper()
	cfg := dbtest.NewAppPool(t).Config()
	cfg.ConnConfig.RuntimeParams["timezone"] = "America/Los_Angeles"
	pool, err := pgxpool.NewWithConfig(context.Background(), cfg)
	if err != nil {
		t.Fatalf("zoned pool: %v", err)
	}
	t.Cleanup(pool.Close)
	e, ok := eval.NewRegistry(pool).Get(name)
	if !ok {
		t.Fatalf("%s not registered", name)
	}
	eval.SetAsOf(e, asOf)
	res, err := e.Compute(tenantCtx(t, tenant))
	if err != nil {
		t.Fatalf("Compute: %v", err)
	}
	return res
}

func exec(t *testing.T, admin *pgxpool.Pool, sql string, args ...any) {
	t.Helper()
	if _, err := admin.Exec(context.Background(), sql, args...); err != nil {
		t.Fatalf("exec %.60q: %v", sql, err)
	}
}

func at(y int, m time.Month, d int) time.Time { return time.Date(y, m, d, 12, 0, 0, 0, time.UTC) }

// Counts are read as deltas over the rows the seed helpers add.

func TestCriticalFindingsSLA_WindowIgnoresSessionTimeZone(t *testing.T) {
	for name, asOf := range map[string]time.Time{"spring change": at(2031, 5, 1), "autumn change": at(2031, 12, 1)} {
		t.Run(name, func(t *testing.T) {
			admin := dbtest.NewMigratePool(t)
			tenant := freshTenant(t, admin)
			count := func() int {
				n, _ := strconv.Atoi(compute(t, tenant, "critical_findings_sla", asOf).Dimensions["findings_in_window"])
				return n
			}
			seedAuditFinding(t, admin, tenant) // created now(): after asOf in neither run
			before := count()
			var period uuid.UUID
			if err := admin.QueryRow(context.Background(),
				`SELECT id FROM audit_periods WHERE tenant_id = $1 LIMIT 1`, tenant).Scan(&period); err != nil {
				t.Fatalf("lookup audit_period: %v", err)
			}
			cutoff := asOf.Add(-90 * 24 * time.Hour)
			for _, closed := range []time.Time{cutoff.Add(half), cutoff.Add(-half)} {
				id := uuid.New()
				exec(t, admin, `
					INSERT INTO audit_notes (id, tenant_id, audit_period_id, author_user_id, scope_type, body, visibility, created_at)
					VALUES ($1, $2, $3, 'auditor@test', 'finding', 'utc 3278', 'shared', $4)`,
					id, tenant, period, closed.Add(-time.Hour))
				exec(t, admin, `
					INSERT INTO audit_finding_events (id, tenant_id, note_id, kind, reason, actor, created_at)
					VALUES ($1, $2, $3, 'closed', 'utc 3278', 'auditor@test', $4)`,
					uuid.New(), tenant, id, closed)
			}
			if got := count() - before; got != 1 {
				t.Errorf("findings in the 90-day window = %v, want 1", got)
			}
		})
	}
}

func TestExceptionExpirationRunway_WindowIgnoresSessionTimeZone(t *testing.T) {
	for name, asOf := range map[string]time.Time{"spring change": at(2031, 2, 20), "autumn change": at(2031, 10, 20)} {
		t.Run(name, func(t *testing.T) {
			admin := dbtest.NewMigratePool(t)
			tenant := freshTenant(t, admin)
			count := func() float64 { return compute(t, tenant, "exception_expiration_runway", asOf).Value }
			before := count()
			control := seedControl(t, admin, tenant)
			horizon := asOf.Add(30 * 24 * time.Hour)
			for _, expires := range []time.Time{horizon.Add(-half), horizon.Add(half)} {
				exec(t, admin, `
					INSERT INTO exceptions (id, tenant_id, control_id, scope_cell_predicate, justification, requested_by, requested_at, expires_at, activated_at, status)
					VALUES ($1, $2, $3, '{}'::jsonb, 'utc 3278', 'requester', $4, $5, now(), 'active')`,
					uuid.New(), tenant, control, expires.Add(-240*time.Hour), expires)
			}
			if got := count() - before; got != 1 {
				t.Errorf("exceptions in the 30-day runway = %v, want 1", got)
			}
		})
	}
}

// Acknowledgments cannot be dated in the future, so these reference times are
// past ones.
func TestPolicyAttestationRate_WindowIgnoresSessionTimeZone(t *testing.T) {
	for name, asOf := range map[string]time.Time{"spring change": at(2025, 3, 9), "autumn change": at(2024, 11, 3)} {
		t.Run(name, func(t *testing.T) {
			admin := dbtest.NewMigratePool(t)
			tenant := freshTenant(t, admin)
			count := func() int {
				got := compute(t, tenant, "policy_attestation_rate", asOf).Dimensions["got_acks"]
				if got == "" {
					return 0 // no data: nothing in the window
				}
				n, err := strconv.Atoi(got)
				if err != nil {
					t.Fatalf("got_acks = %q: %v", got, err)
				}
				return n
			}
			policyID := seedPolicyAck(t, admin, tenant) // one member, one ack dated yesterday
			before := count()
			cutoff := asOf.Add(-365 * 24 * time.Hour)
			for _, acked := range []time.Time{cutoff.Add(half), cutoff.Add(-half)} {
				seedAck(t, admin, tenant, policyID, seedMember(t, admin, tenant, ""), acked)
			}
			if got := count() - before; got != 1 {
				t.Errorf("acknowledgments in the 365-day window = %d, want 1", got)
			}
		})
	}
}
