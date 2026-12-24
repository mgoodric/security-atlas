// Package auditperiods serves the slice-028 HTTP API for AuditPeriod +
// freezing primitive. Routes (registered onto the platform root router by
// internal/api/httpserver.go):
//
//	POST /v1/audit-periods                            create (status=open)
//	GET  /v1/audit-periods                            list current tenant
//	GET  /v1/audit-periods/{id}                       get one
//	POST /v1/audit-periods/{id}/freeze                AC-2 (409 on re-freeze)
//	GET  /v1/audit-periods/{id}/control-state         AC-3 horizon read
//	POST /v1/audit-periods/{id}/populations/{popID}   AC-4 attach + stamp
//
// All handlers run with the tenant set by upstream auth middleware
// (internal/api/authctx + internal/api/tenancymw). The store opens its own
// transaction per call and applies the tenant GUC.
//
// Authorization: writes (POST) and read of control-state are restricted to
// IsAdmin or OwnerRoles containing "grc_engineer". The "auditor" role gains
// read access in slice 025 via the slice 035 OPA authz middleware; the
// authz hook is already in place at the platform router level (see
// internal/authz/rego_bundle/audit_periods.rego), so this handler does not
// duplicate auditor-side gating.
package auditperiods

import (
	"context"
	"encoding/hex"
	"encoding/json"
	"errors"
	"net/http"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"

	"github.com/mgoodric/security-atlas/internal/api/authctx"
	"github.com/mgoodric/security-atlas/internal/api/credstore"
	"github.com/mgoodric/security-atlas/internal/api/httperr"
	"github.com/mgoodric/security-atlas/internal/api/httpresp"
	"github.com/mgoodric/security-atlas/internal/audit/period"
	"github.com/mgoodric/security-atlas/internal/authz"
	"github.com/mgoodric/security-atlas/internal/frameworkimport"
	"github.com/mgoodric/security-atlas/internal/tenancy"
)

// periodLister is the LIST-ONLY read seam the List (GET /v1/audit-periods)
// path reads through (slice 411, contract-tier rollout). It carries JUST the
// one List method that endpoint needs — deliberately narrow (slice 409 D1 /
// slice 410's list-only precedent: a full read interface over the wider
// period.Store surface — Create/Get/List/Freeze/ControlState/AttachPopulation/
// … — would be a bigger refactor than recording one golden justifies). The
// contract-tier recorder (handler_contract_test.go) injects a fixed-row stub
// satisfying this seam so the GET /v1/audit-periods wire shape records on the
// plain `go test ./...` unit surface with no Postgres pool (ADR-0007 /
// P0-409-1). The production *period.Store satisfies it verbatim; the seam is
// unexported and New(*period.Store) is unchanged (P0-409-2). Every other
// handler keeps using the concrete h.store directly.
type periodLister interface {
	List(ctx context.Context) ([]period.Period, error)
}

// periodReader is the read seam the Get (GET /v1/audit-periods/{id}) and
// ControlState (GET /v1/audit-periods/{id}/control-state) paths read
// through (slice 687, contract-tier tail rollout — extends the slice-411
// list-only periodLister to the two remaining audit-period READ routes the
// follow-on covers). It carries JUST the two read methods those endpoints
// need — deliberately narrow (the wider period.Store surface adds
// Create/Freeze/AttachPopulation writes the contract recorder never
// exercises). The contract-tier recorder (handler_contract_test.go) injects
// a fixed-row stub satisfying this seam so the two wire shapes record on the
// plain `go test ./...` unit surface with no Postgres pool (ADR-0007 /
// P0-409-1). The production *period.Store satisfies it verbatim; the seam is
// unexported and New(*period.Store) is unchanged (P0-409-2). The write
// handlers (Create/Freeze/AttachPopulation) keep using the concrete store.
type periodReader interface {
	Get(ctx context.Context, id uuid.UUID) (period.Period, error)
	ControlState(ctx context.Context, periodID, controlID uuid.UUID) ([]period.ControlStateObservation, error)
}

