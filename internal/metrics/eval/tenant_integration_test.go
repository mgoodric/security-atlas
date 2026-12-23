//go:build integration

// #3369 — every evaluator reads its tenant's rows on the app role. A query
// without the tenant set sees no rows under RLS and records "no data", or a
// plain 0 for a count.

package eval_test

import (
	"context"
	"math"
	"testing"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/mgoodric/security-atlas/internal/dbtest"
	"github.com/mgoodric/security-atlas/internal/metrics/eval"
)

// seedTraining adds two assignments of active people, one of them completed,
// and one unfinished assignment of a person who has left.
func seedTraining(t *testing.T, admin *pgxpool.Pool, tenant uuid.UUID) {
	t.Helper()
	course, campaign := uuid.New(), uuid.New()
	exec(t, admin, `INSERT INTO security_training_courses (id, tenant_id, code, title) VALUES ($1, $2, 'SEC-3369', 'Awareness')`,
		course, tenant)
	exec(t, admin, `INSERT INTO security_training_campaigns (id, tenant_id, course_id, name, due_at) VALUES ($1, $2, $3, 'annual', now() + INTERVAL '30 days')`,
		campaign, tenant, course)
	for _, p := range []struct{ active, completed bool }{{true, true}, {true, false}, {false, false}} {
		person := uuid.New()
		exec(t, admin, `INSERT INTO security_training_people (id, tenant_id, display_name, active) VALUES ($1, $2, 'A Person', $3)`,
			person, tenant, p.active)
		exec(t, admin, `
			INSERT INTO security_training_assignments (tenant_id, campaign_id, person_id, due_at, completed_at, completion_source)
			VALUES ($1, $2, $3, now() + INTERVAL '30 days',
			        CASE WHEN $4 THEN now() END, CASE WHEN $4 THEN 'manual' END)`,
			tenant, campaign, person, p.completed)
	}
}

// seedAllPrimitives gives one tenant the rows every starter evaluator reads.
func seedAllPrimitives(t *testing.T, admin *pgxpool.Pool) uuid.UUID {
	t.Helper()
	tenant := freshTenant(t, admin)
	ctrlID := seedControl(t, admin, tenant)
	seedEvaluation(t, admin, tenant, ctrlID, "pass")
	seedFreshness(t, admin, tenant, ctrlID, false)
	seedAuditFinding(t, admin, tenant) // with an activated scope and an open period
	seedException(t, admin, tenant)    // on a second control, which has no freshness row
	seedRisk(t, admin, tenant)
	seedVendor(t, admin, tenant)
	seedPolicyAck(t, admin, tenant)
	seedTraining(t, admin, tenant)
	return tenant
}

// A newly registered evaluator fails this test until it has an expectation
// here, and its expected value has to come from the seeded tenant.
func TestEveryEvaluator_ReadsItsTenantOnTheAppRole(t *testing.T) {
	admin := dbtest.NewMigratePool(t)
	app := dbtest.NewAppPool(t)
	tenant := seedAllPrimitives(t, admin)
	seedAllPrimitives(t, admin) // another tenant's rows must not be counted

	want := map[string]struct {
		value    float64
		dim, val string
		noData   bool // unmeasurable, but the dimension still shows rows were read
	}{
		"audit_readiness_score":        {value: 0.5, dim: "freshness_total", val: "2"},
		"critical_findings_sla":        {dim: "findings_in_window", val: "1", noData: true},
		"evidence_freshness_pct":       {value: 0.5, dim: "total_controls", val: "2"},
		"exception_expiration_runway":  {value: 1, dim: "window_days", val: "30"},
		"open_risk_financial_exposure": {value: 12, dim: "open_risks_count", val: "1"},
		"policy_attestation_rate":      {value: 1, dim: "expected_acks", val: "1"},
		"program_effectiveness":        {value: 1, dim: "sample", val: "all_controls"},
		"training_completion_rate":     {value: 0.5, dim: "assigned", val: "2"},
		"vendor_risk_concentration":    {value: 3, dim: "top_n_count", val: "1"},
	}

	r := eval.NewRegistry(app)
	for _, name := range r.Names() {
		t.Run(name, func(t *testing.T) {
			w, ok := want[name]
			if !ok {
				t.Fatalf("no expectation for %s: seed its rows above and add one", name)
			}
			e, _ := r.Get(name)
			res, err := e.Compute(tenantCtx(t, tenant))
			if err != nil {
				t.Fatalf("Compute: %v", err)
			}
			if res.IsNoData() != w.noData || math.Abs(res.Value-w.value) > 1e-9 || res.Dimensions[w.dim] != w.val {
				t.Errorf("result = %+v, want value %v with %s=%s", res, w.value, w.dim, w.val)
			}
		})
	}
}

// Without a tenant an evaluator has nothing it may read, so it says so
// rather than recording an empty answer.
func TestEveryEvaluator_RefusesToRunWithoutATenant(t *testing.T) {
	r := eval.NewRegistry(dbtest.NewAppPool(t))
	for _, name := range r.Names() {
		e, _ := r.Get(name)
		if res, err := e.Compute(context.Background()); err == nil {
			t.Errorf("%s = %+v with no tenant on the context, want an error", name, res)
		}
	}
}

// A score field stored as a string (accepted before #2490) reads as unscored,
// as it does everywhere else; it must not fail the evaluator.
func TestOpenRiskFinancialExposure_NonNumericScoreIsUnscored(t *testing.T) {
	admin := dbtest.NewMigratePool(t)
	app := dbtest.NewAppPool(t)
	tenant := freshTenant(t, admin)
	seedRisk(t, admin, tenant)
	exec(t, admin, `
		INSERT INTO risks (id, tenant_id, title, category_id, residual_score)
		VALUES ($1, $2, 'string score', risk_category_id($2, 'operational'), '{"likelihood": "high", "impact": "4"}'::jsonb)`,
		uuid.New(), tenant)

	e, _ := eval.NewRegistry(app).Get("open_risk_financial_exposure")
	res, err := e.Compute(tenantCtx(t, tenant))
	if err != nil {
		t.Fatalf("Compute: %v", err)
	}
	if res.Value != 12 || res.Dimensions["open_risks_count"] != "2" {
		t.Errorf("result = %+v, want 12 over 2 open risks", res)
	}
}
