package auditnotes

// Severity and close time of an audit finding (#3385).
//
//	POST /v1/audit-notes/{id}/finding-events   rate or close a finding
//
// The thread response carries the same state on each finding note. Finding
// state is returned only to approvers (admin, grc_engineer) and to auditors
// assigned to the note's audit period.

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strings"

	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"

	"github.com/mgoodric/security-atlas/internal/api/authctx"
	"github.com/mgoodric/security-atlas/internal/api/credstore"
	"github.com/mgoodric/security-atlas/internal/api/httperr"
	"github.com/mgoodric/security-atlas/internal/api/httpresp"
	"github.com/mgoodric/security-atlas/internal/audit/notes"
	"github.com/mgoodric/security-atlas/internal/authz"
	"github.com/mgoodric/security-atlas/internal/identity"
	"github.com/mgoodric/security-atlas/internal/tenancy"
)

const forbiddenFindingMessage = "Only an admin, the finding's author or an auditor assigned to this audit period can rate or close it"

type assignmentLister interface {
	AuditPeriodIDsFor(ctx context.Context, userID string) ([]uuid.UUID, error)
}

// WithAssignments wires the auditor-assignment lookup. Without it no auditor
// counts as assigned, so no caller may post auditor_only notes.
func (h *Handler) WithAssignments(a assignmentLister) *Handler {
	h.assignments = a
	return h
}

type findingEventWire struct {
	Kind      string `json:"kind"`
	Severity  string `json:"severity,omitempty"`
	Reason    string `json:"reason,omitempty"`
	Actor     string `json:"actor"`
	CreatedAt string `json:"created_at"`
}

type findingWire struct {
	Severity  string             `json:"severity,omitempty"`
	ClosedAt  string             `json:"closed_at,omitempty"`
	CanRecord bool               `json:"can_record"`
	History   []findingEventWire `json:"history"`
}

func findingWireFrom(s notes.FindingState, canRecord bool) *findingWire {
	const layout = "2006-01-02T15:04:05.000Z"
	w := &findingWire{Severity: s.Severity, CanRecord: canRecord, History: []findingEventWire{}}
	if s.ClosedAt != nil {
		w.ClosedAt = s.ClosedAt.UTC().Format(layout)
	}
	for _, e := range s.History {
		w.History = append(w.History, findingEventWire{
			Kind: e.Kind, Severity: e.Severity, Reason: e.Reason, Actor: e.Actor,
			CreatedAt: e.CreatedAt.UTC().Format(layout),
		})
	}
	return w
}

// assignedPeriods is the set of audit periods cred is an assigned auditor of.
// It is empty for a caller without the auditor role.
func (h *Handler) assignedPeriods(ctx context.Context, cred credstore.Credential) (map[uuid.UUID]bool, error) {
	out := map[uuid.UUID]bool{}
	user, isUser := identity.UserID(cred.UserID)
	if h.assignments == nil || !isUser || !slices.Contains(authz.TenantRoleLabels(cred), string(authz.RoleAuditor)) {
		return out, nil
	}
	ids, err := h.assignments.AuditPeriodIDsFor(ctx, user.String())
	if err != nil {
		return nil, fmt.Errorf("auditnotes: assignments: %w", err)
	}
	for _, id := range ids {
		out[id] = true
	}
	return out, nil
}

func (h *Handler) findingActor(ctx context.Context, cred credstore.Credential) (notes.FindingActor, error) {
	periods, err := h.assignedPeriods(ctx, cred)
	if err != nil {
		return notes.FindingActor{}, err
	}
	return notes.FindingActor{UserID: cred.UserID, IsAdmin: authz.IsTenantAdmin(cred), AssignedPeriods: periods}, nil
}

// seesFindingState reports whether the thread shows cred the rating and close
// of finding n. actor is h.findingActor(cred).
func seesFindingState(cred credstore.Credential, actor notes.FindingActor, n notes.Note) bool {
	return authz.IsTenantApprover(cred) || actor.AssignedPeriods[n.AuditPeriodID]
}

// attachFindings sets the Finding field of each finding note the caller may
// see it on. out[i] is the wire form of rows[i].
func (h *Handler) attachFindings(ctx context.Context, cred credstore.Credential, rows []notes.Note, out []noteWire) error {
	if h.findings == nil || !slices.ContainsFunc(rows, notes.IsFinding) {
		return nil
	}
	actor, err := h.findingActor(ctx, cred)
	if err != nil {
		return err
	}
	var visible []int
	var ids []uuid.UUID
	for i, n := range rows {
		if notes.IsFinding(n) && seesFindingState(cred, actor, n) {
			visible = append(visible, i)
			ids = append(ids, n.ID)
		}
	}
	if len(ids) == 0 {
		return nil
	}
	states, err := h.findings.FindingStates(ctx, ids)
	if err != nil {
		return err
	}
	for _, i := range visible {
		out[i].Finding = findingWireFrom(states[rows[i].ID], actor.MayRecord(rows[i]))
	}
	return nil
}

