// Issue #3215 — GET /v1/controls/{id}/versions.
//
// Every revision of the control's bundle, newest first: its version number,
// anchor and fit, and who uploaded it and when. Each revision keeps its own
// id, so what was recorded against an earlier one (its evidence included)
// stays reachable from the current control.
//
// Authz: as anchor-history (resource "controls", action "read", plus the
// handler's live-role gate). The tenant comes from the credential only.
package controldetail

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"gopkg.in/yaml.v3"

	"github.com/mgoodric/security-atlas/internal/api/httperr"
	"github.com/mgoodric/security-atlas/internal/api/httpresp"
	"github.com/mgoodric/security-atlas/internal/control"
	"github.com/mgoodric/security-atlas/internal/db/dbx"
	"github.com/mgoodric/security-atlas/internal/tenancy"
)

// ControlVersion is one revision. UploadedBy is a users(id) uuid, a
// credential or "system:" principal, or null.
type ControlVersion struct {
	ControlID     string     `json:"control_id"`
	Version       int32      `json:"version"`
	Current       bool       `json:"current"`
	AnchorFit     string     `json:"anchor_fit"`
	AnchorFitNote *string    `json:"anchor_fit_note"`
	SCFID         *string    `json:"scf_id"`
	SCFRelease    *string    `json:"scf_release"`
	UploadedBy    *string    `json:"uploaded_by"`
	UploadedAt    *time.Time `json:"uploaded_at"`
	// NoteBy and NoteAt say who wrote AnchorFitNote as it reads now, which an
	// in-place edit or an earlier version may make someone other than
	// UploadedBy. Null when there is no note or its author is not recorded.
	NoteBy *string    `json:"note_by"`
	NoteAt *time.Time `json:"note_at"`
}

// ControlVersionsResponse is the body of GET /v1/controls/{id}/versions.
type ControlVersionsResponse struct {
	ControlID string           `json:"control_id"`
	Versions  []ControlVersion `json:"versions"`
	Count     int              `json:"count"`
	// LinksLeftBehind is what is still on the superseded versions (#3373).
	LinksLeftBehind control.LinksLeftBehind `json:"links_left_behind"`
}

type controlVersionReader interface {
	VersionsForControl(ctx context.Context, controlID uuid.UUID, noteAuthors bool) ([]ControlVersion, control.LinksLeftBehind, error)
}

