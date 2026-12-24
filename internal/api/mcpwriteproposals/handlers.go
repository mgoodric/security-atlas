// Package mcpwriteproposals serves the slice-173 HTTP API for the MCP
// write-proposals approval flow. Routes (registered onto the platform
// root router by internal/api/httpserver.go):
//
//	POST   /v1/mcp/write-proposals              create draft (called by MCP write tools)
//	GET    /v1/mcp/write-proposals              list (operator approval queue)
//	GET    /v1/mcp/write-proposals/{id}         get one
//	POST   /v1/mcp/write-proposals/{id}/confirm operator approves; applier runs
//	POST   /v1/mcp/write-proposals/{id}/reject  operator rejects
//	POST   /v1/mcp/write-proposals/{id}/withdraw filer withdraws their own
//
// AuthZ:
//   - POST /v1/mcp/write-proposals — admin or grc_engineer, as OPA admits
//     (#3031). The MCP server proxies the caller's bearer, so the
//     operator's own role decides.
//   - confirm / reject — REQUIRE a tenant admin (authz.IsTenantAdmin, the
//     role set OPA admits on these two routes, #2428; grc_engineer files
//     but does not decide, #3031). Mirrors slice-021 exception approval
//     (AC-3 segregation gate).
//   - confirm - also REQUIRES a web-app sign-in (#3230), enforced in the
//     router (internal/api/websignin_gate.go), so an assistant cannot
//     confirm its own proposal. The person it acted for still may, in the
//     web app (docs/audit-log/3230-web-sign-in-confirm-decisions.md).
//   - withdraw — admin or grc_engineer (the roles that file), and only the
//     person who filed it (#3228).
//   - list / get — any authenticated bearer; RLS scopes to caller's tenant.
//     list?mine=true returns only the caller's own.
//
// Wire shapes mirror the store layer, except tool_input: responses include
// it, since the operator needs it to decide, but its payload is evidence
// content, so it is redacted or withheld on the way out (Store.Shown). The
// stored input, which confirm applies, is not changed.

package mcpwriteproposals

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"os"
	"strings"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"

	"github.com/mgoodric/security-atlas/internal/api/authctx"
	"github.com/mgoodric/security-atlas/internal/api/credstore"
	"github.com/mgoodric/security-atlas/internal/api/httperr"
	"github.com/mgoodric/security-atlas/internal/api/httpresp"
	"github.com/mgoodric/security-atlas/internal/approval"
	"github.com/mgoodric/security-atlas/internal/authz"
	"github.com/mgoodric/security-atlas/internal/evidence/ingest"
	"github.com/mgoodric/security-atlas/internal/featureflag"
	"github.com/mgoodric/security-atlas/internal/mcp/writeproposals"
	"github.com/mgoodric/security-atlas/internal/risk"
	"github.com/mgoodric/security-atlas/internal/tenancy"
)

// Handler bundles the slice-173 routes over a single writeproposals.Store.
type Handler struct {
	store *writeproposals.Store
}

// New constructs a Handler.
func New(store *writeproposals.Store) *Handler { return &Handler{store: store} }

// ----- wire shapes -----

type createReq struct {
	ToolName       string          `json:"tool_name"`
	ToolInput      json.RawMessage `json:"tool_input"`
	AIModelName    string          `json:"ai_model_name"`
	AIModelVersion string          `json:"ai_model_version"`
}

type confirmReq struct {
	ReviewVersion string `json:"review_version"`
}

type rejectReq struct {
	Reason string `json:"reason"`
}

