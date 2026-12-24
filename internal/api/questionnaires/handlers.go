// Package questionnaires serves slice 155's tracer-bullet HTTP API.
//
// Routes (registered onto the platform root chi router by httpserver.go
// via the Mount-append convention — chi rejects two Mounts at "/"):
//
//	POST   /v1/questionnaires                       create empty draft
//	GET    /v1/questionnaires                       list tenant's questionnaires
//	POST   /v1/questionnaires/{id}/import-excel     parse xlsx + insert questions
//	GET    /v1/questionnaires/{id}                  read questionnaire + questions + answers
//	PATCH  /v1/questionnaires/{id}/answers/{qid}    upsert one answer
//	GET    /v1/questionnaires/{id}/suggestions      AnswerLibrary suggestion lookup
//	POST   /v1/questionnaires/{id}/export-pdf       render PDF
//	POST   /v1/questionnaires/{id}/answer-runs      run batch AI drafts
//	GET    /v1/questionnaires/{id}/answer-runs/{runId}
//	POST   /v1/questionnaires/{id}/answer-runs/{runId}/cancel
//	POST   /v1/questionnaires/{id}/answers/{qid}/ai-reject   discard unapproved draft
//
// Tenant scoping is enforced by RLS via the Store; every handler
// requires a TenantFromContext OK before any DB call.
package questionnaires

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"

	"github.com/mgoodric/security-atlas/internal/api/authctx"
	"github.com/mgoodric/security-atlas/internal/api/credstore"
	"github.com/mgoodric/security-atlas/internal/api/httperr"
	"github.com/mgoodric/security-atlas/internal/api/httpresp"
	"github.com/mgoodric/security-atlas/internal/approvalreset"
	"github.com/mgoodric/security-atlas/internal/authz"
	"github.com/mgoodric/security-atlas/internal/pdfrender"
	"github.com/mgoodric/security-atlas/internal/qaisuggest"
	"github.com/mgoodric/security-atlas/internal/qmapsuggest"
	"github.com/mgoodric/security-atlas/internal/questionnaire"
	"github.com/mgoodric/security-atlas/internal/scfrelease"
	"github.com/mgoodric/security-atlas/internal/tenancy"
)

// Handler bundles the slice-155 questionnaire routes against the Store, plus
// the slice-441 AI-suggestion routes against the qaisuggest.Service. The
// suggestion service is OPTIONAL — when nil (e.g. a deployment that has not
// wired local inference) the suggest/approve routes return 409 rather than
// panicking, so the rest of the questionnaire surface is unaffected.
type Handler struct {
	store          *questionnaire.Store
	suggest        *qaisuggest.Service
	mappingSuggest *qmapsuggest.Service
	answerRuns     *questionnaire.AnswerRunService
	// engine is the OPA engine the answer PATCH asks whether the caller
	// may read each cited record (#2653). Nil on unit-test servers, which
	// skip that check as they skip the authz middleware.
	engine *authz.Engine
}

// WithAuthz wires the OPA engine for the citation read check and returns h.
func (h *Handler) WithAuthz(engine *authz.Engine) *Handler {
	h.engine = engine
	return h
}

// New constructs a Handler without the AI-suggestion surface (slice 155 only).
func New(store *questionnaire.Store) *Handler {
	return &Handler{store: store}
}

// NewWithSuggest constructs a Handler wired with the slice-441 AI-suggestion
// service. When suggest is non-nil the suggest + approve routes are live.
func NewWithSuggest(store *questionnaire.Store, suggest *qaisuggest.Service) *Handler {
	return &Handler{store: store, suggest: suggest}
}

// NewWithAI constructs a Handler wired with both questionnaire AI surfaces:
// answer drafting (slice 441) and SCF mapping proposals (slice 755).
func NewWithAI(store *questionnaire.Store, suggest *qaisuggest.Service, mappingSuggest *qmapsuggest.Service) *Handler {
	return &Handler{store: store, suggest: suggest, mappingSuggest: mappingSuggest}
}

// NewWithAIAndAnswerRuns constructs a Handler wired with every questionnaire
// AI surface: answer drafting (slice 441), SCF mapping proposals (slice 755),
// and the slice-756 batch answer-run driver.
func NewWithAIAndAnswerRuns(store *questionnaire.Store, suggest *qaisuggest.Service, mappingSuggest *qmapsuggest.Service, answerRuns *questionnaire.AnswerRunService) *Handler {
	return &Handler{store: store, suggest: suggest, mappingSuggest: mappingSuggest, answerRuns: answerRuns}
}