// VersionsForControl reads the revisions of controlID's bundle. It returns
// errControlNotFound when controlID is not a control of the tenant in ctx.
// noteAuthors false leaves NoteBy and NoteAt null, without reading the stored
// manifests.
func (s *Store) VersionsForControl(ctx context.Context, controlID uuid.UUID, noteAuthors bool) ([]ControlVersion, control.LinksLeftBehind, error) {
	var left control.LinksLeftBehind
	tenantStr, err := tenancy.TenantFromContext(ctx)
	if err != nil {
		return nil, left, err
	}
	tenantID, err := uuid.Parse(tenantStr)
	if err != nil {
		return nil, left, fmt.Errorf("controldetail: parse tenant id: %w", err)
	}
	tx, err := s.pool.BeginTx(ctx, pgx.TxOptions{AccessMode: pgx.ReadOnly})
	if err != nil {
		return nil, left, fmt.Errorf("controldetail: begin tx: %w", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	if err := tenancy.ApplyTenant(ctx, tx); err != nil {
		return nil, left, err
	}
	// An in-place update overwrites a revision's uploader, so who made the
	// revision is its first recorded manifest's, when there is one.
	rows, err := tx.Query(ctx, `
		SELECT c.id::text, c.version, c.superseded_by IS NULL, c.anchor_fit, c.anchor_fit_note,
		       c.scf_id, av.version,
		       CASE WHEN first.control_id IS NULL THEN c.bundle_uploaded_by ELSE first.bundle_uploaded_by END,
		       CASE WHEN first.control_id IS NULL THEN c.bundle_uploaded_at ELSE first.bundle_uploaded_at END
		FROM controls mine
		JOIN controls c ON c.tenant_id = mine.tenant_id AND c.bundle_id = mine.bundle_id
		LEFT JOIN scf_anchors a         ON a.id = c.scf_anchor_id
		LEFT JOIN framework_versions av ON av.id = a.framework_version_id
		LEFT JOIN LATERAL (
			SELECT r.control_id, r.bundle_uploaded_by, r.bundle_uploaded_at
			FROM control_manifest_revisions r
			WHERE r.tenant_id = c.tenant_id AND r.control_id = c.id
			ORDER BY r.replaced_at
			LIMIT 1
		) first ON true
		WHERE mine.tenant_id = $1 AND mine.id = $2
		ORDER BY c.version DESC`, tenantID, controlID)
	if err != nil {
		return nil, left, fmt.Errorf("controldetail: list versions: %w", err)
	}
	defer rows.Close()
	var out []ControlVersion
	for rows.Next() {
		var v ControlVersion
		if err := rows.Scan(&v.ControlID, &v.Version, &v.Current, &v.AnchorFit, &v.AnchorFitNote,
			&v.SCFID, &v.SCFRelease, &v.UploadedBy, &v.UploadedAt); err != nil {
			return nil, left, fmt.Errorf("controldetail: scan version: %w", err)
		}
		out = append(out, v)
	}
	if err := rows.Err(); err != nil {
		return nil, left, fmt.Errorf("controldetail: list versions: %w", err)
	}
	if len(out) == 0 {
		return nil, left, errControlNotFound
	}
	rows.Close()
	left, err = control.ReadLinksLeftBehind(ctx, dbx.New(tx), tenantID, controlID)
	if err != nil {
		return nil, left, fmt.Errorf("controldetail: %w", err)
	}
	if !noteAuthors {
		return out, left, nil
	}
	return out, left, attributeNotes(ctx, tx, tenantID, out)
}

// noteRevision is one stored manifest of one version.
type noteRevision struct {
	controlID string
	manifest  string
	by        *string
	at        *time.Time
}

// attributeNotes fills each version's NoteBy and NoteAt from the manifests:
// the author of a note is whoever uploaded the first manifest, in the unbroken
// run ending at that version, that reads the same.
func attributeNotes(ctx context.Context, tx pgx.Tx, tenantID uuid.UUID, versions []ControlVersion) error {
	ids := make([]string, len(versions))
	for i, v := range versions {
		ids[i] = v.ControlID
	}
	rows, err := tx.Query(ctx, `
		SELECT id, manifest, by, at
		FROM (
			SELECT control_id::text AS id, bundle_manifest_yaml AS manifest,
			       bundle_uploaded_by AS by, bundle_uploaded_at AS at, replaced_at
			FROM control_manifest_revisions
			WHERE tenant_id = $1 AND control_id = ANY($2::uuid[])
			UNION ALL
			SELECT id::text, bundle_manifest_yaml, bundle_uploaded_by, bundle_uploaded_at, 'infinity'
			FROM controls
			WHERE tenant_id = $1 AND id = ANY($2::uuid[])
		) m
		ORDER BY replaced_at`, tenantID, ids)
	if err != nil {
		return fmt.Errorf("controldetail: read version manifests: %w", err)
	}
	defer rows.Close()
	manifests := map[string][]noteRevision{}
	for rows.Next() {
		var m noteRevision
		if err := rows.Scan(&m.controlID, &m.manifest, &m.by, &m.at); err != nil {
			return fmt.Errorf("controldetail: scan version manifest: %w", err)
		}
		manifests[m.controlID] = append(manifests[m.controlID], m)
	}
	if err := rows.Err(); err != nil {
		return fmt.Errorf("controldetail: read version manifests: %w", err)
	}
	var note string
	var by *string
	var at *time.Time
	// versions is newest first; walk it oldest first.
	for i := len(versions) - 1; i >= 0; i-- {
		for _, m := range manifests[versions[i].ControlID] {
			if next := manifestNote(m.manifest); next != note {
				note, by, at = next, m.by, m.at
			}
		}
		// The row's note must be the one the manifests explain.
		if v := versions[i].AnchorFitNote; v != nil && note != "" && strings.TrimSpace(*v) == note {
			versions[i].NoteBy, versions[i].NoteAt = by, at
		}
	}
	return nil
}

// manifestNote is the anchor_fit_note of a control.yaml, empty when it has
// none or does not parse.
func manifestNote(raw string) string {
	var m struct {
		Note string `yaml:"anchor_fit_note"`
	}
	if err := yaml.Unmarshal([]byte(raw), &m); err != nil {
		return ""
	}
	return strings.TrimSpace(m.Note)
}

// Versions handles GET /v1/controls/{id}/versions. ?note_authors=false skips
// note_by and note_at, which cost a parse of every stored manifest; the control
// page, which needs only links_left_behind, asks for that (#3373).
func (h *Handler) Versions(w http.ResponseWriter, r *http.Request) {
	ctx, controlID, ok := guardAndResolvePathControl(w, r)
	if !ok {
		return
	}
	versions, left, err := h.versions.VersionsForControl(ctx, controlID, r.URL.Query().Get("note_authors") != "false")
	if errors.Is(err, errControlNotFound) {
		httpresp.WriteError(w, http.StatusNotFound, "control not found")
		return
	}
	if err != nil {
		httperr.WriteInternal(w, r, "controldetail versions", err)
		return
	}
	httpresp.WriteJSON(w, http.StatusOK, ControlVersionsResponse{
		ControlID: controlID.String(), Versions: versions, Count: len(versions),
		LinksLeftBehind: left,
	})
}
