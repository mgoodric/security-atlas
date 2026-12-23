package eval

import (
	"context"
	"fmt"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/mgoodric/security-atlas/internal/freshness"
	"github.com/mgoodric/security-atlas/internal/tenancy"
)

// auditReadinessScoreEvaluator computes a composite "are we ready?" score.
// v1 formula (simple, transparent, board-explainable):
//
//	(frameworks_with_open_audit_period / frameworks_in_scope) *
//	    (fresh_controls / all_controls)
//
// = the product of "has the period been opened for every framework" and
// "is the evidence fresh". Either factor missing knocks the score down.
//
// The freshness factor counts active control versions as freshness.Store.List
// does (#3360). A tenant with zero activated framework_scopes, or no freshness
// read-model rows, returns the empty marker (see noData).
//
// Schema note: `framework_scopes` carries `framework_version_id`, not
// `framework_id` — the framework id lives one hop away on
// `framework_versions` (slice 018 reshaped the table; ADR-0001). The
// lifecycle column is `state` (draft|review|approved|activated|superseded),
// so "in scope" is `state = 'activated'`, not the slice-002 `'active'`.
// The pre-fix query selected `framework_id` straight off `framework_scopes`
// and filtered on `'active'`, which errored 42703 on every scheduler tick.
//
// Note on canvas §8.4 freezing: this evaluator reads `audit_periods` but
// does NOT filter by frozen_at. The board-pack consumer reads the live
// audit_readiness value alongside the frozen-period snapshot's own
// dedicated read; mixing the two would conflate "ready now" with "was
// ready at frozen_at". Documented in the slice's decisions log (D5).
type auditReadinessScoreEvaluator struct{ pool *pgxpool.Pool }

func (e *auditReadinessScoreEvaluator) Name() string { return "audit_readiness_score" }

func (e *auditReadinessScoreEvaluator) Compute(ctx context.Context) (Result, error) {
	const query = `
		WITH frameworks AS (
			SELECT DISTINCT fv.framework_id
			FROM framework_scopes fs
			JOIN framework_versions fv ON fv.id = fs.framework_version_id
			WHERE fs.state = 'activated'
		),
		periods AS (
			SELECT DISTINCT fv.framework_id
			FROM audit_periods ap
			JOIN framework_versions fv ON fv.id = ap.framework_version_id
			WHERE ap.status IN ('open', 'fieldwork')
		)
		SELECT
			(SELECT COUNT(*) FROM frameworks)                                                    AS frameworks_total,
			(SELECT COUNT(*) FROM frameworks f WHERE EXISTS (SELECT 1 FROM periods p WHERE p.framework_id = f.framework_id)) AS frameworks_with_period
	`
	// The tenant GUC is set per transaction; a bare pool query on the app role
	// sees no rows.
	var fwTotal, fwWithPeriod int
	if err := pgx.BeginFunc(ctx, e.pool, func(tx pgx.Tx) error {
		if err := tenancy.ApplyTenant(ctx, tx); err != nil {
			return err
		}
		return tx.QueryRow(ctx, query).Scan(&fwTotal, &fwWithPeriod)
	}); err != nil {
		return Result{}, fmt.Errorf("audit_readiness_score: query: %w", err)
	}
	rows, err := freshness.NewStore(e.pool).List(ctx)
	if err != nil {
		return Result{}, fmt.Errorf("audit_readiness_score: %w", err)
	}
	frTotal, frFresh := freshness.Counts(rows)
	return auditReadinessScoreResult(fwTotal, fwWithPeriod, frTotal, frFresh), nil
}

// auditReadinessScoreResult needs both factors' inputs: with no activated
// framework scope, or no freshness rows to measure, the product is not a
// score of 0 but an absent measurement.
func auditReadinessScoreResult(fwTotal, fwWithPeriod, frTotal, frFresh int) Result {
	if fwTotal == 0 {
		return noData("No framework scope is activated", nil)
	}
	if frTotal == 0 {
		return noData("No evidence freshness recorded for any control", map[string]string{
			"frameworks_total":       fmt.Sprintf("%d", fwTotal),
			"frameworks_with_period": fmt.Sprintf("%d", fwWithPeriod),
		})
	}
	periodFactor := float64(fwWithPeriod) / float64(fwTotal)
	freshFactor := float64(frFresh) / float64(frTotal)
	return Result{
		Value: periodFactor * freshFactor,
		Dimensions: map[string]string{
			"frameworks_total":       fmt.Sprintf("%d", fwTotal),
			"frameworks_with_period": fmt.Sprintf("%d", fwWithPeriod),
			"freshness_total":        fmt.Sprintf("%d", frTotal),
			"freshness_fresh":        fmt.Sprintf("%d", frFresh),
		},
	}
}
