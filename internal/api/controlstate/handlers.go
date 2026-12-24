// Package controlstate serves the slice-012 control state evaluation HTTP
// API. Routes (appended onto the platform root router by httpserver.go):
//
//	GET /v1/controls/{id}/state          AC-1: current evaluated state
//	GET /v1/controls/{id}/effectiveness  AC-6: rolling 30-day pass rate
//
// Both endpoints are reads over the control_evaluations ledger — a GET
// never records an evaluation (the engine's NATS consumer + scheduler own
// that) and never has a write side-effect. ?include=explanation (#3227) does
// run the control's evidence queries to say why, and writes nothing. The handlers run with the tenant
// set by upstream auth middleware; the eval.Engine opens its own per-call
// transaction and applies the tenant GUC so RLS is enforced.
package controlstate

import (
	"context"
	"net/http"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"

	"github.com/mgoodric/security-atlas/internal/api/httperr"
	"github.com/mgoodric/security-atlas/internal/api/httpresp"
	"github.com/mgoodric/security-atlas/internal/api/ratelimit"
	"github.com/mgoodric/security-atlas/internal/eval"
	"github.com/mgoodric/security-atlas/internal/tenancy"
)

// controlEvaluator is the two-method read seam the State + Effectiveness
// (GET /v1/controls/{id}/{state,effectiveness}) paths read through (slice
// 412, contract-tier tail rollout — mirrors the slice-411 auditperiods
// list-only / controldetail per-route seam). It carries JUST the two read
// methods those routes need — deliberately narrow (slice 409 D1 / slice 411
// D2: the seam is sized to the routes it serves, not the wider engine
// surface). The contract-tier recorder (handler_contract_test.go) injects a
// fixed-row stub satisfying this seam so the two wire shapes record on the
// plain `go test ./...` unit surface with no Postgres pool (ADR-0007 /
// P0-409-1). The production *eval.Engine satisfies it verbatim; the seam is
// unexported and New(*eval.Engine) is unchanged (P0-409-2).
type controlEvaluator interface {
	ControlState(ctx context.Context, controlID uuid.UUID, scopePredicate string, asOf time.Time) ([]eval.State, error)
	Effectiveness(ctx context.Context, controlID uuid.UUID) (eval.Effectiveness, error)
}

// Handler bundles the slice-012 read routes over a single eval.Engine.
//
// evaluator is the slice-412 two-method read seam the State/Effectiveness
// paths read through; New points it at the engine, so production behavior is
// identical. Both routes in this package read through the seam, so the
// concrete *eval.Engine is not retained on the struct — unlike the
// auditperiods/controldetail handlers (slice 411), whose other routes keep the
// concrete store.
type Handler struct {
	evaluator controlEvaluator
	explainer controlExplainer
	// failures reads whether the latest live evaluation failed (#3263).
	failures failureReader
	// explaining caps concurrent ?include=explanation reads, per principal
	// and in all.
	explaining inFlight
}

// failureReader is the read seam of evaluation_failure (#3263).
type failureReader interface {
	EvaluationFailure(ctx context.Context, controlID uuid.UUID) (*eval.Failure, error)
}

// controlExplainer is the read seam of ?include=explanation (#3227).
type controlExplainer interface {
	Explain(ctx context.Context, controlID uuid.UUID, evaluatedAt time.Time) (eval.Explanation, error)
}

// New constructs a Handler. The slice-412 read seam (evaluator) is wired to
// the engine — the public signature is unchanged (P0-409-2).
func New(engine *eval.Engine) *Handler {
	h := &Handler{evaluator: engine, explainer: engine, failures: engine}
	h.explaining.limit = explainTotal(engine.PoolSize())
	return h
}

// newHandlerWithEvaluator constructs a Handler whose State/Effectiveness paths
// read through an arbitrary read seam. It exists ONLY for the slice-412
// contract recorder, which injects a fixed-row stub so the two wire shapes
// record with no Postgres pool. Unexported — not part of the public surface.
func newHandlerWithEvaluator(evaluator controlEvaluator) *Handler {
	return &Handler{evaluator: evaluator}
}

