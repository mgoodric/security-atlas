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
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/mgoodric/security-atlas/internal/api/httperr"
	"github.com/mgoodric/security-atlas/internal/api/httpresp"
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
}

// ControlVersionsResponse is the body of GET /v1/controls/{id}/versions.
type ControlVersionsResponse struct {
	ControlID string           `json:"control_id"`
	Versions  []ControlVersion `json:"versions"`
	Count     int              `json:"count"`
}

type controlVersionReader interface {
	VersionsForControl(ctx context.Context, controlID uuid.UUID) ([]ControlVersion, error)
}

// VersionsForControl reads the revisions of controlID's bundle. It returns
// errControlNotFound when controlID is not a control of the tenant in ctx.
func (s *Store) VersionsForControl(ctx context.Context, controlID uuid.UUID) ([]ControlVersion, error) {
	tenantStr, err := tenancy.TenantFromContext(ctx)
	if err != nil {
		return nil, err
	}
	tenantID, err := uuid.Parse(tenantStr)
	if err != nil {
		return nil, fmt.Errorf("controldetail: parse tenant id: %w", err)
	}
	tx, err := s.pool.BeginTx(ctx, pgx.TxOptions{AccessMode: pgx.ReadOnly})
	if err != nil {
		return nil, fmt.Errorf("controldetail: begin tx: %w", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	if err := tenancy.ApplyTenant(ctx, tx); err != nil {
		return nil, err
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
		return nil, fmt.Errorf("controldetail: list versions: %w", err)
	}
	defer rows.Close()
	var out []ControlVersion
	for rows.Next() {
		var v ControlVersion
		if err := rows.Scan(&v.ControlID, &v.Version, &v.Current, &v.AnchorFit, &v.AnchorFitNote,
			&v.SCFID, &v.SCFRelease, &v.UploadedBy, &v.UploadedAt); err != nil {
			return nil, fmt.Errorf("controldetail: scan version: %w", err)
		}
		out = append(out, v)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("controldetail: list versions: %w", err)
	}
	if len(out) == 0 {
		return nil, errControlNotFound
	}
	return out, nil
}

// Versions handles GET /v1/controls/{id}/versions.
func (h *Handler) Versions(w http.ResponseWriter, r *http.Request) {
	ctx, controlID, ok := guardAndResolvePathControl(w, r)
	if !ok {
		return
	}
	versions, err := h.versions.VersionsForControl(ctx, controlID)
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
	})
}
