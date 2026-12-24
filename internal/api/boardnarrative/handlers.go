// Package boardnarrative wires the slice-440 board-narrative AI v0 HTTP
// surface: generate a cited, numeric-verified, shape-and-tone-enforced DRAFT of
// the control-coverage-summary section, and approve it one click at a time.
//
// Routes (registered onto the platform root chi router by httpserver.go via the
// Mount-append convention — chi rejects two Mounts at "/"):
//
//	POST /v1/board/narrative/generate   generate the coverage-section DRAFT
//	POST /v1/board/narrative/approve    one-click approve a section (records approver)
//	GET  /v1/board/narrative            stored sections of a period (#3440)
//	POST /v1/board/narrative/reject     delete an unapproved draft (#3440)
//
// Generate, approve and reject are ROLE-GATED: board narratives are a tenant admin
// capability (AC-11, threat-model S; authz.IsTenantAdmin, the role set
// OPA admits on "board", #2428). A bare read role cannot
// generate a draft that becomes a board-facing artifact, nor approve one.
//
// The constitutional invariants (no fabricated coverage, no fabricated numbers,
// no cross-tenant bleed, one-click approval, local-only) are enforced by the
// boardnarrative.Service + the DB layer; this handler is the thin role-gated
// HTTP edge.
package boardnarrative

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"

	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"

	"github.com/mgoodric/security-atlas/internal/api/authctx"
	"github.com/mgoodric/security-atlas/internal/api/credstore"
	"github.com/mgoodric/security-atlas/internal/api/httperr"
	"github.com/mgoodric/security-atlas/internal/api/httpresp"
	"github.com/mgoodric/security-atlas/internal/approvalreset"
	"github.com/mgoodric/security-atlas/internal/authz"
	"github.com/mgoodric/security-atlas/internal/boardnarrative"
	"github.com/mgoodric/security-atlas/internal/tenancy"
)

// Handler serves the board-narrative AI routes over a boardnarrative.Service.
type Handler struct {
	svc     *boardnarrative.Service
	records *boardnarrative.Store
}

// New constructs a Handler. A nil service is tolerated (the routes return 409)
// so a deployment without AI-assist enabled still mounts cleanly.
func New(svc *boardnarrative.Service) *Handler {
	return &Handler{svc: svc}
}

// RegisterRoutes appends the board-narrative AI routes onto the supplied chi
// router (the Mount-append convention — chi panics on duplicate Mount at "/").
func (h *Handler) RegisterRoutes(r chi.Router) {
	r.Get("/v1/board/narrative", h.List)
	r.Post("/v1/board/narrative/reject", h.Reject)
	r.Post("/v1/board/narrative/generate", h.Generate)
	r.Post("/v1/board/narrative/generate-all", h.GenerateAll)
	r.Post("/v1/board/narrative/approve", h.Approve)
}

type generateRequest struct {
	PeriodEnd string `json:"period_end"`
	// Section optionally selects ONE AI-drafted section to (re)generate
	// (slice 501). Empty means the slice-440 default (control_coverage_summary)
	// so existing callers are unchanged.
	Section string `json:"section,omitempty"`
}

// Generate produces a validated, cited DRAFT of the control-coverage-summary
// section. The draft is persisted ai_assisted=TRUE, human_approved=FALSE (NOT a
// board-binding artifact; not approved). The four guardrail gates (citation /
// numeric / shape / tone) are enforced server-side BEFORE this returns a draft;
// a suppressed result carries a fixed reason and persists nothing (P0-440-4).
func (h *Handler) Generate(w http.ResponseWriter, r *http.Request) {
	ctx, cred, ok := h.tenantCred(r)
	if !ok {
		httpresp.WriteError(w, http.StatusUnauthorized, "tenant context missing")
		return
	}
	if !authz.IsTenantAdmin(cred) {
		httpresp.WriteError(w, http.StatusForbidden, "admin role required to generate a board-narrative section")
		return
	}
	if h.svc == nil {
		httpresp.WriteFeatureNotEnabled(w, "board-narrative AI is not enabled on this deployment")
		return
	}
	var req generateRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		httpresp.WriteError(w, http.StatusBadRequest, "request body must be JSON")
		return
	}
	if req.PeriodEnd == "" {
		httpresp.WriteError(w, http.StatusBadRequest, "period_end is required (YYYY-MM-DD)")
		return
	}
	params := boardnarrative.GenerateParams{PeriodEnd: req.PeriodEnd, AuthoredBy: cred.ID}
	section := boardnarrative.SectionControlCoverage
	if req.Section != "" {
		section = boardnarrative.SectionKey(req.Section)
	}
	out, err := h.svc.GenerateSection(ctx, section, params)
	if err != nil {
		switch {
		case errors.Is(err, boardnarrative.ErrUnknownSection):
			httpresp.WriteError(w, http.StatusBadRequest, "unknown board-narrative section")
		case errors.Is(err, boardnarrative.ErrNoBriefData):
			httpresp.WriteError(w, http.StatusUnprocessableEntity, "no program posture data to summarize for this period")
		default:
			httperr.WriteInternal(w, r, "board-narrative", err)
		}
		return
	}
	httpresp.WriteJSON(w, http.StatusOK, out)
}