type proposalWire struct {
	ID             string          `json:"id"`
	TenantID       string          `json:"tenant_id"`
	ToolName       string          `json:"tool_name"`
	ToolInput      json.RawMessage `json:"tool_input"`
	State          string          `json:"state"`
	AIAssisted     bool            `json:"ai_assisted"`
	AIModelName    string          `json:"ai_model_name"`
	AIModelVersion string          `json:"ai_model_version"`
	HumanApproved  bool            `json:"human_approved"`
	HumanApprover  *string         `json:"human_approver,omitempty"`
	AppliedAt      *time.Time      `json:"applied_at,omitempty"`
	AppliedSubject *string         `json:"applied_subject,omitempty"`
	RejectedAt     *time.Time      `json:"rejected_at,omitempty"`
	RejectReason   *string         `json:"reject_reason,omitempty"`
	WithdrawnAt    *time.Time      `json:"withdrawn_at,omitempty"`
	CreatedBy      string          `json:"created_by"`
	// CreatedByPrincipal is who the assistant acted for (#3229); absent on
	// rows filed before #3228.
	CreatedByPrincipal *string   `json:"created_by_principal,omitempty"`
	CreatedAt          time.Time `json:"created_at"`
	UpdatedAt          time.Time `json:"updated_at"`
	// ApprovalURL is the proposal's page in the web app's Approvals queue,
	// on the filing response only (#3230).
	ApprovalURL string `json:"approval_url,omitempty"`
	// PayloadWithheld says why tool_input.payload is null when the stored
	// payload is not shown.
	PayloadWithheld string `json:"payload_withheld,omitempty"`
}

// wire is p as a response shows it. Every response carrying a proposal is
// built here.
func (h *Handler) wire(ctx context.Context, p writeproposals.Proposal) proposalWire {
	return wireFrom(ctx, h.store, p)
}

func wireFrom(ctx context.Context, store *writeproposals.Store, p writeproposals.Proposal) proposalWire {
	out := proposalWireFrom(p)
	out.ToolInput, out.PayloadWithheld = store.Shown(ctx, p)
	return out
}

func proposalWireFrom(p writeproposals.Proposal) proposalWire {
	out := proposalWire{
		ID:             p.ID.String(),
		TenantID:       p.TenantID.String(),
		ToolName:       p.ToolName,
		ToolInput:      p.ToolInput,
		State:          p.State,
		AIAssisted:     p.AIAssisted,
		AIModelName:    p.AIModelName,
		AIModelVersion: p.AIModelVersion,
		HumanApproved:  p.HumanApproved,
		HumanApprover:  p.HumanApprover,
		AppliedAt:      p.AppliedAt,
		AppliedSubject: p.AppliedSubject,
		RejectedAt:     p.RejectedAt,
		RejectReason:   p.RejectReason,
		WithdrawnAt:    p.WithdrawnAt,
		CreatedBy:      p.CreatedBy,
		CreatedAt:      p.CreatedAt,

		CreatedByPrincipal: p.CreatedByPrincipal,
		UpdatedAt:          p.UpdatedAt,
	}
	if len(out.ToolInput) == 0 {
		out.ToolInput = json.RawMessage("{}")
	}
	return out
}

// CreateProposal handles POST /v1/mcp/write-proposals.
//
// The MCP write tools dispatch through this endpoint. The bearer token's
// credential id is captured as `created_by` so the audit trail attributes
// the proposal to the operator who supplied the token to the MCP server.
func (h *Handler) CreateProposal(w http.ResponseWriter, r *http.Request) {
	ctx, cred, ok := h.tenantCredContext(r)
	if !ok {
		httpresp.WriteError(w, http.StatusUnauthorized, "tenant context missing")
		return
	}
	var req createReq
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		httpresp.WriteError(w, http.StatusBadRequest, "invalid JSON body")
		return
	}
	if !writeproposals.AllowedTools[req.ToolName] {
		httpresp.WriteError(w, http.StatusBadRequest, "unknown tool_name")
		return
	}
	if req.AIModelName == "" || req.AIModelVersion == "" {
		httpresp.WriteError(w, http.StatusBadRequest, "ai_model_name and ai_model_version are required")
		return
	}
	created, err := h.store.Create(ctx, writeproposals.CreateInput{
		ToolName:       req.ToolName,
		ToolInput:      req.ToolInput,
		AIModelName:    req.AIModelName,
		AIModelVersion: req.AIModelVersion,
		CreatedBy:      cred.ID,
		Principal:      credstore.PrincipalOf(cred),
	})
	if err != nil {
		h.writeCreateErr(w, r, err)
		return
	}
	wire := h.wire(ctx, created)
	wire.ApprovalURL = approvalURL(created.ID)
	httpresp.WriteJSON(w, http.StatusCreated, map[string]any{"proposal": wire})
}