// RegisterRoutes attaches the slice-155 routes directly onto the
// supplied chi.Router — the Mount-append convention from
// internal/api/httpserver.go. NEVER wrap with a second
// chi.NewRouter().Mount("/", ...) — chi panics on duplicate Mount at
// "/". The longest-literal-suffix routes are declared before the bare
// {id} route so chi's declaration-order match resolves them first.
func (h *Handler) RegisterRoutes(r chi.Router) {
	r.Post("/v1/questionnaires", h.Create)
	r.Get("/v1/questionnaires", h.List)
	r.Post("/v1/questionnaires/{id}/import-excel", h.ImportExcel)
	r.Get("/v1/questionnaires/{id}/suggestions", h.Suggestions)
	r.Post("/v1/questionnaires/{id}/export-pdf", h.ExportPDF)
	r.Post("/v1/questionnaires/{id}/answer-runs", h.StartAnswerRun)
	r.Get("/v1/questionnaires/{id}/answer-runs/{runId}", h.GetAnswerRun)
	r.Post("/v1/questionnaires/{id}/answer-runs/{runId}/cancel", h.CancelAnswerRun)
	// Slice 441 — AI-answer suggestion v0. The longest-literal-suffix routes
	// (answers/{qid}/ai-suggest, answers/{qid}/ai-approve) are declared before
	// the bare answers/{qid} PATCH so chi's declaration-order match resolves
	// them first.
	r.Post("/v1/questionnaires/{id}/answers/{qid}/ai-suggest", h.AISuggest)
	r.Post("/v1/questionnaires/{id}/answers/{qid}/ai-approve", h.AIApprove)
	r.Post("/v1/questionnaires/{id}/answers/{qid}/ai-reject", h.AIReject)
	r.Post("/v1/questionnaires/{id}/questions/{qid}/scf-mapping/ai-suggest", h.MappingSuggest)
	r.Post("/v1/questionnaires/{id}/questions/{qid}/scf-mapping/{proposalID}/approve", h.MappingApprove)
	r.Post("/v1/questionnaires/{id}/questions/{qid}/scf-mapping/{proposalID}/reject", h.MappingReject)
	r.Patch("/v1/questionnaires/{id}/answers/{qid}", h.UpsertAnswer)
	r.Get("/v1/questionnaires/{id}", h.Get)
}

// ===== POST /v1/questionnaires =====

type createRequest struct {
	Name           string `json:"name"`
	SourceLabel    string `json:"source_label"`
	SourceFilename string `json:"source_filename"`
}

// Create handles POST /v1/questionnaires.
func (h *Handler) Create(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	if _, err := tenancy.TenantFromContext(ctx); err != nil {
		httpresp.WriteError(w, http.StatusUnauthorized, "tenant context missing")
		return
	}
	var req createRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		httpresp.WriteError(w, http.StatusBadRequest, "request body must be JSON")
		return
	}
	if req.Name == "" {
		httpresp.WriteError(w, http.StatusBadRequest, "name is required")
		return
	}
	q, err := h.store.CreateQuestionnaire(ctx, questionnaire.CreateQuestionnaireParams{
		Name:           req.Name,
		SourceLabel:    req.SourceLabel,
		SourceFilename: req.SourceFilename,
	})
	if err != nil {
		httperr.WriteInternal(w, r, "questionnaires", err)
		return
	}
	httpresp.WriteJSON(w, http.StatusCreated, q)
}

// ===== GET /v1/questionnaires =====

func (h *Handler) List(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	if _, err := tenancy.TenantFromContext(ctx); err != nil {
		httpresp.WriteError(w, http.StatusUnauthorized, "tenant context missing")
		return
	}
	list, err := h.store.ListQuestionnaires(ctx)
	if err != nil {
		httperr.WriteInternal(w, r, "questionnaires", err)
		return
	}
	httpresp.WriteJSON(w, http.StatusOK, map[string]any{"questionnaires": list})
}

// ===== POST /v1/questionnaires/{id}/import-excel =====

// importResponse is the shape returned after a successful Excel import.
type importResponse struct {
	Questions       []questionnaire.Question `json:"questions"`
	UnmappedColumns []string                 `json:"unmapped_columns"`
}