// GenerateAll drafts the FULL multi-section narrative for the period (slice
// 501): every AI-drafted section runs its independent four-gate pipeline and is
// returned as its own SectionResult (Drafted | Suppressed). A suppressed section
// persists nothing and carries a fixed reason; the operator approves the drafted
// sections one click at a time and regenerates the suppressed ones. The board
// pack ships only approved sections (the assembly excludes the rest).
func (h *Handler) GenerateAll(w http.ResponseWriter, r *http.Request) {
	ctx, cred, ok := h.tenantCred(r)
	if !ok {
		httpresp.WriteError(w, http.StatusUnauthorized, "tenant context missing")
		return
	}
	if !authz.IsTenantAdmin(cred) {
		httpresp.WriteError(w, http.StatusForbidden, "admin role required to generate a board-narrative section")
		return
	}
	if h.svc == nil {
		httpresp.WriteFeatureNotEnabled(w, "board-narrative AI is not enabled on this deployment")
		return
	}
	var req generateRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		httpresp.WriteError(w, http.StatusBadRequest, "request body must be JSON")
		return
	}
	if req.PeriodEnd == "" {
		httpresp.WriteError(w, http.StatusBadRequest, "period_end is required (YYYY-MM-DD)")
		return
	}
	out, err := h.svc.GenerateAll(ctx, boardnarrative.GenerateParams{
		PeriodEnd:  req.PeriodEnd,
		AuthoredBy: cred.ID,
	})
	if err != nil {
		if errors.Is(err, boardnarrative.ErrNoBriefData) {
			httpresp.WriteError(w, http.StatusUnprocessableEntity, "no program posture data to summarize for this period")
			return
		}
		httperr.WriteInternal(w, r, "board-narrative", err)
		return
	}
	httpresp.WriteJSON(w, http.StatusOK, map[string]any{"sections": out})
}

type approveRequest struct {
	RecordID  string `json:"record_id"`
	FinalText string `json:"final_text"`
	// ContentHash is the hash of the section the approver was shown.
	ContentHash string `json:"content_hash"`
}

// Approve is the one-click human approval of a section draft (guardrail 2 —
// per section). It records the approver + flips human_approved=TRUE; the
// operator's edited final text is what ships into the board pack. There is NO
// auto-approve path — this endpoint is the ONLY way an AI-drafted section
// becomes approved. The DB CHECK makes human_approved=TRUE without a
// human_approver impossible (P0-440-2).
func (h *Handler) Approve(w http.ResponseWriter, r *http.Request) {
	ctx, cred, ok := h.tenantCred(r)
	if !ok {
		httpresp.WriteError(w, http.StatusUnauthorized, "tenant context missing")
		return
	}
	if !authz.IsTenantAdmin(cred) {
		httpresp.WriteError(w, http.StatusForbidden, "admin role required to approve a board-narrative section")
		return
	}
	if h.svc == nil {
		httpresp.WriteFeatureNotEnabled(w, "board-narrative AI is not enabled on this deployment")
		return
	}
	var req approveRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		httpresp.WriteError(w, http.StatusBadRequest, "request body must be JSON")
		return
	}
	recordID, err := uuid.Parse(req.RecordID)
	if err != nil {
		httpresp.WriteError(w, http.StatusBadRequest, "record_id must be a uuid")
		return
	}
	approved, err := h.svc.Approve(ctx, boardnarrative.ApproveParams{
		RecordID:  recordID,
		FinalText: req.FinalText,
		// The approver is the authenticated credential — NEVER client-supplied
		// (a caller cannot approve "as" someone else).
		Approver:    credstore.PrincipalOf(cred),
		ContentHash: req.ContentHash,
	})
	if err != nil {
		var refused *boardnarrative.UnapprovableError
		switch {
		case errors.Is(err, approvalreset.ErrContentChanged):
			httpresp.WriteError(w, http.StatusConflict, err.Error())
		case errors.As(err, &refused):
			httpresp.WriteError(w, http.StatusUnprocessableEntity, refused.Error())
		case errors.Is(err, boardnarrative.ErrNoBriefData):
			httpresp.WriteError(w, http.StatusUnprocessableEntity, "no program posture data to check this period's figures against")
		case errors.Is(err, boardnarrative.ErrApproverRequired):
			httpresp.WriteError(w, http.StatusBadRequest, "approver is required")
		case errors.Is(err, boardnarrative.ErrRecordNotFound):
			httpresp.WriteError(w, http.StatusNotFound, "board-narrative section not found")
		default:
			httperr.WriteInternal(w, r, "board-narrative", err)
		}
		return
	}
	httpresp.WriteJSON(w, http.StatusOK, approved)
}

// tenantCred resolves the tenant context + the authenticated credential. Both
// must be present for the role-gated AI routes. Mirrors
// questionnaires.Handler.tenantCred.
func (h *Handler) tenantCred(r *http.Request) (context.Context, credstore.Credential, bool) {
	if _, err := tenancy.TenantFromContext(r.Context()); err != nil {
		return nil, credstore.Credential{}, false
	}
	c, found := authctx.CredentialFromContext(r.Context())
	if !found || c.TenantID == "" {
		return nil, credstore.Credential{}, false
	}
	return approvalreset.WithActor(r.Context(), credstore.PrincipalOf(c)), c, true
}
