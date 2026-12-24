package boardnarrative

// #3440 — read and reject routes behind the narrative page.

import (
	"encoding/json"
	"errors"
	"net/http"
	"time"

	"github.com/google/uuid"

	"github.com/mgoodric/security-atlas/internal/api/credstore"
	"github.com/mgoodric/security-atlas/internal/api/httperr"
	"github.com/mgoodric/security-atlas/internal/api/httpresp"
	"github.com/mgoodric/security-atlas/internal/authz"
	"github.com/mgoodric/security-atlas/internal/boardnarrative"
)

// WithRecords supplies the stored-section reads and the reject. Without it the
// two routes answer as a deployment without AI-assist does.
func (h *Handler) WithRecords(s *boardnarrative.Store) *Handler {
	h.records = s
	return h
}

// List returns the period's stored sections. It reads only: nothing is
// generated. A tenant admin sees every section; any other caller OPA admits
// to "board" sees the approved ones, without the model draft.
func (h *Handler) List(w http.ResponseWriter, r *http.Request) {
	ctx, cred, ok := h.tenantCred(r)
	if !ok {
		httpresp.WriteError(w, http.StatusUnauthorized, "tenant context missing")
		return
	}
	if h.records == nil {
		httpresp.WriteFeatureNotEnabled(w, "board-narrative AI is not enabled on this deployment")
		return
	}
	periodEnd := r.URL.Query().Get("period_end")
	if _, err := time.Parse(time.DateOnly, periodEnd); err != nil {
		httpresp.WriteError(w, http.StatusBadRequest, "period_end is required (YYYY-MM-DD)")
		return
	}
	sections, err := h.records.Sections(ctx, periodEnd, !authz.IsTenantAdmin(cred))
	if err != nil {
		httperr.WriteInternal(w, r, "board-narrative", err)
		return
	}
	httpresp.WriteJSON(w, http.StatusOK, map[string]any{"sections": sections})
}

type rejectRequest struct {
	RecordID    string `json:"record_id"`
	ContentHash string `json:"content_hash"`
}

// Reject deletes an unapproved draft. An approved section answers 409
// (withdrawing an approval is not offered), and so does one whose content no
// longer matches the content_hash the caller read.
func (h *Handler) Reject(w http.ResponseWriter, r *http.Request) {
	ctx, cred, ok := h.tenantCred(r)
	if !ok {
		httpresp.WriteError(w, http.StatusUnauthorized, "tenant context missing")
		return
	}
	if !authz.IsTenantAdmin(cred) {
		httpresp.WriteError(w, http.StatusForbidden, "admin role required to reject a board-narrative section")
		return
	}
	if h.records == nil {
		httpresp.WriteFeatureNotEnabled(w, "board-narrative AI is not enabled on this deployment")
		return
	}
	var req rejectRequest
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1024)).Decode(&req); err != nil {
		httpresp.WriteError(w, http.StatusBadRequest, "request body must be JSON")
		return
	}
	recordID, err := uuid.Parse(req.RecordID)
	if err != nil {
		httpresp.WriteError(w, http.StatusBadRequest, "record_id must be a uuid")
		return
	}
	if req.ContentHash == "" {
		httpresp.WriteError(w, http.StatusBadRequest, "content_hash is required")
		return
	}
	switch err := h.records.Reject(ctx, recordID, req.ContentHash, credstore.PrincipalOf(cred)); {
	case errors.Is(err, boardnarrative.ErrRecordNotFound):
		httpresp.WriteError(w, http.StatusNotFound, "board-narrative section not found")
	case errors.Is(err, boardnarrative.ErrSectionApproved):
		httpresp.WriteError(w, http.StatusConflict, "an approved section cannot be rejected")
	case errors.Is(err, boardnarrative.ErrSectionChanged):
		httpresp.WriteError(w, http.StatusConflict, "this section has changed since you loaded it; reload the page and try again")
	case errors.Is(err, boardnarrative.ErrNoGeneration):
		httpresp.WriteError(w, http.StatusConflict, "this draft has no generation record, so it is kept")
	case err != nil:
		httperr.WriteInternal(w, r, "board-narrative", err)
	default:
		w.WriteHeader(http.StatusNoContent)
	}
}
