// Issue #3215 — the controls not mapped yet, and the two ways to settle one.
//
//	GET  /v1/controls/unmapped
//	GET  /v1/controls/{id}/anchor-suggestions
//	POST /v1/controls/{id}/anchor  {"scf_id", "scf_release", "anchor_fit",
//	                               "anchor_fit_note"} (the note only, and
//	                               always, with a partial fit)
//	POST /v1/controls/{id}/no-fit  {"note"}
//
// Authz: resource "controls". The reads admit every role that reads
// controls. The two choices resolve to action "write"; on top of OPA the
// handler requires a person (never a machine credential) who is a tenant
// admin, grc_engineer or approver. The tenant comes from the credential;
// another tenant's control id is a 404.

package controlimports

import (
	"context"
	"errors"
	"net/http"
	"strings"

	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"

	"github.com/mgoodric/security-atlas/internal/api/authctx"
	"github.com/mgoodric/security-atlas/internal/api/credstore"
	"github.com/mgoodric/security-atlas/internal/api/httperr"
	"github.com/mgoodric/security-atlas/internal/api/httpresp"
	"github.com/mgoodric/security-atlas/internal/authz"
	"github.com/mgoodric/security-atlas/internal/control"
	"github.com/mgoodric/security-atlas/internal/controlimport"
	"github.com/mgoodric/security-atlas/internal/tenancy"
)

// unmappedReader is the read seam; *controlimport.Store satisfies it.
type unmappedReader interface {
	ListUnmapped(ctx context.Context) ([]controlimport.UnmappedControl, error)
	SuggestForControl(ctx context.Context, id uuid.UUID) (controlimport.ControlSuggestions, error)
}

// anchorSettler is the write seam; *control.Store satisfies it.
type anchorSettler interface {
	MapToAnchor(ctx context.Context, id uuid.UUID, scfID, scfRelease, fit, note, decidedBy string) (control.SettleResult, error)
	ConfirmNoFit(ctx context.Context, id uuid.UUID, note, decidedBy string) (control.SettleResult, error)
}

// UnmappedHandler serves the not-mapped-yet list and its two choices.
type UnmappedHandler struct {
	reads  unmappedReader
	settle anchorSettler
}

// NewUnmappedHandler wires the handler over the two stores.
func NewUnmappedHandler(reads unmappedReader, settle anchorSettler) *UnmappedHandler {
	return &UnmappedHandler{reads: reads, settle: settle}
}

// RegisterRoutes mounts the four routes.
func (h *UnmappedHandler) RegisterRoutes(r chi.Router) {
	r.Get("/v1/controls/unmapped", h.List)
	r.Get("/v1/controls/{id}/anchor-suggestions", h.Suggestions)
	r.Post("/v1/controls/{id}/anchor", h.MapAnchor)
	r.Post("/v1/controls/{id}/no-fit", h.NoFit)
}

// UnmappedResponse is the body of GET /v1/controls/unmapped.
type UnmappedResponse struct {
	Controls []controlimport.UnmappedControl `json:"controls"`
	Count    int                             `json:"count"`
}

// List returns every current control not mapped yet.
func (h *UnmappedHandler) List(w http.ResponseWriter, r *http.Request) {
	if _, err := tenancy.TenantFromContext(r.Context()); err != nil {
		httpresp.WriteError(w, http.StatusUnauthorized, "tenant context missing")
		return
	}
	controls, err := h.reads.ListUnmapped(r.Context())
	if err != nil {
		httperr.WriteInternal(w, r, "list unmapped controls", err)
		return
	}
	httpresp.WriteJSON(w, http.StatusOK, UnmappedResponse{Controls: controls, Count: len(controls)})
}

// Suggestions returns one unanchored control with its anchor candidates.
func (h *UnmappedHandler) Suggestions(w http.ResponseWriter, r *http.Request) {
	if _, err := tenancy.TenantFromContext(r.Context()); err != nil {
		httpresp.WriteError(w, http.StatusUnauthorized, "tenant context missing")
		return
	}
	id, ok := pathControlID(w, r)
	if !ok {
		return
	}
	out, err := h.reads.SuggestForControl(r.Context(), id)
	if err != nil {
		writeSettleError(w, r, err)
		return
	}
	httpresp.WriteJSON(w, http.StatusOK, out)
}