// Handler bundles the slice-028 routes over a single period.Store.
//
// lister is the slice-411 list-only read seam the List path reads through;
// reader is the slice-687 read seam the Get/ControlState paths read through;
// New points both at store, so production behavior is identical. Every
// write handler keeps using store directly.
type Handler struct {
	store  *period.Store
	lister periodLister
	reader periodReader
}

// New constructs a Handler. The slice-411 list-only seam (lister) and the
// slice-687 read seam (reader) are wired to the same store — the public
// signature is unchanged (P0-409-2).
func New(store *period.Store) *Handler {
	return &Handler{store: store, lister: store, reader: store}
}

// newHandlerWithLister constructs a Handler whose List path reads through an
// arbitrary list-only seam. It exists ONLY for the slice-411 contract
// recorder, which injects a fixed-row stub so the GET /v1/audit-periods wire
// shape records with no Postgres pool. Unexported — not part of the public
// surface.
func newHandlerWithLister(lister periodLister) *Handler {
	return &Handler{lister: lister}
}

// newHandlerWithReader constructs a Handler whose Get/ControlState paths read
// through an arbitrary read seam. It exists ONLY for the slice-687 contract
// recorder, which injects a fixed-row stub so the GET /v1/audit-periods/{id}
// + /control-state wire shapes record with no Postgres pool. Unexported —
// not part of the public surface.
func newHandlerWithReader(reader periodReader) *Handler {
	return &Handler{reader: reader}
}

// ----- wire shapes -----

type createReq struct {
	Name               string    `json:"name"`
	FrameworkVersionID string    `json:"framework_version_id"`
	PeriodStart        time.Time `json:"period_start"`
	PeriodEnd          time.Time `json:"period_end"`
}

type periodWire struct {
	ID                 string `json:"id"`
	Name               string `json:"name"`
	FrameworkVersionID string `json:"framework_version_id"`
	// FrameworkLabel is the readable "<name> <version>" catalog label
	// (e.g. "SCF 2025.2"), surfaced on the LIST path only (slice 680 /
	// ATLAS-033). omitempty: the Create/Get/Freeze wire shapes do not
	// join the catalog, and a period whose framework version no longer
	// resolves has an empty label — in both cases the field is omitted
	// and the frontend falls back to the framework_version_id.
	FrameworkLabel string `json:"framework_label,omitempty"`
	// FrameworkSlug is on the LIST path only (#3221), for the framework
	// filter.
	FrameworkSlug string     `json:"framework_slug,omitempty"`
	PeriodStart   time.Time  `json:"period_start"`
	PeriodEnd     time.Time  `json:"period_end"`
	Status        string     `json:"status"`
	FrozenAt      *time.Time `json:"frozen_at,omitempty"`
	FrozenHashHex string     `json:"frozen_hash,omitempty"`
	FrozenBy      string     `json:"frozen_by,omitempty"`
	// FreezeRevision is the latest freeze revision, RevisionHashHex its
	// hash; frozen_hash stays the original freeze's (#1742). A revision
	// above 1 means a historical import amended the frozen period, which
	// AmendedByImport states outright for the UI.
	FreezeRevision  int    `json:"freeze_revision,omitempty"`
	RevisionHashHex string `json:"revision_hash,omitempty"`
	AmendedByImport bool   `json:"amended_by_import"`
	// AmendReason is the admin's reason for the latest amendment, shown
	// with the amended-by-import notice (Matt, 2026-11-24).
	AmendReason string    `json:"amend_reason,omitempty"`
	CreatedBy   string    `json:"created_by"`
	CreatedAt   time.Time `json:"created_at"`
	UpdatedAt   time.Time `json:"updated_at"`
}

type controlStateObservationWire struct {
	EvidenceRecordID string    `json:"evidence_record_id"`
	ObservedAt       time.Time `json:"observed_at"`
	Result           string    `json:"result"`
	Hash             string    `json:"hash"`
}

// ----- handlers -----