// ImportExcel parses an inbound xlsx multipart upload and inserts the
// parsed questions onto the questionnaire. The handler caps the upload
// at MaxUploadBytes BEFORE invoking the parser (defense in depth — the
// parser also checks).
func (h *Handler) ImportExcel(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	if _, err := tenancy.TenantFromContext(ctx); err != nil {
		httpresp.WriteError(w, http.StatusUnauthorized, "tenant context missing")
		return
	}
	id := chi.URLParam(r, "id")
	if id == "" {
		httpresp.WriteError(w, http.StatusBadRequest, "id is required")
		return
	}

	// Cap body size BEFORE parsing the multipart form.
	r.Body = http.MaxBytesReader(w, r.Body, questionnaire.MaxUploadBytes)

	if err := r.ParseMultipartForm(questionnaire.MaxUploadBytes); err != nil {
		httpresp.WriteError(w, http.StatusRequestEntityTooLarge, "upload exceeds size cap")
		return
	}
	file, _, err := r.FormFile("file")
	if err != nil {
		httpresp.WriteError(w, http.StatusBadRequest, "missing file field")
		return
	}
	defer func() { _ = file.Close() }()

	raw, err := io.ReadAll(file)
	if err != nil {
		httpresp.WriteError(w, http.StatusBadRequest, "could not read upload")
		return
	}

	parsed, err := questionnaire.ParseExcel(raw)
	if err != nil {
		switch {
		case errors.Is(err, questionnaire.ErrUploadTooLarge),
			errors.Is(err, questionnaire.ErrDecompressedTooLarge):
			httpresp.WriteError(w, http.StatusRequestEntityTooLarge, err.Error())
		case errors.Is(err, questionnaire.ErrEmptyWorkbook),
			errors.Is(err, questionnaire.ErrNoHeaderRow),
			errors.Is(err, questionnaire.ErrTooManyRows),
			errors.Is(err, questionnaire.ErrTooManyColumns):
			httpresp.WriteError(w, http.StatusBadRequest, err.Error())
		default:
			httpresp.WriteError(w, http.StatusBadRequest, err.Error())
		}
		return
	}

	added, err := h.store.AddQuestionsFromParse(ctx, id, parsed.Questions)
	if err != nil {
		httperr.WriteInternal(w, r, "questionnaires", err)
		return
	}
	httpresp.WriteJSON(w, http.StatusCreated, importResponse{
		Questions:       added,
		UnmappedColumns: parsed.UnmappedColumns,
	})

}

// ===== GET /v1/questionnaires/{id} =====

// getResponse is the read-shape.
type getResponse struct {
	Questionnaire *questionnaire.Questionnaire `json:"questionnaire"`
	Questions     []questionnaire.Question     `json:"questions"`
}

// Get returns one questionnaire with its question + answer set.
func (h *Handler) Get(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	if _, err := tenancy.TenantFromContext(ctx); err != nil {
		httpresp.WriteError(w, http.StatusUnauthorized, "tenant context missing")
		return
	}
	id := chi.URLParam(r, "id")
	q, err := h.store.GetQuestionnaire(ctx, id)
	if errors.Is(err, questionnaire.ErrQuestionnaireNotFound) {
		httpresp.WriteError(w, http.StatusNotFound, "questionnaire not found")
		return
	}
	if err != nil {
		if httperr.ClientGone(w, r, err) {
			return
		}
		httperr.WriteInternal(w, r, "questionnaires", err)
		return
	}
	qs, err := h.store.ListQuestionsWithAnswers(ctx, id)
	if err != nil {
		if httperr.ClientGone(w, r, err) {
			return
		}
		httperr.WriteInternal(w, r, "questionnaires", err)
		return
	}
	httpresp.WriteJSON(w, http.StatusOK, getResponse{Questionnaire: q, Questions: qs})
}

// ===== PATCH /v1/questionnaires/{id}/answers/{qid} =====

type upsertAnswerRequest struct {
	AnswerValue   string `json:"answer_value"`
	Narrative     string `json:"narrative"`
	Citations     []any  `json:"citations"`
	AuthoredBy    string `json:"authored_by"`
	SaveToLibrary bool   `json:"save_to_library"`
	SCFAnchorID   string `json:"scf_anchor_id"`
	SourceLabel   string `json:"source_label"`
}

