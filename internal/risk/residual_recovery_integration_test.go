//go:build integration

package risk_test

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/mgoodric/security-atlas/internal/dbtest"
	"github.com/mgoodric/security-atlas/internal/eval"
	"github.com/mgoodric/security-atlas/internal/risk"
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

// pausedRead runs hook after the deriver has read a control's states and
// before it writes the score: once, or on every read with always.
type pausedRead struct {
	*eval.Engine
	hook   func()
	always bool
}

func (p *pausedRead) ControlState(ctx context.Context, id uuid.UUID, pred string, asOf time.Time) ([]eval.State, error) {
	states, err := p.Engine.ControlState(ctx, id, pred, asOf)
	if h := p.hook; h != nil {
		if !p.always {
			p.hook = nil
		}
		h()
	}
	return states, err
}

// #3393: an ingest that read the old rows just before a newer evaluation must
// not leave the old score stored after it.
func TestResidual_LateWriterDoesNotRestoreOldScore(t *testing.T) {
	migrate := dbtest.NewMigratePool(t)
	app := dbtest.NewAppPool(t)
	tenant := freshTenant(t, migrate)
	ctx := dbtest.WithTenantCtx(t, tenant)

	ctrlID := seedEvalControl(t, migrate, tenant)
	seedEvidence(t, migrate, tenant, ctrlID, "pass", time.Now().Add(-time.Hour))
	riskID := seedNistRisk(t, migrate, tenant, 4, 4)
	if _, err := migrate.Exec(context.Background(), `
		INSERT INTO risk_control_links (tenant_id, risk_id, control_id) VALUES ($1, $2, $3)
	`, tenant, riskID, ctrlID); err != nil {
		t.Fatalf("link: %v", err)
	}
	engine := eval.NewEngine(eval.NewStore(app), scope.NewStore(app))
	evaluate := func() {
		if _, err := engine.EvaluateControl(ctx, ctrlID, eval.TriggerScheduled, eval.FarFuture); err != nil {
			t.Fatalf("evaluate: %v", err)
		}
	}
	evaluate()

	var newer risk.ResidualResult
	paused := &pausedRead{Engine: engine, hook: func() {
		seedEvidence(t, migrate, tenant, ctrlID, "fail", time.Now().Add(-time.Minute))
		evaluate()
		var err error
		if newer, err = newDeriver(app).DeriveAndPersist(ctx, riskID, false); err != nil {
			t.Fatalf("newer writer: %v", err)
		}
	}}
	got, err := risk.NewResidualDeriver(risk.NewStore(app), paused).DeriveAndPersist(ctx, riskID, false)
	if err != nil {
		t.Fatalf("late writer: %v", err)
	}
	var stored float64
	if err := migrate.QueryRow(context.Background(), `SELECT (residual_score->>'score')::float8 FROM risks WHERE id = $1`,
		riskID).Scan(&stored); err != nil {
		t.Fatalf("read residual_score: %v", err)
	}
	if stored != newer.ResidualScore || got.ResidualScore != newer.ResidualScore {
		t.Fatalf("stored %v, returned %v; want the newer %v", stored, got.ResidualScore, newer.ResidualScore)
	}
}

// #3393: a superseded control gets no scheduled run; a risk that still links to
// it recovers through ingest.
func TestResidual_SupersededControlRecoversOnIngest(t *testing.T) {
	migrate := dbtest.NewMigratePool(t)
	app := dbtest.NewAppPool(t)
	tenant := freshTenant(t, migrate)
	ctx := dbtest.WithTenantCtx(t, tenant)
	bg := context.Background()

	ctrlID := seedEvalControl(t, migrate, tenant)
	successor := seedEvalControl(t, migrate, tenant)
	seedEvidence(t, migrate, tenant, ctrlID, "pass", time.Now().Add(-time.Hour))
	riskID := seedNistRisk(t, migrate, tenant, 4, 4)
	for _, q := range []struct {
		sql  string
		args []any
	}{
		{`INSERT INTO risk_control_links (tenant_id, risk_id, control_id) VALUES ($1, $2, $3)`, []any{tenant, riskID, ctrlID}},
		{`UPDATE controls SET superseded_by = $2 WHERE id = $1`, []any{ctrlID, successor}},
		{`INSERT INTO control_evaluation_failures (tenant_id, control_id, reason, trigger, failed_at, first_failed_at)
		  VALUES ($1, $2, 'timeout', 'evidence_ingest', now() - interval '3 hours', now() - interval '3 hours')`, []any{tenant, ctrlID}},
	} {
		if _, err := migrate.Exec(bg, q.sql, q.args...); err != nil {
			t.Fatalf("seed: %v", err)
		}
	}
	res, err := newDeriver(app).DeriveAndPersist(ctx, riskID, true)
	if err != nil {
		t.Fatalf("DeriveAndPersist: %v", err)
	}
	var failures int
	if err := migrate.QueryRow(bg, `SELECT count(*) FROM control_evaluation_failures WHERE control_id = $1`, ctrlID).Scan(&failures); err != nil {
		t.Fatalf("count: %v", err)
	}
	if failures != 0 || res.ResidualScore >= res.InherentScore {
		t.Fatalf("failures=%d residual=%v inherent=%v; want the control evaluated", failures, res.ResidualScore, res.InherentScore)
	}
}

// #3393: a score that never holds still is an error, not a success carrying a
// score that may not be the stored one.
func TestResidual_ScoreThatKeepsMovingIsAnError(t *testing.T) {
	migrate := dbtest.NewMigratePool(t)
	app := dbtest.NewAppPool(t)
	tenant := freshTenant(t, migrate)
	ctx := dbtest.WithTenantCtx(t, tenant)

	ctrlID := seedEvalControl(t, migrate, tenant)
	seedEvidence(t, migrate, tenant, ctrlID, "pass", time.Now().Add(-time.Hour))
	riskID := seedNistRisk(t, migrate, tenant, 4, 4)
	if _, err := migrate.Exec(context.Background(), `
		INSERT INTO risk_control_links (tenant_id, risk_id, control_id) VALUES ($1, $2, $3)
	`, tenant, riskID, ctrlID); err != nil {
		t.Fatalf("link: %v", err)
	}
	engine := eval.NewEngine(eval.NewStore(app), scope.NewStore(app))
	reads := 0
	moving := &pausedRead{Engine: engine, always: true, hook: func() {
		reads++
		if _, err := migrate.Exec(context.Background(),
			`UPDATE risk_control_links SET design_score = $2 WHERE risk_id = $1`, riskID, float64(reads)/10); err != nil {
			t.Fatalf("move the score: %v", err)
		}
	}}
	res, err := risk.NewResidualDeriver(risk.NewStore(app), moving).DeriveAndPersist(ctx, riskID, false)
	if !errors.Is(err, risk.ErrResidualUnsettled) {
		t.Fatalf("score %v, err = %v; want ErrResidualUnsettled", res.ResidualScore, err)
	}
	if reads != 4 {
		t.Fatalf("reads = %d; want the first and one after each of three writes", reads)
	}
}