// Create handles POST /v1/audit-periods (AC-1).
func (h *Handler) Create(w http.ResponseWriter, r *http.Request) {
	ctx, cred, ok := h.authnContext(r)
	if !ok {
		httpresp.WriteError(w, http.StatusUnauthorized, "tenant context missing")
		return
	}
	if !canWrite(cred) {
		httpresp.WriteError(w, http.StatusForbidden, "admin role required")
		return
	}

	var req createReq
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		httpresp.WriteError(w, http.StatusBadRequest, "invalid JSON body")
		return
	}
	fwID, err := uuid.Parse(req.FrameworkVersionID)
	if err != nil {
		httpresp.WriteError(w, http.StatusBadRequest, "framework_version_id must be a UUID")
		return
	}
	if req.Name == "" {
		httpresp.WriteError(w, http.StatusBadRequest, "name must be non-empty")
		return
	}
	if req.PeriodStart.IsZero() || req.PeriodEnd.IsZero() {
		httpresp.WriteError(w, http.StatusBadRequest, "period_start and period_end are required")
		return
	}
	if req.PeriodStart.After(req.PeriodEnd) {
		httpresp.WriteError(w, http.StatusBadRequest, "period_start must be <= period_end")
		return
	}

	p, err := h.store.Create(ctx, period.CreateInput{
		Name:               req.Name,
		FrameworkVersionID: fwID,
		PeriodStart:        req.PeriodStart,
		PeriodEnd:          req.PeriodEnd,
		CreatedBy:          cred.ID,
	})
	if errors.Is(err, period.ErrVersionNotFound) {
		httpresp.WriteError(w, http.StatusNotFound, "framework_version_id: framework version not found")
		return
	}
	if err != nil {
		if msg, ok := frameworkimport.VersionGone(err); ok {
			httpresp.WriteError(w, http.StatusConflict, msg)
			return
		}
		httperr.WriteInternal(w, r, "create audit period", err)
		return
	}
	httpresp.WriteJSON(w, http.StatusCreated, map[string]any{
		"audit_period": periodWireFrom(p),
	})

}

// Get handles GET /v1/audit-periods/{id}.
func (h *Handler) Get(w http.ResponseWriter, r *http.Request) {
	ctx, _, ok := h.authnContext(r)
	if !ok {
		httpresp.WriteError(w, http.StatusUnauthorized, "tenant context missing")
		return
	}
	id, err := uuid.Parse(chi.URLParam(r, "id"))
	if err != nil {
		httpresp.WriteError(w, http.StatusBadRequest, "id must be a UUID")
		return
	}
	p, err := h.reader.Get(ctx, id)
	if err != nil {
		if errors.Is(err, period.ErrNotFound) {
			httpresp.WriteError(w, http.StatusNotFound, "audit period not found")
			return
		}
		httperr.WriteInternal(w, r, "get audit period", err)
		return
	}
	httpresp.WriteJSON(w, http.StatusOK, map[string]any{
		"audit_period":     periodWireFrom(p),
		"freeze_revisions": freezeRevisionWires(p.Revisions),
	})
}

// List handles GET /v1/audit-periods.
func (h *Handler) List(w http.ResponseWriter, r *http.Request) {
	ctx, _, ok := h.authnContext(r)
	if !ok {
		httpresp.WriteError(w, http.StatusUnauthorized, "tenant context missing")
		return
	}
	ps, err := h.lister.List(ctx)
	if err != nil {
		httperr.WriteInternal(w, r, "list audit periods", err)
		return
	}
	out := make([]periodWire, len(ps))
	for i, p := range ps {
		out[i] = periodWireFrom(p)
	}
	httpresp.WriteJSON(w, http.StatusOK, map[string]any{
		"audit_periods": out,
		"count":         len(out),
	})

}

