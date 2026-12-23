package eval

import (
	"context"
	"fmt"
)

// openRiskFinancialExposureEvaluator sums a unit-of-risk magnitude across
// open risks: every risk except an approved acceptance. Untreated risks and
// acceptances pending sign-off stay open (#1746; the predicate mirrors
// risk.IsOpenTreatment). v1 proxy: residual_score's
// likelihood × impact product (extracted from the JSONB column), because
// v1's risk register stores residual as {likelihood, impact} not as a
// dollar ALE. Documented in the slice's decisions log (D6).
//
// When a tenant ships FAIR-method risks with an `annualized_loss` field
// in residual_score, a future evaluator slice will swap to `SUM(residual_score->>'annualized_loss')`.
// The catalog metric's `unit: dollars_ale` is forward-looking; the v1
// numeric is the magnitude proxy and the dimensions field labels it.
type openRiskFinancialExposureEvaluator struct{ db tenantDB }

func (e *openRiskFinancialExposureEvaluator) Name() string {
	return "open_risk_financial_exposure"
}

func (e *openRiskFinancialExposureEvaluator) Compute(ctx context.Context) (Result, error) {
	// Only JSON numbers are scores, as for every other reader of these fields
	// (risk.ScoreValue): a string stored before #2490 is unscored, and casting
	// it would fail the evaluator.
	const query = `
		WITH open_risks AS (
			SELECT
				residual_score,
				COALESCE(
					jsonb_typeof(residual_score->'likelihood') = 'number'
					AND jsonb_typeof(residual_score->'impact') = 'number',
					false
				) AS scored
			FROM risks
			WHERE treatment <> 'accept'
			   OR acceptance_status IS DISTINCT FROM 'approved'
		)
		SELECT
			COALESCE(SUM(
				(residual_score->>'likelihood')::numeric * (residual_score->>'impact')::numeric
			) FILTER (WHERE scored), 0) AS magnitude_sum,
			COUNT(*) AS open_risks_count,
			COUNT(*) FILTER (WHERE scored) AS scored_risks_count
		FROM open_risks
	`
	var magnitude float64
	var count, scored int
	if err := e.db.scanRow(ctx, []any{&magnitude, &count, &scored}, query); err != nil {
		return Result{}, fmt.Errorf("open_risk_financial_exposure: query: %w", err)
	}
	return openRiskFinancialExposureResult(magnitude, count, scored), nil
}

// openRiskFinancialExposureResult marks the result empty when no open
// risk carries a residual likelihood and impact: the sum would be 0 for
// lack of inputs, not because exposure is nil.
func openRiskFinancialExposureResult(magnitude float64, count, scored int) Result {
	dims := map[string]string{
		"v1_proxy":         "likelihood_times_impact",
		"open_risks_count": fmt.Sprintf("%d", count),
	}
	if scored == 0 {
		return noData("No open risk has a residual score", dims)
	}
	return Result{Value: magnitude, Dimensions: dims}
}