// approvalURL is the web page where a person decides proposal id. Without
// ATLAS_PUBLIC_BASE_URL it is the path alone.
func approvalURL(id uuid.UUID) string {
	return strings.TrimRight(os.Getenv("ATLAS_PUBLIC_BASE_URL"), "/") + "/approvals/proposals/" + id.String()
}

// ListProposals handles GET /v1/mcp/write-proposals.
func (h *Handler) ListProposals(w http.ResponseWriter, r *http.Request) {
	ctx, cred, ok := h.tenantCredContext(r)
	if !ok {
		httpresp.WriteError(w, http.StatusUnauthorized, "tenant context missing")
		return
	}
	filter := writeproposals.ListFilter{
		State:    strings.TrimSpace(r.URL.Query().Get("state")),
		ToolName: strings.TrimSpace(r.URL.Query().Get("tool_name")),
	}
	if r.URL.Query().Get("mine") == "true" {
		owner := ownerOf(cred)
		filter.Owner = &owner
	}
	rows, err := h.store.List(ctx, filter)
	if err != nil {
		httperr.WriteInternal(w, r, "list proposals", err)
		return
	}
	out := make([]proposalWire, len(rows))
	store := h.store.RememberingRules()
	for i, p := range rows {
		out[i] = wireFrom(ctx, store, p)
	}
	httpresp.WriteJSON(w, http.StatusOK, map[string]any{"proposals": out, "count": len(out)})
}

// GetProposal handles GET /v1/mcp/write-proposals/{id}. can_decide says
// whether the caller may confirm or reject (#3229). review, the pending
// proposal in plain words with the values it would replace, is for those
// callers only: other roles may read a proposal but not the records it names.
func (h *Handler) GetProposal(w http.ResponseWriter, r *http.Request) {
	ctx, cred, ok := h.tenantCredContext(r)
	if !ok {
		httpresp.WriteError(w, http.StatusUnauthorized, "tenant context missing")
		return
	}
	id, err := uuid.Parse(chi.URLParam(r, "id"))
	if err != nil {
		httpresp.WriteError(w, http.StatusBadRequest, "id must be a UUID")
		return
	}
	p, err := h.store.Get(ctx, id)
	if err != nil {
		if errors.Is(err, writeproposals.ErrNotFound) {
			httpresp.WriteError(w, http.StatusNotFound, "proposal not found")
			return
		}
		httperr.WriteInternal(w, r, "get proposal", err)
		return
	}
	canDecide := authz.IsTenantAdmin(cred)
	body := map[string]any{"proposal": h.wire(ctx, p), "can_decide": canDecide}
	if canDecide && p.State == writeproposals.StateAIProposed {
		// A review that fails is left out, not fatal: the page then offers
		// rejection only.
		review, err := h.store.Review(ctx, p, confirmerOf(cred, ""))
		if err != nil {
			slog.WarnContext(ctx, "describe proposal", "proposal_id", p.ID, "error", err.Error())
		} else {
			// A refusal from the records reads as confirm's does; one about
			// the input keeps the reason naming the field.
			// One confirm would answer with a server error is only logged.
			if review.Refusal != nil {
				_, code, ok := applyErrStatus(review.Refusal)
				switch {
				case !ok:
					slog.WarnContext(ctx, "describe proposal: apply failed", "proposal_id", p.ID, "error", review.Refusal.Error())
					review.Blocked = "This proposal cannot be applied right now."
				case code != "invalid_input" && applyMessages[code] != "":
					review.Blocked = applyMessages[code]
				}
			}
			body["review"] = review
		}
	}
	httpresp.WriteJSON(w, http.StatusOK, body)
}

