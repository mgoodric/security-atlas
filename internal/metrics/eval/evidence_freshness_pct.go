package eval

import (
	"context"
	"fmt"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/mgoodric/security-atlas/internal/freshness"
)

// evidenceFreshnessPctEvaluator computes the fraction of active control
// versions that are NOT stale, from freshness.Store.List (the dashboard's
// population: superseded versions are left out, a version with no read-model
// row is stale). A tenant whose read model has no rows yet returns the empty
// marker (see noData).
type evidenceFreshnessPctEvaluator struct{ pool *pgxpool.Pool }

func (e *evidenceFreshnessPctEvaluator) Name() string { return "evidence_freshness_pct" }

func (e *evidenceFreshnessPctEvaluator) Compute(ctx context.Context) (Result, error) {
	rows, err := freshness.NewStore(e.pool).List(ctx)
	if err != nil {
		return Result{}, fmt.Errorf("evidence_freshness_pct: %w", err)
	}
	total, fresh := freshness.Counts(rows)
	return evidenceFreshnessPctResult(total, fresh), nil
}

func evidenceFreshnessPctResult(total, fresh int) Result {
	if total == 0 {
		return noData("No evidence freshness recorded for any control", nil)
	}
	return Result{
		Value:      float64(fresh) / float64(total),
		Dimensions: map[string]string{"total_controls": fmt.Sprintf("%d", total)},
	}
}
