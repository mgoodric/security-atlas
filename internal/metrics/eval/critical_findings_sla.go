package eval

import (
	"context"
	"fmt"
	"time"
)

// criticalFindingsSLAEvaluator reports the fraction of P0/P1 audit findings
// closed inside their SLA window (#3385): 7 days for P0, 30 for P1, counted
// from when the finding note was created, by its current rating.
//
// A finding is a shared root audit note with scope_type 'finding'; its rating
// and close are audit_finding_events. The population is the findings that are
// open, or closed in the last 90 days. Of those, a P0/P1 finding is met
// (closed in time), missed (closed late, or open past the deadline) or pending
// (open, not yet due, and in neither count). Unrated findings are never met or
// missed. The closed_by_author detail counts the findings in the population
// that their own author closed.
type criticalFindingsSLAEvaluator struct {
	db tenantDB
	// asOf fixes the window's reference time for tests; nil is the database
	// clock. Windows are written in hours so the session TimeZone cannot move
	// them across a daylight saving change (#3278).
	asOf *time.Time
}

func (e *criticalFindingsSLAEvaluator) Name() string { return "critical_findings_sla" }

type slaCounts struct {
	findings int // open, or closed in the window
	unrated  int
	critical int // P0 or P1
	met      int
	missed   int
	byAuthor int // closed by the finding's own author
}

func (e *criticalFindingsSLAEvaluator) Compute(ctx context.Context) (Result, error) {
	const query = `
		WITH t AS (SELECT COALESCE($1::timestamptz, now()) AS now),
		findings AS (
			SELECT n.created_at, n.author_user_id,
				(SELECT ev.severity FROM audit_finding_events ev
				  WHERE ev.tenant_id = n.tenant_id AND ev.note_id = n.id
				    AND ev.kind = 'severity' AND ev.created_at <= t.now
				  ORDER BY ev.seq DESC LIMIT 1) AS severity,
				(SELECT ev.created_at FROM audit_finding_events ev
				  WHERE ev.tenant_id = n.tenant_id AND ev.note_id = n.id
				    AND ev.kind = 'closed' AND ev.created_at <= t.now) AS closed_at,
				(SELECT ev.actor FROM audit_finding_events ev
				  WHERE ev.tenant_id = n.tenant_id AND ev.note_id = n.id
				    AND ev.kind = 'closed' AND ev.created_at <= t.now) AS closed_by
			FROM audit_notes n, t
			WHERE n.scope_type = 'finding'
			  AND n.parent_note_id IS NULL
			  AND n.visibility = 'shared'
			  AND n.created_at <= t.now
		),
		judged AS (
			SELECT f.severity, f.closed_at, t.now,
				regexp_replace(f.closed_by, '^user:', '') = regexp_replace(f.author_user_id, '^user:', '') AS by_author,
				f.created_at + CASE f.severity
					WHEN 'P0' THEN INTERVAL '168 hours'
					WHEN 'P1' THEN INTERVAL '720 hours'
				END AS due
			FROM findings f, t
			WHERE f.closed_at IS NULL OR f.closed_at >= t.now - INTERVAL '2160 hours'
		)
		SELECT
			COUNT(*),
			COUNT(*) FILTER (WHERE severity IS NULL),
			COUNT(*) FILTER (WHERE due IS NOT NULL),
			COUNT(*) FILTER (WHERE closed_at <= due),
			COUNT(*) FILTER (WHERE closed_at > due OR (closed_at IS NULL AND now > due)),
			COUNT(*) FILTER (WHERE by_author)
		FROM judged
	`
	var c slaCounts
	if err := e.db.scanRow(ctx, []any{&c.findings, &c.unrated, &c.critical, &c.met, &c.missed, &c.byAuthor}, query, e.asOf); err != nil {
		return Result{}, fmt.Errorf("critical_findings_sla: query: %w", err)
	}
	return criticalFindingsSLAResult(c), nil
}

func criticalFindingsSLAResult(c slaCounts) Result {
	dims := map[string]string{
		"window_days":        "90",
		"findings_in_window": fmt.Sprintf("%d", c.findings),
		"unrated":            fmt.Sprintf("%d", c.unrated),
		"pending":            fmt.Sprintf("%d", c.critical-c.met-c.missed),
		"met":                fmt.Sprintf("%d", c.met),
		"missed":             fmt.Sprintf("%d", c.missed),
		"closed_by_author":   fmt.Sprintf("%d", c.byAuthor),
	}
	measured := c.met + c.missed
	switch {
	case c.findings == 0:
		return noData("No findings are open or were closed in the last 90 days", dims)
	case c.unrated == c.findings:
		return noData("No finding has a severity yet", dims)
	case c.critical == 0:
		return noData("No finding is rated P0 or P1", dims)
	case measured == 0:
		return noData("No P0 or P1 finding is closed or past its deadline yet", dims)
	}
	return Result{Value: float64(c.met) / float64(measured), Dimensions: dims}
}
