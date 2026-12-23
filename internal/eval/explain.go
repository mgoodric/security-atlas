package eval

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"sort"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/mgoodric/security-atlas/internal/db/dbx"
)

// QueryResultError is the QueryOutcome result of a query that could not be
// evaluated. It is not an evidence result and its error text is not kept.
const QueryResultError = "error"

// errRollback leaves Explain's transaction after a failed query, which may
// have left it unusable, without failing the call.
var errRollback = errors.New("eval: roll back explain")

// defaultExplainBudget bounds a whole Explain, pool wait and loading
// included. It stays inside the MCP client's 20s response-header timeout.
const defaultExplainBudget = 10 * time.Second

// MaxExplainRecords caps the records one Explanation lists.
const MaxExplainRecords = 50

// QueryOutcome is one declared evidence query's part in a control's result.
type QueryOutcome struct {
	EvidenceKind string // "" = the query reads every kind
	Language     string
	Result       string
	RecordCount  int // records in the window the query saw
}

// ExplainedRecord names one record the evaluation used. It carries no
// payload.
type ExplainedRecord struct {
	ID         string
	Kind       string
	Result     string
	ObservedAt time.Time
}

// Explanation is why a control evaluates as it does at one instant: the
// same records, window and queries computeRow uses, read back without
// writing anything.
type Explanation struct {
	EvaluatedAt    time.Time
	WindowStart    time.Time
	FreshnessClass string
	Freshness      string
	// Result is the recomputed result before any exception. It is "" when a
	// stored query cannot be evaluated (Unevaluable); Queries then ends with
	// that query, and later ones were not run.
	Result      string
	Unevaluable bool
	// Queries is empty when the control declares none: the result is then
	// the rollup of the records themselves.
	Queries []QueryOutcome
	// MissingKinds are declared evidence kinds with no record in the window.
	MissingKinds []string
	// LastStaleAt is the newest record's observed_at when the window holds
	// nothing but older records exist.
	LastStaleAt *time.Time
	// Records are the records used, failures first, at most
	// MaxExplainRecords of RecordTotal.
	Records     []ExplainedRecord
	RecordTotal int
}