// Freeze handles POST /v1/audit-periods/{id}/freeze. (AC-2 + AC-6)
func (h *Handler) Freeze(w http.ResponseWriter, r *http.Request) {
	ctx, cred, ok := h.authnContext(r)
	if !ok {
		httpresp.WriteError(w, http.StatusUnauthorized, "tenant context missing")
		return
	}
	if !canWrite(cred) {
		httpresp.WriteError(w, http.StatusForbidden, "admin role required")
		return
	}
	id, err := uuid.Parse(chi.URLParam(r, "id"))
	if err != nil {
		httpresp.WriteError(w, http.StatusBadRequest, "id must be a UUID")
		return
	}
	// A zero time: Freeze stamps frozen_at from the database clock once it
	// holds the tenant's evidence-freeze lock (#1742).
	p, err := h.store.Freeze(ctx, id, cred.ID, time.Time{})
	if err != nil {
		switch {
		case errors.Is(err, period.ErrNotFound):
			httpresp.WriteError(w, http.StatusNotFound, "audit period not found")
		case errors.Is(err, period.ErrAlreadyFrozen):
			httpresp.WriteError(w, http.StatusConflict, "audit period is already frozen")
		default:
			httperr.WriteInternal(w, r, "freeze audit period", err)
		}
		return
	}
	httpresp.WriteJSON(w, http.StatusOK, map[string]any{"audit_period": periodWireFrom(p)})
}

// ControlState handles GET /v1/audit-periods/{id}/control-state?control=<UUID>. (AC-3)
func (h *Handler) ControlState(w http.ResponseWriter, r *http.Request) {
	ctx, cred, ok := h.authnContext(r)
	if !ok {
		httpresp.WriteError(w, http.StatusUnauthorized, "tenant context missing")
		return
	}
	if !canReadControlState(cred) {
		httpresp.WriteError(w, http.StatusForbidden, "admin or grc_engineer role required")
		return
	}
	id, err := uuid.Parse(chi.URLParam(r, "id"))
	if err != nil {
		httpresp.WriteError(w, http.StatusBadRequest, "id must be a UUID")
		return
	}
	ctrlIDRaw := r.URL.Query().Get("control")
	if ctrlIDRaw == "" {
		httpresp.WriteError(w, http.StatusBadRequest, "control query parameter is required")
		return
	}
	ctrlID, err := uuid.Parse(ctrlIDRaw)
	if err != nil {
		httpresp.WriteError(w, http.StatusBadRequest, "control must be a UUID")
		return
	}
	obs, err := h.reader.ControlState(ctx, id, ctrlID)
	if err != nil {
		if errors.Is(err, period.ErrNotFound) {
			httpresp.WriteError(w, http.StatusNotFound, "audit period not found")
			return
		}
		httperr.WriteInternal(w, r, "control-state", err)
		return
	}
	out := make([]controlStateObservationWire, len(obs))
	for i, o := range obs {
		out[i] = controlStateObservationWire{
			EvidenceRecordID: o.EvidenceRecordID.String(),
			ObservedAt:       o.ObservedAt,
			Result:           o.Result,
			Hash:             o.Hash,
		}
	}
	httpresp.WriteJSON(w, http.StatusOK, map[string]any{
		"audit_period_id": id.String(),
		"control_id":      ctrlID.String(),
		"observations":    out,
		"count":           len(out),
	})

}

// AttachPopulation handles POST /v1/audit-periods/{id}/populations/{popID}. (AC-4)
func (h *Handler) AttachPopulation(w http.ResponseWriter, r *http.Request) {
	ctx, cred, ok := h.authnContext(r)
	if !ok {
		httpresp.WriteError(w, http.StatusUnauthorized, "tenant context missing")
		return
	}
	if !canWrite(cred) {
		httpresp.WriteError(w, http.StatusForbidden, "admin role required")
		return
	}
	id, err := uuid.Parse(chi.URLParam(r, "id"))
	if err != nil {
		httpresp.WriteError(w, http.StatusBadRequest, "id must be a UUID")
		return
	}
	popID, err := uuid.Parse(chi.URLParam(r, "popID"))
	if err != nil {
		httpresp.WriteError(w, http.StatusBadRequest, "popID must be a UUID")
		return
	}
	if err := h.store.AttachPopulation(ctx, id, popID, cred.ID); err != nil {
		if errors.Is(err, period.ErrNotFound) {
			httpresp.WriteError(w, http.StatusNotFound, "audit period not found")
			return
		}
		httperr.WriteInternal(w, r, "attach population", err)
		return
	}
	httpresp.WriteJSON(w, http.StatusOK, map[string]any{
		"audit_period_id": id.String(),
		"population_id":   popID.String(),
		"attached":        true,
	})

}

// ----- helpers -----

