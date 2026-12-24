package frameworkimports

// #3327: rename or remove one of the organisation's own frameworks.
//
//	POST   /v1/frameworks/{id}/removal           what removing it would do; writes nothing
//	POST   /v1/frameworks/versions/{id}/removal  the same for one version
//	PATCH  /v1/frameworks/{id}                   {"name": "..."}
//	DELETE /v1/frameworks/{id}?confirm=...&digest=...
//	DELETE /v1/frameworks/versions/{id}?confirm=...&digest=...
//
// Admin or GRC engineer only, who both read every record an answer names. A
// bundled framework, another organisation's and
// an unknown id all answer 404. A framework in use answers 409 with what uses
// it.

import (
	"encoding/json"
	"errors"
	"net/http"

	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"

	"github.com/mgoodric/security-atlas/internal/api/authctx"
	"github.com/mgoodric/security-atlas/internal/api/credstore"
	"github.com/mgoodric/security-atlas/internal/api/httpresp"
	"github.com/mgoodric/security-atlas/internal/authz"
	"github.com/mgoodric/security-atlas/internal/frameworkimport"
	"github.com/mgoodric/security-atlas/internal/tenancy"
)

const maxRenameBytes = 4 << 10

func (h *Handler) registerManageRoutes(r chi.Router) {
	r.Post("/v1/frameworks/{id}/removal", h.FrameworkRemoval)
	r.Post("/v1/frameworks/versions/{id}/removal", h.VersionRemoval)
	r.Patch("/v1/frameworks/{id}", h.Rename)
	r.Delete("/v1/frameworks/{id}", h.RemoveFramework)
	r.Delete("/v1/frameworks/versions/{id}", h.RemoveVersion)
}

type change struct {
	actor string
	id    uuid.UUID
}

func actorOf(cred credstore.Credential) string {
	if cred.UserID != "" {
		return cred.UserID
	}
	return cred.ID // a machine credential names no user
}

// gate checks the caller and reads the path id, writing the error response
// itself when it returns false.
func (h *Handler) gate(w http.ResponseWriter, r *http.Request) (change, bool) {
	var c change
	if _, err := tenancy.TenantFromContext(r.Context()); err != nil {
		httpresp.WriteError(w, http.StatusUnauthorized, "tenant context missing")
		return c, false
	}
	cred, ok := authctx.CredentialFromContext(r.Context())
	if !ok || !authz.IsTenantApprover(cred) {
		httpresp.WriteError(w, http.StatusForbidden, "changing a framework needs the admin or GRC engineer role")
		return c, false
	}
	id, err := uuid.Parse(chi.URLParam(r, "id"))
	if err != nil || id == uuid.Nil {
		refuse(w, r, frameworkimport.ErrNotFound)
		return c, false
	}
	return change{actor: actorOf(cred), id: id}, true
}

// refuseChange adds what uses the framework to an in-use refusal.
func refuseChange(w http.ResponseWriter, r *http.Request, err error) {
	var inUse *frameworkimport.InUseError
	if errors.As(err, &inUse) {
		httpresp.WriteJSON(w, http.StatusConflict, struct {
			Error string `json:"error"`
			frameworkimport.Removal
		}{inUse.Error(), inUse.Removal})
		return
	}
	refuse(w, r, err)
}

// FrameworkRemoval reports what removing a framework would do.
func (h *Handler) FrameworkRemoval(w http.ResponseWriter, r *http.Request) {
	c, ok := h.gate(w, r)
	if !ok {
		return
	}
	out, err := h.store.Removal(r.Context(), c.id, uuid.Nil)
	if err != nil {
		refuse(w, r, err)
		return
	}
	httpresp.WriteJSON(w, http.StatusOK, out)
}

// VersionRemoval reports what removing one version would do.
func (h *Handler) VersionRemoval(w http.ResponseWriter, r *http.Request) {
	c, ok := h.gate(w, r)
	if !ok {
		return
	}
	out, err := h.store.Removal(r.Context(), uuid.Nil, c.id)
	if err != nil {
		refuse(w, r, err)
		return
	}
	httpresp.WriteJSON(w, http.StatusOK, out)
}

// Rename renames one of the organisation's own frameworks.
func (h *Handler) Rename(w http.ResponseWriter, r *http.Request) {
	c, ok := h.gate(w, r)
	if !ok {
		return
	}
	var body struct {
		Name string `json:"name"`
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, maxRenameBytes)).Decode(&body); err != nil {
		httpresp.WriteError(w, http.StatusBadRequest, "body must be JSON with a name")
		return
	}
	if err := h.store.Rename(r.Context(), c.id, body.Name, c.actor); err != nil {
		refuseChange(w, r, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// RemoveFramework removes one of the organisation's own frameworks.
func (h *Handler) RemoveFramework(w http.ResponseWriter, r *http.Request) {
	c, ok := h.gate(w, r)
	if !ok {
		return
	}
	if err := h.store.Remove(r.Context(), c.id, uuid.Nil, r.URL.Query().Get("confirm"), r.URL.Query().Get("digest"), c.actor); err != nil {
		refuseChange(w, r, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// RemoveVersion removes one version of one of the organisation's own
// frameworks; removing the only one removes the framework.
func (h *Handler) RemoveVersion(w http.ResponseWriter, r *http.Request) {
	c, ok := h.gate(w, r)
	if !ok {
		return
	}
	if err := h.store.Remove(r.Context(), uuid.Nil, c.id, r.URL.Query().Get("confirm"), r.URL.Query().Get("digest"), c.actor); err != nil {
		refuseChange(w, r, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}