// Explain reads back the evaluation of a control at evaluatedAt, the
// evaluated_at of a stored live evaluation. A zero evaluatedAt explains the
// control as of the database clock (a control never evaluated).
//
// Explain is served on a GET, so it is bounded: a query that fails or runs out
// of time, and a spent budget, give an Unevaluable explanation, not an error.
// A cancelled caller gets the error.
//
// Returns ErrControlNotFound when the control id does not resolve in-tenant.
func (e *Engine) Explain(caller context.Context, controlID uuid.UUID, evaluatedAt time.Time) (Explanation, error) {
	budget := e.explainBudget
	if budget == 0 {
		budget = defaultExplainBudget
	}
	ctx, cancel := context.WithTimeout(caller, budget)
	defer cancel()

	var out Explanation
	err := e.store.inTx(ctx, func(ctx context.Context, q *dbx.Queries, tx pgx.Tx, tenantID uuid.UUID) error {
		instant := evaluatedAt
		if instant.IsZero() {
			now, err := e.clock(ctx, q)
			if err != nil {
				return err
			}
			instant = now
		}
		instant = instant.UTC()
		meta, err := e.store.loadControl(ctx, q, tenantID, controlID)
		if errors.Is(err, ErrUnevaluable) {
			out = Explanation{EvaluatedAt: instant, Unevaluable: true}
			return nil
		}
		if err != nil {
			return err
		}
		// The live run's read: every record, then the ingested_at horizon.
		maxAge, _ := freshnessMaxAge(meta.freshnessClass)
		records, err := e.store.loadEvidence(ctx, q, tenantID, controlID, controlID.String(), FarFuture, instant.Add(-maxAge))
		if err != nil {
			return err
		}
		records = ingestedBy(records, instant)

		inWindow := inWindowRecords(records, meta.freshnessClass, instant)
		winners := latestAttestationWins(inWindow)
		out = Explanation{
			EvaluatedAt:    instant,
			WindowStart:    instant.Add(-maxAge),
			FreshnessClass: meta.freshnessClass,
			Freshness:      computeFreshness(records, meta.freshnessClass, instant),
			MissingKinds:   missingKinds(meta.queries, inWindow),
		}
		if len(inWindow) == 0 && len(records) > 0 {
			t := latestObservedAt(records).UTC()
			out.LastStaleAt = &t
		}
		out.Records, out.RecordTotal = explainedRecords(usedRecords(meta.queries, winners), MaxExplainRecords)

		// Queries run last: a SQL query that errors aborts the transaction.
		var results []inWindowRecord
		for _, query := range meta.queries {
			res, err := e.runQuery(ctx, tx, meta, query, winners, instant)
			if err != nil {
				// A compile error, a runtime error and a timeout all leave
				// "why" answerable from what is already read. A cancelled
				// caller does not.
				if caller.Err() != nil {
					return err
				}
				// The response drops the error text, so this is its record.
				slog.WarnContext(caller, "eval: explain query", "control_id", controlID, "tenant", tenantID,
					"language", query.Language, "evidence_kind", query.EvidenceKind, "err", err.Error())
				out.Unevaluable = true
				out.Queries = append(out.Queries, QueryOutcome{
					EvidenceKind: query.EvidenceKind,
					Language:     query.Language,
					Result:       QueryResultError,
					RecordCount:  len(recordsOfKind(winners, query.EvidenceKind, false)),
				})
				return errRollback
			}
			results = append(results, inWindowRecord{result: res})
			out.Queries = append(out.Queries, QueryOutcome{
				EvidenceKind: query.EvidenceKind,
				Language:     query.Language,
				Result:       res,
				RecordCount:  len(recordsOfKind(winners, query.EvidenceKind, false)),
			})
		}
		switch {
		case out.Freshness == FreshnessNoEvidence:
			out.Result = ResultInconclusive
		case len(meta.queries) == 0:
			out.Result = computeResult(winners)
		default:
			out.Result = computeResult(results)
		}
		return nil
	})
	if err != nil && !errors.Is(err, errRollback) {
		if caller.Err() == nil && ctx.Err() != nil {
			slog.WarnContext(caller, "eval: explain budget spent", "control_id", controlID, "budget", budget, "err", err.Error())
			if out.EvaluatedAt.IsZero() {
				out.EvaluatedAt = evaluatedAt
			}
			out.Unevaluable, out.Result = true, ""
			return out, nil
		}
		return Explanation{}, fmt.Errorf("explain control %s: %w", controlID, err)
	}
	return out, nil
}

func missingKinds(queries []evidenceQueryManifest, inWindow []inWindowRecord) []string {
	var out []string
	seen := map[string]bool{}
	for _, q := range queries {
		if q.EvidenceKind == "" || seen[q.EvidenceKind] {
			continue
		}
		seen[q.EvidenceKind] = true
		if len(recordsOfKind(inWindow, q.EvidenceKind, false)) == 0 {
			out = append(out, q.EvidenceKind)
		}
	}
	return out
}

// usedRecords keeps the records at least one query saw; with no query, all.
func usedRecords(queries []evidenceQueryManifest, records []inWindowRecord) []inWindowRecord {
	if len(queries) == 0 {
		return records
	}
	out := make([]inWindowRecord, 0, len(records))
	for _, r := range records {
		for _, q := range queries {
			if q.EvidenceKind == "" || q.EvidenceKind == r.kind {
				out = append(out, r)
				break
			}
		}
	}
	return out
}

var explainResultOrder = map[string]int{ResultFail: 0, ResultInconclusive: 1}

// explainedRecords orders failures, then inconclusive, then the rest, each
// newest first, and caps the list. It returns the uncapped count too.
func explainedRecords(records []inWindowRecord, limit int) ([]ExplainedRecord, int) {
	rank := func(result string) int {
		if n, ok := explainResultOrder[result]; ok {
			return n
		}
		return len(explainResultOrder)
	}
	sorted := append([]inWindowRecord(nil), records...)
	sort.SliceStable(sorted, func(i, j int) bool {
		if a, b := rank(sorted[i].result), rank(sorted[j].result); a != b {
			return a < b
		}
		return sorted[i].observedAt.After(sorted[j].observedAt)
	})
	out := make([]ExplainedRecord, 0, min(len(sorted), limit))
	for _, r := range sorted[:min(len(sorted), limit)] {
		out = append(out, ExplainedRecord{ID: r.id, Kind: r.kind, Result: r.result, ObservedAt: r.observedAt.UTC()})
	}
	return out, len(sorted)
}