// UpsertAnswer writes the single answer for a question. SaveToLibrary
// optionally appends the canonical entry.
func (h *Handler) UpsertAnswer(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	if _, err := tenancy.TenantFromContext(ctx); err != nil {
		httpresp.WriteError(w, http.StatusUnauthorized, "tenant context missing")
		return
	}
	qid := chi.URLParam(r, "qid")
	if qid == "" {
		httpresp.WriteError(w, http.StatusBadRequest, "qid is required")
		return
	}
	var req upsertAnswerRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		httpresp.WriteError(w, http.StatusBadRequest, "request body must be JSON")
		return
	}
	citations, err := questionnaire.ParseCitations(req.Citations)
	if err != nil || !h.citationsReadable(r, citations) {
		httpresp.WriteError(w, http.StatusBadRequest, invalidCitationMsg)
		return
	}
	cred, _ := authctx.CredentialFromContext(ctx)
	a, err := h.store.UpsertAnswer(ctx, questionnaire.AnswerParams{
		QuestionID:      qid,
		AnswerValue:     req.AnswerValue,
		Narrative:       req.Narrative,
		Citations:       citations,
		AuthoredBy:      req.AuthoredBy,
		SaveToLibrary:   req.SaveToLibrary,
		SCFAnchorIDHint: req.SCFAnchorID,
		SourceLabel:     req.SourceLabel,
		Actor:           credstore.PrincipalOf(cred),
	})
	if errors.Is(err, questionnaire.ErrInvalidCitation) {
		httpresp.WriteError(w, http.StatusBadRequest, invalidCitationMsg)
		return
	}
	if errors.Is(err, questionnaire.ErrUnapprovedDraft) {
		httpresp.WriteError(w, http.StatusConflict,
			"an unapproved AI draft cannot be saved to the answer library; approve it first, or save without the library option")
		return
	}
	if err != nil {
		httperr.WriteInternal(w, r, "questionnaires", err)
		return
	}
	httpresp.WriteJSON(w, http.StatusOK, a)
}

// invalidCitationMsg is the one refusal for a malformed, absent, foreign or
// unreadable citation (#2653), so the PATCH cannot be used to learn whether
// an id exists.
const invalidCitationMsg = "each citation must be a control or evidence record you can read in this tenant"

// citationsReadable asks OPA whether the caller may read each cited record,
// as GET /v1/<type>/<id> would. Without an engine (unit-test servers) every
// citation passes, as every request passes the absent authz middleware.
// The middleware's resource-attribute hydration does not run here, so a
// rule that needs it (the auditor's assigned-period evidence) denies.
func (h *Handler) citationsReadable(r *http.Request, cites []questionnaire.Citation) bool {
	if h.engine == nil {
		return true
	}
	for _, c := range cites {
		in := authz.BuildInput(r, nil)
		in.Action = "read"
		in.Resource.Type = c.Type
		in.Resource.ID = c.ID
		in.Request.Method = http.MethodGet
		in.Request.Path = "/v1/" + c.Type + "/" + c.ID
		d, err := h.engine.Decide(r.Context(), in)
		if err != nil || !d.Allow {
			return false
		}
	}
	return true
}

// ===== GET /v1/questionnaires/{id}/suggestions?anchor=IAC-37&limit=10 =====

// Suggestions returns prior canonical answers for a given SCF anchor.
func (h *Handler) Suggestions(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	if _, err := tenancy.TenantFromContext(ctx); err != nil {
		httpresp.WriteError(w, http.StatusUnauthorized, "tenant context missing")
		return
	}
	anchor := r.URL.Query().Get("anchor")
	if anchor == "" {
		httpresp.WriteError(w, http.StatusBadRequest, "anchor query param is required")
		return
	}
	list, err := h.store.SuggestForAnchorWithPool(ctx, anchor, questionnaire.DefaultSuggestionLimit)
	if err != nil {
		httperr.WriteInternal(w, r, "questionnaires", err)
		return
	}
	httpresp.WriteJSON(w, http.StatusOK, map[string]any{"suggestions": list})
}

// ===== POST /v1/questionnaires/{id}/export-pdf =====

