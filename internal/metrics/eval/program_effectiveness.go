package eval

import (
	"context"
	"fmt"
)

// programEffectivenessEvaluator computes the program-effectiveness
// percentage as the fraction of the latest control_evaluations rows
// (one row per (control_id, scope_cell_id)) whose result = 'pass'. The
// "weighted by risk linkage residual" extension lives in a follow-on
// (the cross-table aggregation needs a sql query that doesn't exist
// yet); the v1 numerator/denominator is the direct pass-rate read.
type programEffectivenessEvaluator struct{ db tenantDB }

func (e *programEffectivenessEvaluator) Name() string { return "program_effectiveness" }

func (e *programEffectivenessEvaluator) Compute(ctx context.Context) (Result, error) {
	// The latest evaluation per (control, scope_cell) of each active control
	// version: a superseded version's results stay in the ledger but no longer
	// describe the program. Only the cells of a control's latest run count,
	// because a run writes one row per cell the control applies to then, so a
	// cell that stopped applying has no row in it (#2688). A replay of an
	// earlier instant (evaluated_as_of set) is not live state (#3071). A cell
	// the control does not apply to ('na') is in neither count (#3385).
	const query = `
		WITH latest_run AS (
			SELECT DISTINCT ON (ce.control_id) ce.control_id, ce.eval_run_id
			FROM control_evaluations ce
			JOIN controls c ON c.tenant_id = ce.tenant_id AND c.id = ce.control_id
			WHERE c.superseded_by IS NULL
			  AND ce.evaluated_as_of IS NULL
			ORDER BY ce.control_id, ce.evaluated_at DESC, ce.created_at DESC
		),
		latest AS (
			SELECT DISTINCT ON (ce.control_id, ce.scope_cell_id) ce.result
			FROM control_evaluations ce
			JOIN latest_run lr
			  ON lr.control_id = ce.control_id AND lr.eval_run_id = ce.eval_run_id
			WHERE ce.evaluated_as_of IS NULL
			ORDER BY ce.control_id, ce.scope_cell_id, ce.evaluated_at DESC, ce.created_at DESC
		)
		SELECT
			COUNT(*) FILTER (WHERE result <> 'na')      AS total,
			COUNT(*) FILTER (WHERE result = 'pass')     AS passing
		FROM latest
	`
	var total, passing int
	if err := e.db.scanRow(ctx, []any{&total, &passing}, query); err != nil {
		return Result{}, fmt.Errorf("program_effectiveness: query: %w", err)
	}
	return programEffectivenessResult(total, passing), nil
}

func programEffectivenessResult(total, passing int) Result {
	if total == 0 {
		return noData("No applicable control evaluations recorded", nil)
	}
	return Result{
		Value:      float64(passing) / float64(total),
		Dimensions: map[string]string{"sample": "all_controls"},
	}
}