// ----- wire shapes -----

// stateWire is the AC-1 response shape for one (control, scope_cell).
type stateWire struct {
	ScopeCellID           *string `json:"scope_cell_id"`
	Result                string  `json:"result"`
	FreshnessStatus       string  `json:"freshness_status"`
	EvidenceCountInWindow int     `json:"evidence_count_in_window"`
	LastObservedAt        *string `json:"last_observed_at"`
	EvaluatedAt           string  `json:"evaluated_at"`
	FreshnessClass        string  `json:"freshness_class"`
	Trigger               string  `json:"trigger"`
	// InconclusiveSince is present when result is inconclusive: the first
	// evaluation of the cell's current inconclusive run (#2915).
	InconclusiveSince *string `json:"inconclusive_since,omitempty"`
}

func stateWireFrom(s eval.State) stateWire {
	w := stateWire{
		Result:                s.Result,
		FreshnessStatus:       s.FreshnessStatus,
		EvidenceCountInWindow: s.EvidenceCountInWindow,
		FreshnessClass:        s.FreshnessClass,
		Trigger:               s.Trigger,
		EvaluatedAt:           s.EvaluatedAt.UTC().Format(time.RFC3339Nano),
	}
	if s.ScopeCellID != nil {
		id := s.ScopeCellID.String()
		w.ScopeCellID = &id
	}
	if s.LastObservedAt != nil {
		t := s.LastObservedAt.UTC().Format(time.RFC3339Nano)
		w.LastObservedAt = &t
	}
	if s.InconclusiveSince != nil {
		t := s.InconclusiveSince.UTC().Format(time.RFC3339Nano)
		w.InconclusiveSince = &t
	}
	return w
}

// State handles GET /v1/controls/{id}/state.
//
// Query params:
//   - ?scope=<predicate>  slice-017 JSON-AST predicate; narrows the result
//     to the cells the predicate resolves to. Omit for all cells.
//   - ?as-of=<RFC3339>    point-in-time horizon; the latest evaluation row
//     at or before this instant is returned. Omit for live (latest) state.
//   - ?include=explanation (#3227) adds why the control evaluates as it
//     does: the queries, what is missing and, for a caller who may read a
//     control's evidence, the records used.
//
// evaluation_failure ({reason, message, failed_at, failing_since}) is present
// while the control's latest live evaluation failed or timed out (#3263);
// states then still hold the last good ones.
//
// The AC-1 contract: the response carries {result, evidence_count_in_window,
// freshness_status, last_observed_at} per scope cell.
func (h *Handler) State(w http.ResponseWriter, r *http.Request) {
	ctx, ok := tenantContext(r)
	if !ok {
		httpresp.WriteError(w, http.StatusUnauthorized, "tenant context missing")
		return
	}
	controlID, err := uuid.Parse(chi.URLParam(r, "id"))
	if err != nil {
		httpresp.WriteError(w, http.StatusBadRequest, "control id must be a uuid")
		return
	}

	scopePredicate := r.URL.Query().Get("scope")
	asOf := eval.FarFuture
	if raw := r.URL.Query().Get("as-of"); raw != "" {
		ts, perr := time.Parse(time.RFC3339, raw)
		if perr != nil {
			httpresp.WriteError(w, http.StatusBadRequest, "as-of must be an RFC3339 timestamp")
			return
		}
		asOf = ts.UTC()
	}

	states, err := h.evaluator.ControlState(ctx, controlID, scopePredicate, asOf)
	if err != nil {
		writeStateErr(w, r, err)
		return
	}

	out := make([]stateWire, len(states))
	for i, s := range states {
		out[i] = stateWireFrom(s)
	}
	body := map[string]any{
		"control_id": controlID.String(),
		"states":     out,
		"count":      len(out),
	}
	// #3263: the failure sits beside states, not in them: a control whose
	// every evaluation failed has no state. It is about now, so an as-of
	// read omits it.
	if h.failures != nil && asOf.Equal(eval.FarFuture) {
		failure, err := h.failures.EvaluationFailure(ctx, controlID)
		if err != nil {
			writeStateErr(w, r, err)
			return
		}
		if failure != nil {
			body["evaluation_failure"] = failure
		}
	}
	if r.URL.Query().Get("include") == "explanation" && h.explainer != nil {
		var evaluatedAt time.Time
		for _, s := range states {
			if s.EvaluatedAt.After(evaluatedAt) {
				evaluatedAt = s.EvaluatedAt
			}
		}
		release, ok := h.explaining.acquire(explainKey(ctx))
		if !ok {
			ratelimit.SetRetryAfter(w, 1)
			httpresp.WriteError(w, http.StatusTooManyRequests, "too many explanations at once; retry shortly")
			return
		}
		defer release()
		exp, err := h.explainer.Explain(ctx, controlID, evaluatedAt)
		if err != nil {
			writeStateErr(w, r, err)
			return
		}
		body["explanation"] = explanationWireFrom(exp, !evaluatedAt.IsZero(), readsControlEvidence(r))
	}
	httpresp.WriteJSON(w, http.StatusOK, body)

}