// ExportPDF renders the questionnaire to PDF.
func (h *Handler) ExportPDF(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	if _, err := tenancy.TenantFromContext(ctx); err != nil {
		httpresp.WriteError(w, http.StatusUnauthorized, "tenant context missing")
		return
	}
	id := chi.URLParam(r, "id")
	q, err := h.store.GetQuestionnaire(ctx, id)
	if errors.Is(err, questionnaire.ErrQuestionnaireNotFound) {
		httpresp.WriteError(w, http.StatusNotFound, "questionnaire not found")
		return
	}
	if err != nil {
		if httperr.ClientGone(w, r, err) {
			return
		}
		httperr.WriteInternal(w, r, "questionnaires", err)
		return
	}
	items, err := h.store.ListQuestionsWithAnswers(ctx, id)
	if err != nil {
		if httperr.ClientGone(w, r, err) {
			return
		}
		httperr.WriteInternal(w, r, "questionnaires", err)
		return
	}
	in := questionnaire.PDFInput{
		QuestionnaireName: q.Name,
		SourceLabel:       q.SourceLabel,
		GeneratedAt:       time.Now().UTC().Format(time.RFC3339),
		Items:             questionnaire.PDFItems(items),
	}

	// The render budget + concurrency cap live on the shared pdfrender
	// limiter (slice 475); questionnaire.RenderPDF routes through it. We do
	// NOT apply a second deadline here — the limiter owns it.
	buf, err := questionnaire.RenderPDF(pdfrender.WithExport(r.Context(), "questionnaire", r.URL.Path), in)
	if err != nil {
		if writePDFDegradation(w, r, err) || httperr.ClientGone(w, r, err) {
			return
		}
		httperr.WriteInternal(w, r, "questionnaires", err)
		return
	}
	w.Header().Set("Content-Type", "application/pdf")
	_, _ = w.Write(buf)
}

// ===== POST /v1/questionnaires/{id}/answers/{qid}/ai-suggest =====
//
// Slice 441 — generate a cited AI DRAFT answer for one question. The draft is
// persisted as ai_assisted=TRUE, human_approved=FALSE (NOT returned to a
// customer; not approved). Constitutional invariants (no fabricated coverage,
// no cross-tenant bleed, local-only) are enforced by the qaisuggest.Service.
//
// Role-gated: questionnaire-response is a tenant admin capability (AC-9,
// threat-model S; authz.IsTenantAdmin, the role set OPA admits on
// "questionnaires", #2428). A bare read role cannot generate a draft
// that will become a customer-facing answer.
func (h *Handler) AISuggest(w http.ResponseWriter, r *http.Request) {
	ctx, cred, ok := h.tenantCred(r)
	if !ok {
		httpresp.WriteError(w, http.StatusUnauthorized, "tenant context missing")
		return
	}
	if !authz.IsTenantAdmin(cred) {
		httpresp.WriteError(w, http.StatusForbidden, "admin role required to generate an AI answer suggestion")
		return
	}
	if h.suggest == nil {
		httpresp.WriteFeatureNotEnabled(w, "AI suggestion is not enabled on this deployment")
		return
	}
	qid, err := uuid.Parse(chi.URLParam(r, "qid"))
	if err != nil {
		httpresp.WriteError(w, http.StatusBadRequest, "qid must be a uuid")
		return
	}
	out, err := h.suggest.Suggest(ctx, qaisuggest.SuggestParams{
		QuestionID: qid,
		AuthoredBy: cred.ID,
	})
	if err != nil {
		if errors.Is(err, qaisuggest.ErrQuestionNotFound) {
			httpresp.WriteError(w, http.StatusNotFound, "question not found")
			return
		}
		httperr.WriteInternal(w, r, "questionnaires", err)
		return
	}
	httpresp.WriteJSON(w, http.StatusOK, out)
}

// ===== POST /v1/questionnaires/{id}/answers/{qid}/ai-approve =====
//
// Slice 441 — one-click human approval of an AI-suggested draft (AC-6/AC-12).
// Records the approver + flips human_approved=TRUE; the operator's edited
// final text is what the questionnaire stores. There is NO auto-approve path —
// this endpoint is the ONLY way an AI draft becomes approved. The DB CHECK
// makes human_approved=TRUE without a human_approver impossible (P0-441-8).
//
// Role-gated identically to AISuggest.
func (h *Handler) AIApprove(w http.ResponseWriter, r *http.Request) {
	ctx, cred, ok := h.tenantCred(r)
	if !ok {
		httpresp.WriteError(w, http.StatusUnauthorized, "tenant context missing")
		return
	}
	if !authz.IsTenantAdmin(cred) {
		httpresp.WriteError(w, http.StatusForbidden, "admin role required to approve an AI answer")
		return
	}
	if h.suggest == nil {
		httpresp.WriteFeatureNotEnabled(w, "AI suggestion is not enabled on this deployment")
		return
	}
	var req aiApproveRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		httpresp.WriteError(w, http.StatusBadRequest, "request body must be JSON")
		return
	}
	answerID, err := uuid.Parse(req.AnswerID)
	if err != nil {
		httpresp.WriteError(w, http.StatusBadRequest, "answer_id must be a uuid")
		return
	}
	approved, err := h.suggest.Approve(ctx, qaisuggest.ApproveParams{
		AnswerID:    answerID,
		Narrative:   req.Narrative,
		AnswerValue: req.AnswerValue,
		// The approver is the authenticated credential — NEVER client-supplied
		// (a caller cannot approve "as" someone else).
		Approver:    credstore.PrincipalOf(cred),
		ContentHash: req.ContentHash,
	})
	if err != nil {
		var refused *qaisuggest.UnapprovableError
		switch {
		case errors.Is(err, approvalreset.ErrContentChanged):
			httpresp.WriteError(w, http.StatusConflict, err.Error())
		case errors.As(err, &refused):
			httpresp.WriteError(w, http.StatusUnprocessableEntity, refused.Error())
		case errors.Is(err, qaisuggest.ErrApproverRequired):
			// Should be unreachable (cred.ID is always set) but maps cleanly.
			httpresp.WriteError(w, http.StatusBadRequest, "approver is required")
		case errors.Is(err, qaisuggest.ErrAnswerNotFound):
			httpresp.WriteError(w, http.StatusNotFound, "ai-suggested answer not found")
		default:
			httperr.WriteInternal(w, r, "questionnaires", err)
		}
		return
	}
	httpresp.WriteJSON(w, http.StatusOK, approved)
}

