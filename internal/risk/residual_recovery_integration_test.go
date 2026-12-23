//go:build integration

package risk_test

import (
	"context"
	"testing"
	"time"

	"github.com/mgoodric/security-atlas/internal/dbtest"
	"github.com/mgoodric/security-atlas/internal/eval"
	"github.com/mgoodric/security-atlas/internal/scope"
)

// #3263: while a control was failing to evaluate, its risks' stored residual
// scores were derived from old rows. The evaluation that succeeds again
// recalculates them; an ordinary evaluation does not.
func TestResidual_RecalculatedWhenControlRecovers(t *testing.T) {
	migrate := dbtest.NewMigratePool(t)
	app := dbtest.NewAppPool(t)
	tenant := freshTenant(t, migrate)
	ctx := dbtest.WithTenantCtx(t, tenant)
	bg := context.Background()

	ctrlID := seedEvalControl(t, migrate, tenant)
	seedEvidence(t, migrate, tenant, ctrlID, "pass", time.Now().Add(-time.Hour))
	riskID := seedNistRisk(t, migrate, tenant, 4, 4)
	if _, err := migrate.Exec(bg, `
		INSERT INTO risk_control_links (tenant_id, risk_id, control_id) VALUES ($1, $2, $3)
	`, tenant, riskID, ctrlID); err != nil {
		t.Fatalf("link: %v", err)
	}
	engine := eval.NewEngine(eval.NewStore(app), scope.NewStore(app))
	stored := func() string {
		var s string
		if err := migrate.QueryRow(bg, `SELECT residual_score::text FROM risks WHERE tenant_id = $1 AND id = $2`,
			tenant, riskID).Scan(&s); err != nil {
			t.Fatalf("read residual_score: %v", err)
		}
		return s
	}
	evaluate := func() {
		if _, err := engine.EvaluateControl(ctx, ctrlID, eval.TriggerScheduled, eval.FarFuture); err != nil {
			t.Fatalf("evaluate: %v", err)
		}
	}

	evaluate()
	if got := stored(); got != "{}" {
		t.Fatalf("an ordinary evaluation stored %s", got)
	}
	if _, err := migrate.Exec(bg, `
		INSERT INTO control_evaluation_failures (tenant_id, control_id, reason, trigger, failed_at, first_failed_at)
		VALUES ($1, $2, 'timeout', 'evidence_ingest', now(), now())
	`, tenant, ctrlID); err != nil {
		t.Fatalf("seed failure: %v", err)
	}
	evaluate()
	if got := stored(); got == "{}" {
		t.Fatal("stored residual was not recalculated when the control recovered")
	}
}
