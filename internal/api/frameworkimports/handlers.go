// Package frameworkimports serves the "add your own framework" upload (#3219).
//
// Routes (appended onto the platform root router):
//
//	POST /v1/frameworks/imports/preview  read the upload; save nothing
//	POST /v1/frameworks/imports          save the accepted rows
//
// and renaming or removing one while nothing uses it (#3327, manage.go).
//
// Multipart fields:
//
//	file        CSV or XLSX list of requirements (required)
//	name        framework name (required)
//	version     framework version (required)
//	column_map  optional, repeatable "field=Header" (code, title, description)
//	preview_sha256  confirm only: the value the preview returned; it covers
//	                the file, name, version and matched columns
//
// Admin or GRC engineer only. The framework is private to the caller's tenant.
package frameworkimports

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"path/filepath"
	"strings"

	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"

	"github.com/mgoodric/security-atlas/internal/api/authctx"
	"github.com/mgoodric/security-atlas/internal/api/httperr"
	"github.com/mgoodric/security-atlas/internal/api/httpresp"
	"github.com/mgoodric/security-atlas/internal/authz"
	"github.com/mgoodric/security-atlas/internal/frameworkimport"
	"github.com/mgoodric/security-atlas/internal/tenancy"
)

// multipartOverhead allows for the framing and form fields around the file.
const multipartOverhead = 64 << 10

// previewDescriptionRunes bounds each description echoed in a preview.
const previewDescriptionRunes = 200

// Store is what the handler needs from frameworkimport.Store.
type Store interface {
	Target(ctx context.Context, name, version string) (frameworkimport.Target, error)
	Add(ctx context.Context, name, version string, parsed *frameworkimport.Parsed, up frameworkimport.Upload) (frameworkimport.Added, error)
	Removal(ctx context.Context, frameworkID, versionID uuid.UUID) (frameworkimport.Removal, error)
	Rename(ctx context.Context, frameworkID uuid.UUID, name, actor string) error
	Remove(ctx context.Context, frameworkID, versionID uuid.UUID, confirm, digest, actor string) error
}

// Handler serves the framework import routes.
type Handler struct{ store Store }

// New builds a Handler.
func New(store Store) *Handler { return &Handler{store: store} }

// RegisterRoutes appends the routes onto the supplied router.
func (h *Handler) RegisterRoutes(r chi.Router) {
	r.Post("/v1/frameworks/imports/preview", h.Preview)
	r.Post("/v1/frameworks/imports", h.Create)
	h.registerManageRoutes(r)
}

type upload struct {
	actor, fileName, sha256 string
	name, version           string
	parsed                  *frameworkimport.Parsed
}

// read gates the caller, bounds and parses the upload, writing the error
// response itself when it returns false.
func (h *Handler) read(w http.ResponseWriter, r *http.Request) (upload, bool) {
	var up upload
	if _, err := tenancy.TenantFromContext(r.Context()); err != nil {
		httpresp.WriteError(w, http.StatusUnauthorized, "tenant context missing")
		return up, false
	}
	cred, ok := authctx.CredentialFromContext(r.Context())
	if !ok || !authz.IsTenantApprover(cred) {
		httpresp.WriteError(w, http.StatusForbidden, "adding a framework needs the admin or GRC engineer role")
		return up, false
	}
	tooLarge := func() {
		httpresp.WriteError(w, http.StatusRequestEntityTooLarge, frameworkimport.ErrUploadTooLarge.Error())
	}
	r.Body = http.MaxBytesReader(w, r.Body, frameworkimport.MaxUploadBytes+multipartOverhead)
	if err := r.ParseMultipartForm(frameworkimport.MaxUploadBytes + multipartOverhead); err != nil {
		var mbe *http.MaxBytesError
		if errors.As(err, &mbe) {
			tooLarge()
			return up, false
		}
		httpresp.WriteError(w, http.StatusBadRequest, "request must be multipart/form-data with a file field")
		return up, false
	}
	file, header, err := r.FormFile("file")
	if err != nil {
		httpresp.WriteError(w, http.StatusBadRequest, "missing file field")
		return up, false
	}
	defer func() { _ = file.Close() }()
	raw, err := io.ReadAll(io.LimitReader(file, frameworkimport.MaxUploadBytes+1))
	if err != nil {
		httpresp.WriteError(w, http.StatusBadRequest, "could not read upload")
		return up, false
	}
	columnMap := map[string]string{}
	for _, v := range r.MultipartForm.Value["column_map"] {
		field, hdr, ok := strings.Cut(v, "=")
		if _, dup := columnMap[field]; !ok || dup {
			httpresp.WriteError(w, http.StatusBadRequest, "column_map entries must be field=Header, each field once")
			return up, false
		}
		columnMap[field] = hdr
	}
	parsed, err := frameworkimport.Parse(header.Filename, raw, columnMap)
	if err != nil {
		refuse(w, r, err)
		return up, false
	}
	return upload{
		actor:    actorOf(cred),
		fileName: strings.ToValidUTF8(filepath.Base(header.Filename), "?"),
		sha256:   frameworkimport.Digest(raw),
		name:     r.FormValue("name"),
		version:  r.FormValue("version"),
		parsed:   parsed,
	}, true
}

