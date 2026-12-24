//go:build integration

package eval_test

import (
	"context"
	"testing"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/mgoodric/security-atlas/internal/dbtest"
	"github.com/mgoodric/security-atlas/internal/metrics/eval"
	"github.com/mgoodric/security-atlas/internal/tenancy"
)

func tenantCtx(t *testing.T, tenant uuid.UUID) context.Context {
	t.Helper()
	ctx, err := tenancy.WithTenant(context.Background(), tenant.String())
	if err != nil {
		t.Fatalf("WithTenant: %v", err)
	}
	return ctx
}

// seedFreshnessPopulation makes one tenant with: a fresh active control, an
// active control with no read-model row, and a superseded version that still
// has a fresh row. The active-controls rule gives 1 fresh of 2.
func seedFreshnessPopulation(t *testing.T, admin *pgxpool.Pool) uuid.UUID {
	t.Helper()
	tenant := freshTenant(t, admin)
	fresh := seedControl(t, admin, tenant)
	seedControl(t, admin, tenant) // no read-model row
	old := seedControl(t, admin, tenant)
	seedFreshness(t, admin, tenant, fresh, false)
	seedFreshness(t, admin, tenant, old, false)
	if _, err := admin.Exec(context.Background(),
		`UPDATE controls SET superseded_by = $1 WHERE id = $2`, fresh, old); err != nil {
		t.Fatalf("supersede: %v", err)
	}
	return tenant
}

// #3360: superseded versions are left out, a version with no row is stale.
func TestEvidenceFreshnessPct_CountsActiveControls(t *testing.T) {
	admin := dbtest.NewMigratePool(t)
	app := dbtest.NewAppPool(t)
	tenant := seedFreshnessPopulation(t, admin)

	e, _ := eval.NewRegistry(app).Get("evidence_freshness_pct")
	res, err := e.Compute(tenantCtx(t, tenant))
	if err != nil {
		t.Fatalf("Compute: %v", err)
	}
	if res.IsNoData() || res.Value != 0.5 || res.Dimensions["total_controls"] != "2" {
		t.Errorf("result = %+v, want 0.5 over 2 controls", res)
	}
}

func TestAuditReadinessScore_CountsActiveControls(t *testing.T) {
	admin := dbtest.NewMigratePool(t)
	app := dbtest.NewAppPool(t)
	tenant := seedFreshnessPopulation(t, admin)
	seedFrameworkAndPeriod(t, admin, tenant, true)

	e, _ := eval.NewRegistry(app).Get("audit_readiness_score")
	res, err := e.Compute(tenantCtx(t, tenant))
	if err != nil {
		t.Fatalf("Compute: %v", err)
	}
	if res.IsNoData() || res.Value != 0.5 || res.Dimensions["frameworks_total"] != "1" ||
		res.Dimensions["freshness_total"] != "2" || res.Dimensions["freshness_fresh"] != "1" {
		t.Errorf("result = %+v, want 0.5: 1 framework with a period, 1 fresh of 2", res)
	}
}

// #3360: a read model with no rows yet is "no data", not 0%.
func TestFreshnessMetrics_EmptyReadModelIsNoData(t *testing.T) {
	admin := dbtest.NewMigratePool(t)
	app := dbtest.NewAppPool(t)
	tenant := freshTenant(t, admin)
	seedControl(t, admin, tenant)
	seedFrameworkAndPeriod(t, admin, tenant, true)

	for _, name := range []string{"evidence_freshness_pct", "audit_readiness_score"} {
		e, _ := eval.NewRegistry(app).Get(name)
		res, err := e.Compute(tenantCtx(t, tenant))
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		if !res.IsNoData() || res.Dimensions[eval.NoDataReasonKey] != "No evidence freshness recorded for any control" {
			t.Errorf("%s = %+v, want no data for want of freshness rows", name, res)
		}
	}
}