// ConfirmProposal handles POST /v1/mcp/write-proposals/{id}/confirm.
func (h *Handler) ConfirmProposal(w http.ResponseWriter, r *http.Request) {
	ctx, cred, ok := h.tenantCredContext(r)
	if !ok {
		httpresp.WriteError(w, http.StatusUnauthorized, "tenant context missing")
		return
	}
	if !authz.IsTenantAdmin(cred) {
		httpresp.WriteError(w, http.StatusForbidden, "admin role required")
		return
	}
	id, err := uuid.Parse(chi.URLParam(r, "id"))
	if err != nil {
		httpresp.WriteError(w, http.StatusBadRequest, "id must be a UUID")
		return
	}
	// The confirming person is handed to the applier, so a confirmed
	// acceptance approval runs the approval rule against them (#2105). The
	// principal is the actor the applier records, as REST records it
	// (#2371).
	// The version of the review the person was shown (#3229), required so
	// that an approval never applies over records they did not see (#3230).
	var req confirmReq
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil && !errors.Is(err, io.EOF) {
		httpresp.WriteError(w, http.StatusBadRequest, "invalid JSON body")
		return
	}
	if req.ReviewVersion == "" {
		httpresp.WriteError(w, http.StatusBadRequest,
			"review_version is required: read GET /v1/mcp/write-proposals/{id} and send its review.version")
		return
	}
	confirmed, err := h.store.ConfirmAs(ctx, id, cred.ID, confirmerOf(cred, req.ReviewVersion))
	if err != nil {
		h.writeTransitionErr(w, r, err)
		return
	}
	httpresp.WriteJSON(w, http.StatusOK, map[string]any{"proposal": h.wire(ctx, confirmed)})
}

// RejectProposal handles POST /v1/mcp/write-proposals/{id}/reject.
func (h *Handler) RejectProposal(w http.ResponseWriter, r *http.Request) {
	ctx, cred, ok := h.tenantCredContext(r)
	if !ok {
		httpresp.WriteError(w, http.StatusUnauthorized, "tenant context missing")
		return
	}
	if !authz.IsTenantAdmin(cred) {
		httpresp.WriteError(w, http.StatusForbidden, "admin role required")
		return
	}
	id, err := uuid.Parse(chi.URLParam(r, "id"))
	if err != nil {
		httpresp.WriteError(w, http.StatusBadRequest, "id must be a UUID")
		return
	}
	var req rejectReq
	if r.ContentLength > 0 {
		_ = json.NewDecoder(r.Body).Decode(&req)
	}
	rejected, err := h.store.RejectAs(ctx, id, req.Reason, ownerOf(cred))
	if err != nil {
		h.writeTransitionErr(w, r, err)
		return
	}
	httpresp.WriteJSON(w, http.StatusOK, map[string]any{"proposal": h.wire(ctx, rejected)})
}

// WithdrawProposal handles POST /v1/mcp/write-proposals/{id}/withdraw.
func (h *Handler) WithdrawProposal(w http.ResponseWriter, r *http.Request) {
	ctx, cred, ok := h.tenantCredContext(r)
	if !ok {
		httpresp.WriteError(w, http.StatusUnauthorized, "tenant context missing")
		return
	}
	id, err := uuid.Parse(chi.URLParam(r, "id"))
	if err != nil {
		httpresp.WriteError(w, http.StatusBadRequest, "id must be a UUID")
		return
	}
	withdrawn, err := h.store.Withdraw(ctx, id, ownerOf(cred))
	if err != nil {
		if errors.Is(err, writeproposals.ErrNotOwner) {
			httpresp.WriteError(w, http.StatusForbidden, err.Error())
			return
		}
		h.writeTransitionErr(w, r, err)
		return
	}
	httpresp.WriteJSON(w, http.StatusOK, map[string]any{"proposal": h.wire(ctx, withdrawn)})
}

// ----- helpers -----

func ownerOf(cred credstore.Credential) writeproposals.Owner {
	o := writeproposals.Owner{CredentialID: cred.ID, Principal: credstore.PrincipalOf(cred)}
	if u, ok := credstore.CallerUserID(cred); ok {
		o.UserID = u
	}
	return o
}