// effectivenessWire is the AC-6 response shape.
type effectivenessWire struct {
	ControlID   string  `json:"control_id"`
	PassRate    float64 `json:"pass_rate"`
	PassCount   int     `json:"pass_count"`
	TotalCount  int     `json:"total_count"`
	WindowStart string  `json:"window_start"`
	WindowEnd   string  `json:"window_end"`
}

// Effectiveness handles GET /v1/controls/{id}/effectiveness — AC-6's rolling
// 30-day pass rate (the canvas §6.2 operational_score that slice 020's risk
// residual derivation consumes).
func (h *Handler) Effectiveness(w http.ResponseWriter, r *http.Request) {
	ctx, ok := tenantContext(r)
	if !ok {
		httpresp.WriteError(w, http.StatusUnauthorized, "tenant context missing")
		return
	}
	controlID, err := uuid.Parse(chi.URLParam(r, "id"))
	if err != nil {
		httpresp.WriteError(w, http.StatusBadRequest, "control id must be a uuid")
		return
	}

	eff, err := h.evaluator.Effectiveness(ctx, controlID)
	if err != nil {
		writeStateErr(w, r, err)
		return
	}
	httpresp.WriteJSON(w, http.StatusOK, effectivenessWire{
		ControlID:   eff.ControlID.String(),
		PassRate:    eff.PassRate,
		PassCount:   eff.PassCount,
		TotalCount:  eff.TotalCount,
		WindowStart: eff.WindowStart.UTC().Format(time.RFC3339Nano),
		WindowEnd:   eff.WindowEnd.UTC().Format(time.RFC3339Nano),
	})

}

// ----- helpers -----

// tenantContext confirms the upstream tenancy middleware lifted a tenant id
// onto the request context (slice 033). Absent it, the request is
// unauthenticated.
func tenantContext(r *http.Request) (context.Context, bool) {
	if _, err := tenancy.TenantFromContext(r.Context()); err != nil {
		return nil, false
	}
	return r.Context(), true
}

// writeStateErr maps an engine error to an HTTP status. ErrControlNotFound /
// pgx.ErrNoRows → 404; a malformed scope predicate → 400; everything else →
// 500.
func writeStateErr(w http.ResponseWriter, r *http.Request, err error) {
	switch {
	case eval.IsNotFound(err):
		httpresp.WriteError(w, http.StatusNotFound, "control not found")
	case eval.IsBadScopePredicate(err):
		httpresp.WriteError(w, http.StatusBadRequest, "scope predicate is malformed: "+err.Error())
	default:
		httperr.WriteInternal(w, r, "controlstate", err)
	}
}