// ===== POST /v1/questionnaires/{id}/answers/{qid}/ai-reject =====
//
// Slice 757 — discard an UNAPPROVED AI draft: the question returns to
// unanswered and the rejection is audit-logged with the draft's model
// provenance. Reject never touches an approved or manual answer (P0-757-4) —
// those targets are 409; an absent or cross-tenant answer id is 404
// (RLS-invisible). Role-gated identically to AISuggest/AIApprove. One call
// rejects exactly one answer — there is no bulk variant.
func (h *Handler) AIReject(w http.ResponseWriter, r *http.Request) {
	ctx, cred, ok := h.tenantCred(r)
	if !ok {
		httpresp.WriteError(w, http.StatusUnauthorized, "tenant context missing")
		return
	}
	if !authz.IsTenantAdmin(cred) {
		httpresp.WriteError(w, http.StatusForbidden, "admin role required to reject an AI answer")
		return
	}
	if h.suggest == nil {
		httpresp.WriteFeatureNotEnabled(w, "AI suggestion is not enabled on this deployment")
		return
	}
	var req aiRejectRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		httpresp.WriteError(w, http.StatusBadRequest, "request body must be JSON")
		return
	}
	answerID, err := uuid.Parse(req.AnswerID)
	if err != nil {
		httpresp.WriteError(w, http.StatusBadRequest, "answer_id must be a uuid")
		return
	}
	rejected, err := h.suggest.Reject(ctx, qaisuggest.RejectParams{
		AnswerID: answerID,
		// The actor is the authenticated credential — NEVER client-supplied.
		Actor: credstore.PrincipalOf(cred),
	})
	if err != nil {
		switch {
		case errors.Is(err, qaisuggest.ErrAnswerNotFound):
			httpresp.WriteError(w, http.StatusNotFound, "ai-suggested answer not found")
		case errors.Is(err, qaisuggest.ErrAnswerApproved):
			httpresp.WriteError(w, http.StatusConflict, "answer is approved and cannot be rejected")
		case errors.Is(err, qaisuggest.ErrAnswerManual):
			httpresp.WriteError(w, http.StatusConflict, "answer is manually authored and cannot be rejected")
		default:
			httperr.WriteInternal(w, r, "questionnaires", err)
		}
		return
	}
	httpresp.WriteJSON(w, http.StatusOK, rejected)
}

// ===== POST /v1/questionnaires/{id}/answer-runs =====
//
// Slice 756 — request-scoped batch driver over qaisuggest.Service.Suggest.
// The run is role-gated identically to single-row AI suggestion and persists
// only unapproved drafts.
func (h *Handler) StartAnswerRun(w http.ResponseWriter, r *http.Request) {
	ctx, cred, ok := h.tenantCred(r)
	if !ok {
		httpresp.WriteError(w, http.StatusUnauthorized, "tenant context missing")
		return
	}
	if !authz.IsTenantAdmin(cred) {
		httpresp.WriteError(w, http.StatusForbidden, "admin role required to start a questionnaire answer run")
		return
	}
	if h.answerRuns == nil {
		httpresp.WriteFeatureNotEnabled(w, "questionnaire answer runs are not enabled on this deployment")
		return
	}
	qnID, err := uuid.Parse(chi.URLParam(r, "id"))
	if err != nil {
		httpresp.WriteError(w, http.StatusBadRequest, "id must be a uuid")
		return
	}
	out, err := h.answerRuns.Start(ctx, qnID, cred.ID)
	if err != nil {
		switch {
		case errors.Is(err, questionnaire.ErrActiveAnswerRun):
			httpresp.WriteError(w, http.StatusConflict, "questionnaire already has an active answer run")
		case errors.Is(err, questionnaire.ErrQuestionnaireNotFound):
			httpresp.WriteError(w, http.StatusNotFound, "questionnaire not found")
		default:
			httperr.WriteInternal(w, r, "questionnaires", err)
		}
		return
	}
	httpresp.WriteJSON(w, http.StatusCreated, out)
}

