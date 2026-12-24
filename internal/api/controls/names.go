// Issue #3344 — GET /v1/controls/names.
//
// GET /v1/controls lists active versions only, so a screen holding the id of
// a superseded version (an exception, a risk link, an activity row) could not
// name it. This read covers every version that has an own ID, superseded ones
// included, and carries only what names one.
//
// Authz: resource "controls", action "read", the same OPA admit as
// GET /v1/controls.

package controls

import (
	"context"
	"net/http"

	"github.com/google/uuid"

	"github.com/mgoodric/security-atlas/internal/api/httperr"
	"github.com/mgoodric/security-atlas/internal/api/httpresp"
	"github.com/mgoodric/security-atlas/internal/db/dbx"
	"github.com/mgoodric/security-atlas/internal/tenancy"
)

type controlNameLister interface {
	ListNames(ctx context.Context) ([]dbx.ListControlNamesRow, error)
}

// NamesHandler exposes GET /v1/controls/names.
type NamesHandler struct {
	store controlNameLister
}

// NewNamesHandler wires the handler over the control store.
func NewNamesHandler(store controlNameLister) *NamesHandler {
	return &NamesHandler{store: store}
}

type controlNameWire struct {
	ID           string `json:"id"`
	Title        string `json:"title"`
	SCFID        string `json:"scf_id"`
	BundleID     string `json:"bundle_id"`
	OrgControlID string `json:"org_control_id"`
}

type controlNamesResp struct {
	Controls []controlNameWire `json:"controls"`
}

// List handles GET /v1/controls/names.
func (h *NamesHandler) List(w http.ResponseWriter, r *http.Request) {
	if _, err := tenancy.TenantFromContext(r.Context()); err != nil {
		httpresp.WriteError(w, http.StatusUnauthorized, "tenant context missing")
		return
	}
	rows, err := h.store.ListNames(r.Context())
	if err != nil {
		httperr.WriteInternal(w, r, "list control names", err)
		return
	}
	out := make([]controlNameWire, len(rows))
	for i, c := range rows {
		n := controlNameWire{
			ID:           uuid.UUID(c.ID.Bytes).String(),
			Title:        c.Title,
			BundleID:     c.BundleID,
			OrgControlID: c.OrgControlID,
		}
		if c.ScfID != nil {
			n.SCFID = *c.ScfID
		}
		out[i] = n
	}
	httpresp.WriteJSON(w, http.StatusOK, controlNamesResp{Controls: out})
}

// TEST ONLY (atlas#3380 measurement); never merged.