// writeCreateErr answers a refused filing. A missing or invalid field is a
// 400 naming it (#3228), whatever status confirm would give it, and keeps
// confirm's code. A state conflict stays 409.
func (h *Handler) writeCreateErr(w http.ResponseWriter, r *http.Request, err error) {
	switch {
	case errors.Is(err, writeproposals.ErrPendingCapExceeded):
		httpresp.WriteError(w, http.StatusTooManyRequests, "pending proposal cap exceeded: you already have the most proposals that may wait at once. "+
			"Free a place by withdrawing one (MCP: list_my_proposals, then withdraw_proposal; API: POST /v1/mcp/write-proposals/{id}/withdraw), "+
			"or ask a tenant admin to confirm or reject one.")
		return
	case errors.Is(err, writeproposals.ErrUnknownTool),
		errors.Is(err, writeproposals.ErrInvalidInput):
		httpresp.WriteError(w, http.StatusBadRequest, err.Error())
		return
	}
	status, code, ok := applyErrStatus(err)
	switch {
	case !ok:
		httperr.WriteInternal(w, r, "create proposal", err)
	case status >= http.StatusInternalServerError:
		// CWE-209: a 5xx body never carries the wrapped error.
		httpresp.WriteJSON(w, status, transitionErrBody{Error: "evidence ingest unavailable", Code: code})
	default:
		if status != http.StatusConflict {
			status = http.StatusBadRequest
		}
		httpresp.WriteJSON(w, status, transitionErrBody{Error: err.Error(), Code: code})
	}
}

func (h *Handler) writeTransitionErr(w http.ResponseWriter, r *http.Request, err error) {
	switch {
	case errors.Is(err, writeproposals.ErrNotFound):
		httpresp.WriteError(w, http.StatusNotFound, "proposal not found")
	case errors.Is(err, writeproposals.ErrWrongState):
		// #3229: the state it is in, so the second of two deciders is told
		// what the first did. Other 409s here carry other codes.
		body := transitionErrBody{Error: "proposal not in ai_proposed state", Code: CodeAlreadyDecided}
		var ws *writeproposals.WrongStateError
		if errors.As(err, &ws) {
			body.State = ws.State
		}
		httpresp.WriteJSON(w, http.StatusConflict, body)
	case errors.Is(err, writeproposals.ErrEvidenceRecorded):
		// #3287: ending it would leave its evidence behind; it stays pending.
		httpresp.WriteJSON(w, http.StatusConflict, transitionErrBody{
			Error:   err.Error() + ": a tenant admin confirms the proposal to close it",
			Code:    CodeEvidenceRecorded,
			Message: "The evidence this proposal wrote is already recorded, so it cannot be rejected or withdrawn. An admin can approve it to close it.",
		})
	case errors.Is(err, writeproposals.ErrReviewChanged):
		httpresp.WriteJSON(w, http.StatusConflict, transitionErrBody{
			Error: "This changed since you opened it. Check the values and decide again.",
			Code:  "review_changed",
		})
	case errors.Is(err, writeproposals.ErrUnknownTool):
		httpresp.WriteError(w, http.StatusBadRequest, err.Error())
	case errors.Is(err, writeproposals.ErrModuleOff):
		// #2175: the proposal stays pending until its module is back on.
		httpresp.WriteJSON(w, http.StatusConflict, transitionErrBody{
			Error: "The module this proposal writes into is switched off. It stays pending; switch the module on in Admin > Features to apply it.",
			Code:  "module_switched_off",
		})
	case errors.Is(err, featureflag.ErrStoreUnavailable):
		// #2575: the module switch could not be read. The proposal stays
		// pending rather than apply into a module that may be off.
		httperr.WriteCodedStatus(w, r, http.StatusServiceUnavailable, "module switch", err, "module_state_unavailable")
	default:
		if status, code, ok := applyErrStatus(err); ok {
			// #3229: the chain goes to the log; a person reads Message.
			slog.WarnContext(r.Context(), "mcp proposal confirm refused",
				"proposal_id", chi.URLParam(r, "id"), "code", code, "error", err.Error())
			if status >= http.StatusInternalServerError {
				// CWE-209: a 5xx body never carries the wrapped error.
				httpresp.WriteJSON(w, status, transitionErrBody{Error: "evidence ingest unavailable", Code: code})
				return
			}
			body := transitionErrBody{Error: err.Error(), Code: code, Message: applyMessages[code]}
			if body.Message == "" {
				body.Message = "The change could not be applied."
			}
			if errors.Is(err, risk.ErrAcceptanceSelfApproval) {
				body.Reason = httpresp.CodeSelfApproval
				body.Message = "You cannot approve your own request."
			}
			httpresp.WriteJSON(w, status, body)
			return
		}
		httperr.WriteInternal(w, r, "transition", err)
	}
}

