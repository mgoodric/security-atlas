package eval

import (
	"context"
	"fmt"

	"github.com/jackc/pgx/v5"

	"github.com/mgoodric/security-atlas/internal/db/dbx"
	"github.com/mgoodric/security-atlas/internal/risk"
)

// openRiskFinancialExposureEvaluator sums a unit-of-risk magnitude across
// open risks: status open, and every treatment except an approved acceptance.
// Untreated risks and acceptances pending sign-off stay open (#1746; the
// predicate mirrors risk.IsOpenTreatment). v1 proxy: each risk's residual on
// the 0..25 severity scale, read by risk.ScoreValue, so a residual the
// platform derived from linked controls counts like a hand-entered one.
// Documented in the slice's decisions log (D6).
//
// Two kinds of risk stay out of the sum: FAIR risks, whose residual is a
// dollar amount (risk.Monetary), and aggregated parents with open children,
// whose severity is rolled up from risks already in it.
type openRiskFinancialExposureEvaluator struct{ db tenantDB }

func (e *openRiskFinancialExposureEvaluator) Name() string {
	return "open_risk_financial_exposure"
}

func (e *openRiskFinancialExposureEvaluator) Compute(ctx context.Context) (Result, error) {
	const query = `
		SELECT
			r.methodology,
			r.residual_score,
			COALESCE(r.inherent_score ? 'severity_function', false) AND EXISTS (
				SELECT 1
				FROM risk_aggregations ra
				JOIN risks c ON c.tenant_id = ra.tenant_id AND c.id = ra.child_risk_id
				WHERE ra.tenant_id = r.tenant_id
				  AND ra.parent_risk_id = r.id
				  AND c.status = 'open'
			) AS rollup
		FROM risks r
		WHERE r.status = 'open'
		  AND (r.treatment <> 'accept' OR r.acceptance_status IS DISTINCT FROM 'approved')
	`
	var sum exposure
	if err := e.db.read(ctx, func(tx pgx.Tx) error {
		rows, err := tx.Query(ctx, query)
		if err != nil {
			return err
		}
		var (
			methodology dbx.RiskMethodology
			residual    []byte
			rollup      bool
		)
		_, err = pgx.ForEachRow(rows, []any{&methodology, &residual, &rollup}, func() error {
			sum.add(methodology, residual, rollup)
			return nil
		})
		return err
	}); err != nil {
		return Result{}, fmt.Errorf("open_risk_financial_exposure: query: %w", err)
	}
	return openRiskFinancialExposureResult(sum), nil
}

// exposure accumulates the open risks of one tenant.
type exposure struct {
	magnitude          float64
	open, scored, fair int
}

func (s *exposure) add(methodology dbx.RiskMethodology, residual []byte, rollup bool) {
	s.open++
	if risk.Monetary(methodology) {
		s.fair++
		return
	}
	if rollup {
		return
	}
	if v, ok := risk.ScoreValue(residual); ok {
		s.magnitude += v
		s.scored++
	}
}

// openRiskFinancialExposureResult marks the result empty when no open risk
// has a severity residual: the sum would be 0 for lack of inputs, not
// because exposure is nil.
func openRiskFinancialExposureResult(s exposure) Result {
	dims := map[string]string{
		"v1_proxy":            "residual_severity",
		"open_risks_count":    fmt.Sprintf("%d", s.open),
		"fair_risks_excluded": fmt.Sprintf("%d", s.fair),
	}
	if s.scored == 0 {
		return noData("No open risk has a residual severity score (FAIR dollar figures are not summed)", dims)
	}
	return Result{Value: s.magnitude, Dimensions: dims}
}