func (h *Handler) authnContext(r *http.Request) (context.Context, credstore.Credential, bool) {
	cred, ok := authctx.CredentialFromContext(r.Context())
	if !ok || cred.TenantID == "" {
		return nil, credstore.Credential{}, false
	}
	if _, err := tenancy.TenantFromContext(r.Context()); err != nil {
		return nil, credstore.Credential{}, false
	}
	return r.Context(), cred, true
}

// canWrite returns true when the credential is a tenant admin, by flag or
// by live tenant role (authz.IsTenantAdmin, #2428). It gates the period
// writes (create, freeze, attach a population), which OPA admits for admin
// only: audit-periods is not in grc_engineer.rego's writable set, so the
// handler admitting grc_engineer here only let it reach a rego deny
// (#2425). Slice 035's OPA layer is the primary gate; this handler-local
// check is defense-in-depth and returns 403 even when the OPA middleware
// is not wired (which is the case in unit-test servers).
func canWrite(cred credstore.Credential) bool {
	return authz.IsTenantAdmin(cred)
}

// canReadControlState returns true for a tenant admin or grc_engineer, by
// flag or by live tenant role (authz.IsTenantApprover, #2428): the
// audit-workspace read set evidencesummary.hasAuditWorkspaceRead shares.
func canReadControlState(cred credstore.Credential) bool {
	return authz.IsTenantApprover(cred)
}

func periodWireFrom(p period.Period) periodWire {
	w := periodWire{
		ID:                 p.ID.String(),
		Name:               p.Name,
		FrameworkVersionID: p.FrameworkVersionID.String(),
		PeriodStart:        p.PeriodStart,
		PeriodEnd:          p.PeriodEnd,
		Status:             string(p.Status),
		FrameworkLabel:     p.FrameworkLabel,
		FrameworkSlug:      p.FrameworkSlug,
		CreatedBy:          p.CreatedBy,
		CreatedAt:          p.CreatedAt,
		UpdatedAt:          p.UpdatedAt,
	}
	if p.FrozenAt != nil {
		t := *p.FrozenAt
		w.FrozenAt = &t
	}
	if len(p.FrozenHash) > 0 {
		w.FrozenHashHex = hex.EncodeToString(p.FrozenHash)
	}
	w.FrozenBy = p.FrozenBy
	w.FreezeRevision = p.FreezeRevision
	if len(p.RevisionHash) > 0 {
		w.RevisionHashHex = hex.EncodeToString(p.RevisionHash)
	}
	w.AmendedByImport = p.AmendedByImport()
	if n := len(p.Revisions); n > 1 {
		w.AmendReason = p.Revisions[n-1].Justification
	}
	return w
}

// freezeRevisionWire is one freeze revision of a frozen period (#1742).
type freezeRevisionWire struct {
	Revision          int       `json:"revision"`
	FrozenHashHex     string    `json:"frozen_hash"`
	PreviousHashHex   string    `json:"previous_hash,omitempty"`
	FrozenAt          time.Time `json:"frozen_at"`
	Reason            string    `json:"reason"`
	Justification     string    `json:"justification,omitempty"`
	Actor             string    `json:"actor"`
	ImportBatchID     string    `json:"import_batch_id,omitempty"`
	EvidenceRecordIDs []string  `json:"evidence_record_ids,omitempty"`
}

func freezeRevisionWires(revs []period.Revision) []freezeRevisionWire {
	out := make([]freezeRevisionWire, len(revs))
	for i, r := range revs {
		w := freezeRevisionWire{
			Revision:      r.Revision,
			FrozenHashHex: hex.EncodeToString(r.FrozenHash),
			FrozenAt:      r.FrozenAt,
			Reason:        r.Reason,
			Justification: r.Justification,
			Actor:         r.Actor,
		}
		if len(r.PreviousHash) > 0 {
			w.PreviousHashHex = hex.EncodeToString(r.PreviousHash)
		}
		if r.ImportBatchID != nil {
			w.ImportBatchID = r.ImportBatchID.String()
		}
		for _, id := range r.EvidenceRecordIDs {
			w.EvidenceRecordIDs = append(w.EvidenceRecordIDs, id.String())
		}
		out[i] = w
	}
	return out
}