// previewDigest identifies what a preview showed. Confirm refuses when the
// file, name, version, matched columns or the framework the upload would land
// on no longer give the same value.
func (up upload) previewDigest(basis string) string {
	raw, _ := json.Marshal([]any{ // strings and a string map: cannot fail
		up.sha256, strings.TrimSpace(up.name), strings.TrimSpace(up.version), up.parsed.Mapping, basis,
	})
	return frameworkimport.Digest(raw)
}

type previewResponse struct {
	*frameworkimport.Parsed
	PreviewSHA256 string                 `json:"preview_sha256"`
	Framework     frameworkimport.Target `json:"framework"`
}

// Preview lists every row as accepted or rejected. It writes nothing.
func (h *Handler) Preview(w http.ResponseWriter, r *http.Request) {
	up, ok := h.read(w, r)
	if !ok {
		return
	}
	target, err := h.store.Target(r.Context(), up.name, up.version)
	if err != nil {
		refuse(w, r, err)
		return
	}
	digest := up.previewDigest(target.Basis())
	for i := range up.parsed.Rows {
		if d := []rune(up.parsed.Rows[i].Description); len(d) > previewDescriptionRunes {
			up.parsed.Rows[i].Description = string(d[:previewDescriptionRunes]) + "…"
		}
	}
	httpresp.WriteJSON(w, http.StatusOK, previewResponse{Parsed: up.parsed, PreviewSHA256: digest, Framework: target})
}

// Create saves the accepted rows of the file the user previewed.
func (h *Handler) Create(w http.ResponseWriter, r *http.Request) {
	up, ok := h.read(w, r)
	if !ok {
		return
	}
	target, err := h.store.Target(r.Context(), up.name, up.version)
	if err != nil {
		refuse(w, r, err)
		return
	}
	if r.FormValue("preview_sha256") != up.previewDigest(target.Basis()) {
		httpresp.WriteError(w, http.StatusConflict, "preview this file, name, version and columns before confirming")
		return
	}
	if len(up.parsed.Missing) > 0 {
		httpresp.WriteError(w, http.StatusBadRequest, "match a column to each of: "+strings.Join(up.parsed.Missing, ", "))
		return
	}
	added, err := h.store.Add(r.Context(), up.name, up.version, up.parsed, frameworkimport.Upload{
		Actor: up.actor, FileName: up.fileName, SHA256: up.sha256, Basis: target.Basis(),
	})
	if err != nil {
		refuse(w, r, err)
		return
	}
	httpresp.WriteJSON(w, http.StatusCreated, added)
}

// refuse answers a parse or store error: the reason for a 4xx, nothing for a 5xx.
func refuse(w http.ResponseWriter, r *http.Request, err error) {
	status := 0
	switch {
	case errors.Is(err, frameworkimport.ErrUploadTooLarge), errors.Is(err, frameworkimport.ErrWorkbookTooLarge):
		status = http.StatusRequestEntityTooLarge
	case errors.Is(err, frameworkimport.ErrTooManyRows), errors.Is(err, frameworkimport.ErrTooManyColumns),
		errors.Is(err, frameworkimport.ErrEmptyFile), errors.Is(err, frameworkimport.ErrUnsupported),
		errors.Is(err, frameworkimport.ErrUnreadable), errors.Is(err, frameworkimport.ErrColumnMap),
		errors.Is(err, frameworkimport.ErrName), errors.Is(err, frameworkimport.ErrVersion),
		errors.Is(err, frameworkimport.ErrNothingToAdd):
		status = http.StatusBadRequest
	case errors.Is(err, frameworkimport.ErrNotFound):
		status = http.StatusNotFound
	case errors.Is(err, frameworkimport.ErrConfirm):
		status = http.StatusBadRequest
	case errors.Is(err, frameworkimport.ErrBundledName), errors.Is(err, frameworkimport.ErrVersionExists),
		errors.Is(err, frameworkimport.ErrStalePreview), errors.Is(err, frameworkimport.ErrNameTaken),
		errors.Is(err, frameworkimport.ErrBusy), errors.Is(err, frameworkimport.ErrChanged):
		status = http.StatusConflict
	default:
		httperr.WriteInternal(w, r, "framework import", err)
		return
	}
	httpresp.WriteError(w, status, err.Error())
}