type mapAnchorBody struct {
	SCFID      string `json:"scf_id"`
	SCFRelease string `json:"scf_release"`
	// AnchorFit is exact or partial; a partial fit needs AnchorFitNote.
	AnchorFit     string `json:"anchor_fit"`
	AnchorFitNote string `json:"anchor_fit_note"`
}

type noFitBody struct {
	Note string `json:"note"`
}

// MapAnchor anchors the control on the picked SCF code.
func (h *UnmappedHandler) MapAnchor(w http.ResponseWriter, r *http.Request) {
	var body mapAnchorBody
	h.choose(w, r, &body, func(id uuid.UUID, by string) (control.SettleResult, error) {
		return h.settle.MapToAnchor(r.Context(), id, body.SCFID, body.SCFRelease,
			body.AnchorFit, body.AnchorFitNote, by)
	})
}

// NoFit confirms that no SCF control fits the control.
func (h *UnmappedHandler) NoFit(w http.ResponseWriter, r *http.Request) {
	var body noFitBody
	h.choose(w, r, &body, func(id uuid.UUID, by string) (control.SettleResult, error) {
		return h.settle.ConfirmNoFit(r.Context(), id, body.Note, by)
	})
}

func (h *UnmappedHandler) choose(w http.ResponseWriter, r *http.Request, body any,
	apply func(uuid.UUID, string) (control.SettleResult, error),
) {
	if _, err := tenancy.TenantFromContext(r.Context()); err != nil {
		httpresp.WriteError(w, http.StatusUnauthorized, "tenant context missing")
		return
	}
	cred, ok := authctx.CredentialFromContext(r.Context())
	if !ok {
		httpresp.WriteError(w, http.StatusUnauthorized, "missing credential")
		return
	}
	user, ok := credstore.CallerUserID(cred)
	if !ok {
		httpresp.WriteError(w, http.StatusForbidden,
			"a person must map a control: sign in as a user, or use an API key issued to one; a machine credential cannot")
		return
	}
	by := user.String()
	if !authz.IsTenantApprover(cred) {
		httpresp.WriteError(w, http.StatusForbidden, "mapping a control needs the admin, grc_engineer or approver role")
		return
	}
	id, ok := pathControlID(w, r)
	if !ok || !decodeDecision(w, r, body) {
		return
	}
	res, err := apply(id, by)
	if err != nil {
		writeSettleError(w, r, err)
		return
	}
	httpresp.WriteJSON(w, http.StatusOK, res)
}

func pathControlID(w http.ResponseWriter, r *http.Request) (uuid.UUID, bool) {
	id, err := uuid.Parse(chi.URLParam(r, "id"))
	if err != nil {
		httpresp.WriteError(w, http.StatusBadRequest, "control id must be a uuid")
		return uuid.Nil, false
	}
	return id, true
}

func writeSettleError(w http.ResponseWriter, r *http.Request, err error) {
	msg := strings.TrimPrefix(strings.TrimPrefix(err.Error(), "controlimport: "), "control: ")
	msg = strings.TrimPrefix(msg, "rebuild manifest: control bundle: ")
	var malformed control.ErrBundleMalformed
	switch {
	case errors.Is(err, control.ErrControlNotFound):
		httpresp.WriteError(w, http.StatusNotFound, "control not found")
	case errors.Is(err, control.ErrControlChangedConcurrently):
		httpresp.WriteError(w, http.StatusConflict, "the control has a newer version; reload the list")
	case errors.Is(err, controlimport.ErrControlMapped),
		errors.Is(err, control.ErrAlreadyMapped),
		errors.Is(err, control.ErrAlreadySettled),
		errors.Is(err, control.ErrSCFReleaseNotCurrent),
		errors.Is(err, control.ErrNoStoredBundle):
		httpresp.WriteError(w, http.StatusConflict, msg)
	case errors.Is(err, control.ErrAnchorChoiceRequired),
		errors.Is(err, control.ErrFitRequired),
		errors.Is(err, control.ErrPartialNoteRequired),
		errors.Is(err, control.ErrFitNoteWithExact),
		errors.Is(err, control.ErrFitNoteRequired),
		errors.As(err, &malformed),
		errors.Is(err, control.ErrFitNoteTooLong),
		errors.Is(err, control.ErrSCFAnchorUnknown),
		errors.Is(err, control.ErrSCFReleaseUnknown),
		errors.Is(err, control.ErrSCFCodeNotInRelease):
		httpresp.WriteError(w, http.StatusBadRequest, msg)
	default:
		httperr.WriteInternal(w, r, "settle control mapping", err)
	}
}