// ===== GET /v1/questionnaires/{id}/answer-runs/{runId} =====
func (h *Handler) GetAnswerRun(w http.ResponseWriter, r *http.Request) {
	if _, _, ok := h.tenantCred(r); !ok {
		httpresp.WriteError(w, http.StatusUnauthorized, "tenant context missing")
		return
	}
	if h.answerRuns == nil {
		httpresp.WriteFeatureNotEnabled(w, "questionnaire answer runs are not enabled on this deployment")
		return
	}
	runID, err := uuid.Parse(chi.URLParam(r, "runId"))
	if err != nil {
		httpresp.WriteError(w, http.StatusBadRequest, "runId must be a uuid")
		return
	}
	out, err := h.answerRuns.Get(r.Context(), runID)
	if err != nil {
		if errors.Is(err, questionnaire.ErrAnswerRunNotFound) {
			httpresp.WriteError(w, http.StatusNotFound, "answer run not found")
			return
		}
		httperr.WriteInternal(w, r, "questionnaires", err)
		return
	}
	if out.Run.QuestionnaireID != chi.URLParam(r, "id") {
		httpresp.WriteError(w, http.StatusNotFound, "answer run not found")
		return
	}
	httpresp.WriteJSON(w, http.StatusOK, out)
}

// ===== POST /v1/questionnaires/{id}/answer-runs/{runId}/cancel =====
func (h *Handler) CancelAnswerRun(w http.ResponseWriter, r *http.Request) {
	ctx, cred, ok := h.tenantCred(r)
	if !ok {
		httpresp.WriteError(w, http.StatusUnauthorized, "tenant context missing")
		return
	}
	if !authz.IsTenantAdmin(cred) {
		httpresp.WriteError(w, http.StatusForbidden, "admin role required to cancel a questionnaire answer run")
		return
	}
	if h.answerRuns == nil {
		httpresp.WriteFeatureNotEnabled(w, "questionnaire answer runs are not enabled on this deployment")
		return
	}
	runID, err := uuid.Parse(chi.URLParam(r, "runId"))
	if err != nil {
		httpresp.WriteError(w, http.StatusBadRequest, "runId must be a uuid")
		return
	}
	out, err := h.answerRuns.Cancel(ctx, runID)
	if err != nil {
		if errors.Is(err, questionnaire.ErrAnswerRunNotFound) {
			httpresp.WriteError(w, http.StatusNotFound, "answer run not found")
			return
		}
		httperr.WriteInternal(w, r, "questionnaires", err)
		return
	}
	if out.Run.QuestionnaireID != chi.URLParam(r, "id") {
		httpresp.WriteError(w, http.StatusNotFound, "answer run not found")
		return
	}
	httpresp.WriteJSON(w, http.StatusOK, out)
}

type aiApproveRequest struct {
	AnswerID    string `json:"answer_id"`
	Narrative   string `json:"narrative"`
	AnswerValue string `json:"answer_value"`
	ContentHash string `json:"content_hash"`
}

type aiRejectRequest struct {
	AnswerID string `json:"answer_id"`
}

// ===== POST /v1/questionnaires/{id}/questions/{qid}/scf-mapping/ai-suggest =====

