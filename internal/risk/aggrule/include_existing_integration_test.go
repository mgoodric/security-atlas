//go:build integration

// include_existing (#3134): a rule activated after a register import ignores
// the imported risks by default; include_existing lifts the activated_at
// floor for one call without changing the default or the dedupe key.

package aggrule_test

import (
	"testing"
	"time"

	"github.com/mgoodric/security-atlas/internal/dbtest"
	"github.com/mgoodric/security-atlas/internal/risk/aggrule"
)

func TestEngine_IncludeExisting_3134(t *testing.T) {
	app := dbtest.NewAppPool(t)
	admin := dbtest.NewMigratePool(t)
	tenant := freshTenant(t, admin)
	ctx := ctxFor(t, tenant)
	store := aggrule.NewStore(app)

	team1 := seedOrgUnit(t, admin, tenant, "team-1")
	team2 := seedOrgUnit(t, admin, tenant, "team-2")

	// The imported register: three team-level risks written before the rule.
	old := time.Now().UTC().AddDate(0, 0, -10)
	seedRisk(t, admin, tenant, "imp1", 3, 3, []string{"ownership"}, &team1, old)
	seedRisk(t, admin, tenant, "imp2", 4, 3, []string{"ownership"}, &team1, old)
	seedRisk(t, admin, tenant, "imp3", 3, 3, []string{"ownership"}, &team2, old)

	rule := createAndActivate(t, store, ctx, makeRule("ownership-cross-team", "ownership", 3, 2, 90, "max"))

	// The reporter's repro: default evaluate is no_match with zero risks.
	evals, err := store.Evaluate(ctx, nil)
	if err != nil {
		t.Fatalf("Evaluate: %v", err)
	}
	if len(evals) != 1 || evals[0].Outcome != "no_match" || evals[0].RiskCount != 0 {
		t.Fatalf("default evaluate: want one no_match with 0 risks, got %v", evals)
	}

	// include_existing counts the imported risks and fires.
	evals, err = store.EvaluateWith(ctx, nil, aggrule.EvalOptions{IncludeExisting: true})
	if err != nil {
		t.Fatalf("Evaluate include_existing: %v", err)
	}
	if len(evals) != 1 || evals[0].Outcome != "fired" || evals[0].RiskCount != 3 || evals[0].MetaRiskID == nil {
		t.Fatalf("include_existing: want one fired with 3 risks, got %v", evals)
	}
	metaID := *evals[0].MetaRiskID
	if n := metaRiskCount(t, admin, tenant); n != 1 {
		t.Fatalf("meta-risks after include_existing: %d, want 1", n)
	}

	// A repeat include_existing does not duplicate the meta-risk.
	evals, err = store.EvaluateWith(ctx, nil, aggrule.EvalOptions{IncludeExisting: true})
	if err != nil {
		t.Fatalf("repeat include_existing: %v", err)
	}
	if len(evals) != 1 || evals[0].MetaRiskID == nil || *evals[0].MetaRiskID != metaID {
		t.Fatalf("repeat include_existing: want the same meta-risk %s, got %v", metaID, evals)
	}
	if n := metaRiskCount(t, admin, tenant); n != 1 {
		t.Fatalf("meta-risks after repeat: %d, want 1", n)
	}

	// A later default evaluation (what every risk write runs) keeps the
	// imported children linked: it does not unlink them or fall to no_match.
	evals, err = store.Evaluate(ctx, nil)
	if err != nil {
		t.Fatalf("default evaluate after include_existing: %v", err)
	}
	if len(evals) != 1 || evals[0].Outcome != "fired" || evals[0].RiskCount != 3 ||
		evals[0].MetaRiskID == nil || *evals[0].MetaRiskID != metaID {
		t.Fatalf("default after include_existing: want fired, 3 risks, meta-risk %s, got %v", metaID, evals)
	}
	if n := metaRiskCount(t, admin, tenant); n != 1 {
		t.Fatalf("meta-risks after default: %d, want 1", n)
	}
	_ = rule
}

func TestActivateWith_IncludeExisting_3134(t *testing.T) {
	app := dbtest.NewAppPool(t)
	admin := dbtest.NewMigratePool(t)
	tenant := freshTenant(t, admin)
	ctx := ctxFor(t, tenant)
	store := aggrule.NewStore(app)

	team1 := seedOrgUnit(t, admin, tenant, "team-1")
	team2 := seedOrgUnit(t, admin, tenant, "team-2")
	old := time.Now().UTC().AddDate(0, 0, -10)
	seedRisk(t, admin, tenant, "imp1", 3, 3, []string{"ownership"}, &team1, old)
	seedRisk(t, admin, tenant, "imp2", 4, 3, []string{"ownership"}, &team1, old)
	seedRisk(t, admin, tenant, "imp3", 3, 3, []string{"ownership"}, &team2, old)

	// Default activate: nothing fires on the imported risks.
	plain, err := store.Create(ctx, makeRule("plain", "ownership", 3, 2, 90, "max"), "tester")
	if err != nil {
		t.Fatalf("Create: %v", err)
	}
	if _, err := store.ActivateWith(ctx, plain.ID, "reviewer", false); err != nil {
		t.Fatalf("Activate: %v", err)
	}
	if n := metaRiskCount(t, admin, tenant); n != 0 {
		t.Fatalf("default activate created %d meta-risks, want 0", n)
	}
	if _, err := store.Deactivate(ctx, plain.ID, "reviewer"); err != nil {
		t.Fatalf("Deactivate: %v", err)
	}

	// Activate with include_existing fires at once, inside the activation.
	created, err := store.Create(ctx, makeRule("imported", "ownership", 3, 2, 90, "max"), "tester")
	if err != nil {
		t.Fatalf("Create: %v", err)
	}
	if _, err := store.ActivateWith(ctx, created.ID, "reviewer", true); err != nil {
		t.Fatalf("Activate include_existing: %v", err)
	}
	if n := metaRiskCount(t, admin, tenant); n != 1 {
		t.Fatalf("include_existing activate created %d meta-risks, want 1", n)
	}
}