// transitionErrBody is the error shape for a confirm refused by the
// applier. Code is stable; clients route on it, not on Error. Reason narrows
// a Code that covers several refusals: "self_approval" on an
// "approval_refused" because the approver is the proposer (#3261).
type transitionErrBody struct {
	Error  string `json:"error"`
	Code   string `json:"code"`
	Reason string `json:"reason,omitempty"`
	State  string `json:"state,omitempty"`
	// Message is the refusal in plain words, for a person (#3229).
	Message string `json:"message,omitempty"`
}

// applyMessages is the plain sentence of each applyErrStatus code.
var applyMessages = map[string]string{
	"score_validation_failed":     "The score is not valid for this methodology.",
	"treatment_validation_failed": "The risk does not meet what this treatment needs. Mitigate needs a linked control or action plan.",
	"invalid_input":               "Part of this proposal is not valid, or names a record that does not exist.",
	"transition_not_allowed":      "The risk is no longer in a state that allows this change.",
	"approval_refused":            "You are not allowed to approve this change.",
	"hierarchy_cycle":             "This link would put a risk beneath itself.",
	"hierarchy_validation_failed": "These risks cannot be linked. Check their levels.",
	"risk_not_found":              "A risk this proposal names no longer exists.",
	"link_not_found":              "These two risks are not linked.",
	"observed_at_skew":            "The evidence was observed too long ago, or in the future, to be accepted now.",
	"schema_validation_failed":    "The evidence does not have the content its kind requires.",
	"unknown_evidence_kind":       "This kind of evidence is not registered.",
	"schema_unusable":             "The schema registered for this kind of evidence cannot be used. Ask an administrator to fix it.",
	"missing_field":               "The evidence is missing a required value.",
	"oversized_payload":           "The evidence is too large.",
	"scope_violation":             "Your credential is not allowed to add this evidence.",
	"idempotency_mismatch":        "Different evidence was already recorded for this proposal.",
	"ingest_unavailable":          "Evidence cannot be added right now. Try again.",
	httpresp.CodeConcurrentFreeze: "An audit period was being frozen. Try again.",
}

// CodeAlreadyDecided is the code of a confirm, reject or withdraw of a
// proposal that is no longer pending.
const CodeAlreadyDecided = "already_decided"

// CodeEvidenceRecorded is the code of a reject or withdraw of a proposal
// whose own evidence is already in the ledger.
const CodeEvidenceRecorded = "evidence_already_recorded"