func (h *Handler) MappingSuggest(w http.ResponseWriter, r *http.Request) {
	ctx, cred, ok := h.tenantCred(r)
	if !ok {
		httpresp.WriteError(w, http.StatusUnauthorized, "tenant context missing")
		return
	}
	if !authz.IsTenantAdmin(cred) {
		httpresp.WriteError(w, http.StatusForbidden, "admin role required to suggest an SCF mapping")
		return
	}
	if h.mappingSuggest == nil {
		httpresp.WriteFeatureNotEnabled(w, "AI mapping suggestion is not enabled on this deployment")
		return
	}
	qid, err := uuid.Parse(chi.URLParam(r, "qid"))
	if err != nil {
		httpresp.WriteError(w, http.StatusBadRequest, "qid must be a uuid")
		return
	}
	out, err := h.mappingSuggest.Suggest(ctx, qmapsuggest.SuggestParams{
		QuestionID: qid,
		Actor:      cred.ID,
		SCFRelease: r.URL.Query().Get("scf_release"),
	})
	if err != nil {
		switch {
		case errors.Is(err, qmapsuggest.ErrQuestionNotFound):
			httpresp.WriteError(w, http.StatusNotFound, "needs_mapping question not found")
		case errors.Is(err, scfrelease.ErrUnknownRelease):
			httpresp.WriteError(w, http.StatusNotFound, err.Error())
		case errors.Is(err, qmapsuggest.ErrQuestionCanonical):
			httpresp.WriteError(w, http.StatusConflict, "question is already mapped")
		default:
			httperr.WriteInternal(w, r, "questionnaires", err)
		}
		return
	}
	httpresp.WriteJSON(w, http.StatusOK, out)
}

func (h *Handler) MappingApprove(w http.ResponseWriter, r *http.Request) {
	ctx, cred, ok := h.tenantCred(r)
	if !ok {
		httpresp.WriteError(w, http.StatusUnauthorized, "tenant context missing")
		return
	}
	if !authz.IsTenantAdmin(cred) {
		httpresp.WriteError(w, http.StatusForbidden, "admin role required to approve an SCF mapping")
		return
	}
	if h.mappingSuggest == nil {
		httpresp.WriteFeatureNotEnabled(w, "AI mapping suggestion is not enabled on this deployment")
		return
	}
	proposalID, err := uuid.Parse(chi.URLParam(r, "proposalID"))
	if err != nil {
		httpresp.WriteError(w, http.StatusBadRequest, "proposalID must be a uuid")
		return
	}
	out, err := h.mappingSuggest.Approve(ctx, proposalID, credstore.PrincipalOf(cred))
	if err != nil {
		switch {
		case errors.Is(err, qmapsuggest.ErrApproverRequired):
			httpresp.WriteError(w, http.StatusBadRequest, "approver is required")
		case errors.Is(err, qmapsuggest.ErrProposalNotFound):
			httpresp.WriteError(w, http.StatusNotFound, "mapping proposal not found")
		case errors.Is(err, qmapsuggest.ErrQuestionCanonical):
			httpresp.WriteError(w, http.StatusConflict, "question is already mapped")
		default:
			httperr.WriteInternal(w, r, "questionnaires", err)
		}
		return
	}
	httpresp.WriteJSON(w, http.StatusOK, out)
}

func (h *Handler) MappingReject(w http.ResponseWriter, r *http.Request) {
	ctx, cred, ok := h.tenantCred(r)
	if !ok {
		httpresp.WriteError(w, http.StatusUnauthorized, "tenant context missing")
		return
	}
	if !authz.IsTenantAdmin(cred) {
		httpresp.WriteError(w, http.StatusForbidden, "admin role required to reject an SCF mapping")
		return
	}
	if h.mappingSuggest == nil {
		httpresp.WriteFeatureNotEnabled(w, "AI mapping suggestion is not enabled on this deployment")
		return
	}
	proposalID, err := uuid.Parse(chi.URLParam(r, "proposalID"))
	if err != nil {
		httpresp.WriteError(w, http.StatusBadRequest, "proposalID must be a uuid")
		return
	}
	out, err := h.mappingSuggest.Reject(ctx, proposalID, credstore.PrincipalOf(cred))
	if err != nil {
		if errors.Is(err, qmapsuggest.ErrProposalNotFound) {
			httpresp.WriteError(w, http.StatusNotFound, "mapping proposal not found")
			return
		}
		httperr.WriteInternal(w, r, "questionnaires", err)
		return
	}
	httpresp.WriteJSON(w, http.StatusOK, out)
}

// tenantCred resolves the tenant context + the authenticated credential. Both
// must be present for the role-gated AI routes. Mirrors
// oscalcomponents.tenantCredContext.
func (h *Handler) tenantCred(r *http.Request) (context.Context, credstore.Credential, bool) {
	if _, err := tenancy.TenantFromContext(r.Context()); err != nil {
		return nil, credstore.Credential{}, false
	}
	c, found := authctx.CredentialFromContext(r.Context())
	if !found || c.TenantID == "" {
		return nil, credstore.Credential{}, false
	}
	return approvalreset.WithActor(r.Context(), credstore.PrincipalOf(c)), c, true
}
