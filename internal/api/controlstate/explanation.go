package controlstate

import (
	"net/http"
	"time"

	"github.com/mgoodric/security-atlas/internal/api/authctx"
	"github.com/mgoodric/security-atlas/internal/authz"
	"github.com/mgoodric/security-atlas/internal/eval"
)

type queryOutcomeWire struct {
	EvidenceKind string `json:"evidence_kind"`
	Language     string `json:"language"`
	Result       string `json:"result"`
	RecordCount  int    `json:"record_count"`
}

type explainedRecordWire struct {
	EvidenceID   string `json:"evidence_id"`
	EvidenceKind string `json:"evidence_kind"`
	Result       string `json:"result"`
	ObservedAt   string `json:"observed_at"`
}

// explanationWire is the ?include=explanation shape (#3227). It never
// carries a payload or a query's text.
type explanationWire struct {
	Evaluated      bool   `json:"evaluated"`
	AsOf           string `json:"as_of,omitempty"`
	WindowStart    string `json:"window_start,omitempty"`
	FreshnessClass string `json:"freshness_class"`
	Freshness      string `json:"freshness_status"`
	// RecomputedResult is the result before any exception, recomputed from
	// the records below. The stored state stays authoritative.
	RecomputedResult string             `json:"recomputed_result"`
	Unevaluable      bool               `json:"unevaluable"`
	Queries          []queryOutcomeWire `json:"queries"`
	MissingKinds     []string           `json:"missing_evidence_kinds"`
	LastStaleAt      *string            `json:"last_stale_observed_at"`
	RecordTotal      int                `json:"record_total"`
	// RecordsWithheld is true when the caller's role does not read a
	// control's evidence; Records is then empty.
	RecordsWithheld bool                  `json:"records_withheld"`
	Records         []explainedRecordWire `json:"records"`
	Truncated       bool                  `json:"truncated"`
}

// readsControlEvidence is the rule GET /v1/evidence?control_id= applies for
// an unscoped read (controldetail.readsUnscopedEvidence). A viewer reads a
// control's state but not its evidence, and an auditor reads evidence only
// inside an assigned period.
func readsControlEvidence(r *http.Request) bool {
	c, ok := authctx.CredentialFromContext(r.Context())
	return ok && (authz.IsTenantApprover(c) || authz.IsTenantControlOwner(c))
}

func explanationWireFrom(e eval.Explanation, evaluated, withRecords bool) explanationWire {
	stamp := func(t time.Time) string { return t.UTC().Format(time.RFC3339Nano) }
	w := explanationWire{
		Evaluated:        evaluated,
		FreshnessClass:   e.FreshnessClass,
		Freshness:        e.Freshness,
		RecomputedResult: e.Result,
		Unevaluable:      e.Unevaluable,
		Queries:          make([]queryOutcomeWire, 0, len(e.Queries)),
		MissingKinds:     append([]string{}, e.MissingKinds...),
		RecordTotal:      e.RecordTotal,
		RecordsWithheld:  !withRecords,
		Records:          []explainedRecordWire{},
	}
	// Zero when the budget was spent before the database clock was read.
	if !e.EvaluatedAt.IsZero() {
		w.AsOf = stamp(e.EvaluatedAt)
	}
	if !e.WindowStart.IsZero() {
		w.WindowStart = stamp(e.WindowStart)
	}
	if e.LastStaleAt != nil {
		s := stamp(*e.LastStaleAt)
		w.LastStaleAt = &s
	}
	for _, q := range e.Queries {
		w.Queries = append(w.Queries, queryOutcomeWire(q))
	}
	if !withRecords {
		return w
	}
	for _, rec := range e.Records {
		w.Records = append(w.Records, explainedRecordWire{
			EvidenceID:   rec.ID,
			EvidenceKind: rec.Kind,
			Result:       rec.Result,
			ObservedAt:   stamp(rec.ObservedAt),
		})
	}
	w.Truncated = e.RecordTotal > len(e.Records)
	return w
}
