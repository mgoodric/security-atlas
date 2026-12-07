// Issue #3161 — POST /v1/controls/{id}/carry-forward.
//
// A superseding upload mints a new control id and leaves every row keyed on
// the old one behind. This route re-points the safe set of those rows to the
// control's successor in one transaction (control.Store.CarryForward). The
// per-table keep/move call is in
// docs/audit-log/3161-control-carry-forward-decisions.md.
//
// Authz: tenant admin only. The authz middleware resolves the path to
// write-on-controls, which OPA also admits to grc_engineer (not to
// control_owner), so the handler checks authz.IsTenantAdmin as the gate (the same live-role check
// GET /v1/admin/controls/held-back uses).
package controls

import (
	"context"
	"errors"
	"net/http"

	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"

	"github.com/mgoodric/security-atlas/internal/api/authctx"
	"github.com/mgoodric/security-atlas/internal/api/credstore"
	"github.com/mgoodric/security-atlas/internal/api/httperr"
	"github.com/mgoodric/security-atlas/internal/api/httpresp"
	"github.com/mgoodric/security-atlas/internal/authz"
	"github.com/mgoodric/security-atlas/internal/control"
)

// carryForwarder is the store seam; control.Store satisfies it.
type carryForwarder interface {
	CarryForward(ctx context.Context, oldID uuid.UUID, actor string, ownerActor uuid.UUID, dryRun bool) (control.CarryForwardResult, error)
}

// CarryForwardHandler serves POST /v1/controls/{id}/carry-forward.
type CarryForwardHandler struct {
	store carryForwarder
}

// NewCarryForwardHandler wires the handler over the control store.
func NewCarryForwardHandler(store carryForwarder) *CarryForwardHandler {
	return &CarryForwardHandler{store: store}
}

// Carry handles POST /v1/controls/{id}/carry-forward[?dry_run=true].
func (h *CarryForwardHandler) Carry(w http.ResponseWriter, r *http.Request) {
	cred, ok := authctx.CredentialFromContext(r.Context())
	if !ok {
		httpresp.WriteError(w, http.StatusUnauthorized, "missing credential")
		return
	}
	if !authz.IsTenantAdmin(cred) {
		httpresp.WriteError(w, http.StatusForbidden, "tenant-admin role required")
		return
	}
	id, err := uuid.Parse(chi.URLParam(r, "id"))
	if err != nil {
		httpresp.WriteError(w, http.StatusBadRequest, "control id must be a uuid")
		return
	}
	dryRun := false
	switch v := r.URL.Query().Get("dry_run"); v {
	case "", "false":
	case "true":
		dryRun = true
	default:
		httpresp.WriteError(w, http.StatusBadRequest, "dry_run must be true or false")
		return
	}
	// The tenancy middleware already put the credential's tenant in the
	// request context; the store reads it from there.
	// The text actor is the bare users(id) for a person (credstore.
	// PrincipalOf), as the risk and exception writers record it, so the
	// unified log resolves the name and the actor filter matches. The owner
	// ledger wants a users(id) uuid: uuid.Nil for a caller that is not a
	// user, which a real run that moves an owner refuses.
	ownerActor, _ := credstore.CallerUserID(cred)
	res, err := h.store.CarryForward(r.Context(), id, credstore.PrincipalOf(cred), ownerActor, dryRun)
	switch {
	case errors.Is(err, control.ErrControlNotFound):
		httpresp.WriteError(w, http.StatusNotFound, "control not found")
	case errors.Is(err, control.ErrNoSuccessor):
		httpresp.WriteError(w, http.StatusConflict, "control has no successor: it is the active version of its bundle")
	case errors.Is(err, control.ErrActorNotUser):
		httpresp.WriteError(w, http.StatusForbidden, "carrying an owner assignment forward requires a user credential")
	case err != nil:
		httperr.WriteInternal(w, r, "carry forward control links", err)
	default:
		httpresp.WriteJSON(w, http.StatusOK, res)
	}
}