// applyErrStatus maps an applier refusal on confirm to a status and a
// stable code. The evidence appliers return ingest's sentinels (#1751), so
// the codes match the REST push surface (internal/api/evidence/http.go);
// an unknown kind is a 400 here because the proposal's input is at fault,
// not a precondition the caller can fix by registering a schema first.
// The risk appliers' treatment-validation refusal carries the code
// POST /v1/risks uses (internal/api/risks/handlers.go, #1844). The
// hierarchy-link appliers' refusals take the statuses
// POST /v1/risks/{id}/children returns (#1748). The treatment applier's
// transition refusals take the statuses the #2105 transition routes return.
func applyErrStatus(err error) (int, string, bool) {
	if status, code, ok := scoreErrStatus(err); ok {
		return status, code, true
	}
	switch {
	case risk.IsTreatmentValidation(err):
		return http.StatusBadRequest, "treatment_validation_failed", true
	case risk.IsTransitionInput(err):
		return http.StatusBadRequest, "invalid_input", true
	case errors.Is(err, risk.ErrTransitionState):
		return http.StatusConflict, "transition_not_allowed", true
	case risk.IsApprovalRefusal(err):
		return http.StatusForbidden, "approval_refused", true
	case errors.Is(err, risk.ErrAggregationCycle):
		return http.StatusConflict, "hierarchy_cycle", true
	case risk.IsChildLinkValidation(err):
		return http.StatusBadRequest, "hierarchy_validation_failed", true
	case errors.Is(err, risk.ErrNotFound), errors.Is(err, risk.ErrChildrenNotFound):
		return http.StatusNotFound, "risk_not_found", true
	case errors.Is(err, risk.ErrLinkNotFound):
		return http.StatusNotFound, "link_not_found", true
	case errors.Is(err, ingest.ErrObservedAtSkew):
		return http.StatusBadRequest, "observed_at_skew", true
	case errors.Is(err, ingest.ErrValidation):
		return http.StatusBadRequest, "schema_validation_failed", true
	case errors.Is(err, ingest.ErrUnknownKind):
		return http.StatusBadRequest, "unknown_evidence_kind", true
	case errors.Is(err, ingest.ErrRegistryUnavailable):
		return http.StatusServiceUnavailable, "ingest_unavailable", true
	case errors.Is(err, ingest.ErrSchemaUnusable):
		return http.StatusUnprocessableEntity, httpresp.CodeSchemaUnusable, true
	case errors.Is(err, ingest.ErrMissingField):
		return http.StatusBadRequest, "missing_field", true
	case errors.Is(err, ingest.ErrOversized):
		return http.StatusRequestEntityTooLarge, "oversized_payload", true
	case errors.Is(err, ingest.ErrScopeViolation):
		return http.StatusForbidden, "scope_violation", true
	case errors.Is(err, ingest.ErrIdempotencyMismatch):
		return http.StatusConflict, "idempotency_mismatch", true
	case errors.Is(err, ingest.ErrConcurrentFreeze):
		// #3060: an audit period froze while the confirm was open;
		// nothing was written, and a retry succeeds.
		return http.StatusConflict, httpresp.CodeConcurrentFreeze, true
	case errors.Is(err, writeproposals.ErrInvalidInput):
		return http.StatusBadRequest, "invalid_input", true
	case errors.Is(err, writeproposals.ErrIngestUnavailable):
		return http.StatusServiceUnavailable, "ingest_unavailable", true
	}
	return 0, "", false
}

// scoreErrStatus maps a create_risk score refusal to the status
// POST /v1/risks returns for it (internal/api/risks/handlers.go): 422 for a
// score field that is not a number in range, 400 for an unknown
// methodology or a score that fails its methodology's schema (#2502).
func scoreErrStatus(err error) (int, string, bool) {
	switch {
	case errors.Is(err, risk.ErrScoreNotNumeric):
		return http.StatusUnprocessableEntity, "score_validation_failed", true
	case errors.Is(err, risk.ErrInvalidMethodology),
		errors.Is(err, risk.ErrInherentScoreInvalid):
		return http.StatusBadRequest, "score_validation_failed", true
	}
	return 0, "", false
}

func (h *Handler) tenantCredContext(r *http.Request) (context.Context, credstore.Credential, bool) {
	cred, ok := authctx.CredentialFromContext(r.Context())
	if !ok || cred.TenantID == "" {
		return nil, credstore.Credential{}, false
	}
	if _, err := tenancy.TenantFromContext(r.Context()); err != nil {
		return nil, credstore.Credential{}, false
	}
	return r.Context(), cred, true
}

// confirmerOf is the person behind cred, as a confirm and its review see
// them.
func confirmerOf(cred credstore.Credential, reviewVersion string) writeproposals.Confirmer {
	return writeproposals.Confirmer{
		ReviewVersion: reviewVersion,
		Approver: approval.Approver{
			UserID:       credstore.MinterUserID(cred),
			CredentialID: cred.ID,
		},
		Principal: credstore.PrincipalOf(cred),
	}
}
