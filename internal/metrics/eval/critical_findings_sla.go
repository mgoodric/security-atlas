package eval

import (
	"context"
	"fmt"
	"time"
)

// criticalFindingsSLAEvaluator is meant to report the fraction of critical
// audit findings closed inside their SLA window. audit_notes stores neither a
// severity nor a close time, so it cannot be measured and the evaluator always
// returns the empty marker (#2064), with the number of findings in the window
// as context. #3385 adds the two fields and the measurement.
type criticalFindingsSLAEvaluator struct {
	db tenantDB
	// asOf fixes the window's reference time for tests; nil is the database
	// clock. Windows are written in hours so the session TimeZone cannot move
	// them across a daylight saving change (#3278).
	asOf *time.Time
}

func (e *criticalFindingsSLAEvaluator) Name() string { return "critical_findings_sla" }

func (e *criticalFindingsSLAEvaluator) Compute(ctx context.Context) (Result, error) {
	// Count "finding"-scope audit_notes rows in the last 90 days.
	const query = `
		SELECT COUNT(*) FROM audit_notes
		WHERE scope_type = 'finding'
		  AND created_at >= COALESCE($1::timestamptz, now()) - INTERVAL '2160 hours'
	`
	var findings int
	if err := e.db.scanRow(ctx, []any{&findings}, query, e.asOf); err != nil {
		return Result{}, fmt.Errorf("critical_findings_sla: query: %w", err)
	}
	return criticalFindingsSLAResult(findings), nil
}

func criticalFindingsSLAResult(findings int) Result {
	dims := map[string]string{
		"window_days": "90",
		"v1_degraded": "no_severity_band_column",
	}
	if findings == 0 {
		return noData("No critical findings recorded in the last 90 days", dims)
	}
	dims["findings_in_window"] = fmt.Sprintf("%d", findings)
	return noData("Findings record no severity or close time, so the SLA cannot be measured", dims)
}