type findingEventReq struct {
	Kind     string `json:"kind"`
	Severity string `json:"severity,omitempty"`
	Reason   string `json:"reason,omitempty"`
}

// RecordFindingEvent handles POST /v1/audit-notes/{id}/finding-events.
func (h *Handler) RecordFindingEvent(w http.ResponseWriter, r *http.Request) {
	ctx, cred, ok := h.authnContext(r)
	if !ok || cred.UserID == "" {
		httpresp.WriteError(w, http.StatusUnauthorized, "tenant context missing")
		return
	}
	noteID, err := uuid.Parse(chi.URLParam(r, "id"))
	if err != nil {
		httpresp.WriteError(w, http.StatusBadRequest, "audit note id must be a UUID")
		return
	}
	var req findingEventReq
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		httpresp.WriteError(w, http.StatusBadRequest, "invalid JSON body")
		return
	}
	actor, err := h.findingActor(ctx, cred)
	if err != nil {
		httperr.WriteInternal(w, r, "record finding event", err)
		return
	}
	state, err := h.store.RecordFindingEvent(ctx, noteID, actor,
		notes.FindingEventInput{Kind: req.Kind, Severity: req.Severity, Reason: req.Reason})
	if err != nil {
		switch {
		case errors.Is(err, notes.ErrNotFound):
			httpresp.WriteError(w, http.StatusNotFound, "audit note not found")
		case errors.Is(err, notes.ErrFindingDenied):
			httpresp.WriteError(w, http.StatusForbidden, forbiddenFindingMessage)
		case errors.Is(err, notes.ErrAlreadyClosed):
			httpresp.WriteError(w, http.StatusConflict, "this finding is already closed")
		case errors.Is(err, notes.ErrSeverityFixed):
			httpresp.WriteError(w, http.StatusConflict, "this finding is closed, so its severity can no longer change")
		case errors.Is(err, notes.ErrNotFinding):
			httpresp.WriteError(w, http.StatusBadRequest, "only a shared top-level finding note can be rated or closed")
		case errors.Is(err, notes.ErrInvalidKind):
			httpresp.WriteError(w, http.StatusBadRequest, "kind must be severity or closed")
		case errors.Is(err, notes.ErrInvalidSeverity):
			httpresp.WriteError(w, http.StatusBadRequest, "a severity event needs severity P0, P1, P2 or P3; a close takes none")
		case errors.Is(err, notes.ErrReasonRequired):
			httpresp.WriteError(w, http.StatusBadRequest, "a reason is required to close a finding or lower its severity")
		case errors.Is(err, notes.ErrReasonTooLong):
			httpresp.WriteError(w, http.StatusBadRequest, fmt.Sprintf("reason must be at most %d characters", notes.MaxReasonRunes))
		default:
			httperr.WriteInternal(w, r, "record finding event", err)
		}
		return
	}
	httpresp.WriteJSON(w, http.StatusCreated, map[string]any{"finding": findingWireFrom(state, true)})
}

type noteGetter interface {
	GetForReader(ctx context.Context, id uuid.UUID, callerUserID string) (notes.Note, error)
}

// findingNoteAttrs is PeriodResourceAttrs for
// POST /v1/audit-notes/{id}/finding-events: the audit period of the stored
// note, never one the request names. A note the caller cannot read in their
// tenant leaves the attribute unset, and the auditor rule denies.
func findingNoteAttrs(r *http.Request, store noteGetter) (map[string]any, error) {
	rest, ok := strings.CutPrefix(r.URL.Path, "/v1/audit-notes/")
	if !ok || r.Method != http.MethodPost {
		return nil, nil
	}
	raw, ok := strings.CutSuffix(rest, "/finding-events")
	if !ok {
		return nil, nil
	}
	id, err := uuid.Parse(raw)
	if err != nil {
		return nil, nil
	}
	cred, ok := authctx.CredentialFromContext(r.Context())
	if !ok || cred.UserID == "" {
		return nil, nil
	}
	if _, err := tenancy.TenantFromContext(r.Context()); err != nil {
		return nil, nil
	}
	n, err := store.GetForReader(r.Context(), id, cred.UserID)
	if errors.Is(err, notes.ErrNotFound) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("audit-notes period attrs: get note: %w", err)
	}
	return map[string]any{"audit_period_id": n.AuditPeriodID.String()}, nil
}
