package controlimports

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"strings"
	"time"

	"github.com/go-chi/chi/v5"

	"github.com/mgoodric/security-atlas/internal/api/authctx"
	"github.com/mgoodric/security-atlas/internal/api/credstore"
	"github.com/mgoodric/security-atlas/internal/api/httperr"
	"github.com/mgoodric/security-atlas/internal/api/httpresp"
	"github.com/mgoodric/security-atlas/internal/control"
	"github.com/mgoodric/security-atlas/internal/controlimport"
	"github.com/mgoodric/security-atlas/internal/tenancy"
)

// maxDecisionBody bounds an approve or reject body.
const maxDecisionBody = 16 * 1024

// maxApproveClearBody bounds an approve-clear body. It holds
// controlimport.MaxClearAnswers answers, each with a 2,000-character note
// escaped at six bytes a character.
const maxApproveClearBody = 16 << 20

// WithDecisions serves approve and reject of staged rows (#1782).
func (h *Handler) WithDecisions(d controlimport.DecisionStore) *Handler {
	h.decisions = d
	return h
}

type approveBody struct {
	CandidateRank      int            `json:"candidate_rank"`
	ExpectedSCFID      string         `json:"expected_scf_id"`
	SCFID              string         `json:"scf_id"`
	NotMapped          bool           `json:"not_mapped"`
	AnchorFit          string         `json:"anchor_fit"`
	AnchorFitNote      string         `json:"anchor_fit_note"`
	ImplementationType string         `json:"implementation_type"`
	ApplicabilityExpr  map[string]any `json:"applicability_expr"`
}

type rejectBody struct {
	Reason string `json:"reason"`
}

// duplicateResponse is the 409 body of an approval that found the row's
// organisation control ID already on a control: the error plus the
// recorded decision.
type duplicateResponse struct {
	Error string `json:"error"`
	controlimport.RowDecision
}

// Approve approves a staged row with one of its candidates
// ({"candidate_rank": n}) or any anchor of the batch's SCF release
// ({"scf_id": "IAC-06"}), or as not mapped yet ({"not_mapped": true}),
// creating a control in the caller's tenant. With an anchor the body also
// says how well it fits: "anchor_fit": "exact", or "partial" with
// "anchor_fit_note" (#3319).
func (h *Handler) Approve(w http.ResponseWriter, r *http.Request) {
	approver, ok := decidingPerson(w, r)
	if !ok {
		return
	}
	var body approveBody
	if !decodeDecision(w, r, &body) {
		return
	}
	d, err := h.decisions.ApproveRow(r.Context(), controlimport.ApproveRowInput{
		BatchID:            chi.URLParam(r, "id"),
		RowID:              chi.URLParam(r, "row"),
		Approver:           approver,
		CandidateRank:      body.CandidateRank,
		ExpectedSCFID:      body.ExpectedSCFID,
		SCFID:              body.SCFID,
		NotMapped:          body.NotMapped,
		AnchorFit:          body.AnchorFit,
		AnchorFitNote:      body.AnchorFitNote,
		ImplementationType: body.ImplementationType,
		ApplicabilityExpr:  body.ApplicabilityExpr,
	})
	if err != nil {
		writeDecisionError(w, r, err)
		return
	}
	if d.Status == controlimport.RowStatusDuplicate {
		httpresp.WriteJSON(w, http.StatusConflict, duplicateResponse{
			Error:       "organisation control ID " + d.ExternalID + " is already on control " + d.DuplicateOf + "; the row is marked duplicate",
			RowDecision: d,
		})
		return
	}
	httpresp.WriteJSON(w, http.StatusOK, d)
}

// Reject rejects a staged row with a reason ({"reason": "..."}).
func (h *Handler) Reject(w http.ResponseWriter, r *http.Request) {
	approver, ok := decidingPerson(w, r)
	if !ok {
		return
	}
	var body rejectBody
	if !decodeDecision(w, r, &body) {
		return
	}
	d, err := h.decisions.RejectRow(r.Context(), controlimport.RejectRowInput{
		BatchID:  chi.URLParam(r, "id"),
		RowID:    chi.URLParam(r, "row"),
		Approver: approver,
		Reason:   body.Reason,
	})
	if err != nil {
		writeDecisionError(w, r, err)
		return
	}
	httpresp.WriteJSON(w, http.StatusOK, d)
}

// decidingPerson resolves the caller to the users(id) who decides. Only a
// person approves or rejects: a machine token, an unbound API key or the
// bootstrap credential is refused, whatever its role.
func decidingPerson(w http.ResponseWriter, r *http.Request) (string, bool) {
	if _, err := tenancy.TenantFromContext(r.Context()); err != nil {
		httpresp.WriteError(w, http.StatusUnauthorized, "tenant context missing")
		return "", false
	}
	cred, ok := authctx.CredentialFromContext(r.Context())
	if !ok {
		httpresp.WriteError(w, http.StatusUnauthorized, "missing credential")
		return "", false
	}
	user, ok := credstore.CallerUserID(cred)
	if !ok {
		httpresp.WriteError(w, http.StatusForbidden,
			"a person must approve or reject: sign in as a user, or use an API key issued to one; a machine credential cannot decide an import row")
		return "", false
	}
	return user.String(), true
}

func decodeDecision(w http.ResponseWriter, r *http.Request, dst any) bool {
	dec := boundedDecoder(w, r, maxDecisionBody)
	if err := dec.Decode(dst); err != nil && !errors.Is(err, io.EOF) {
		writeBodyError(w, err, "shorten the note or reason")
		return false
	}
	return true
}

func boundedDecoder(w http.ResponseWriter, r *http.Request, limit int64) *json.Decoder {
	dec := json.NewDecoder(http.MaxBytesReader(w, r.Body, limit))
	dec.DisallowUnknownFields()
	return dec
}

// writeBodyError answers a body that could not be read: 413 with advice when
// it is over the route's limit, otherwise 400.
func writeBodyError(w http.ResponseWriter, err error, advice string) {
	var tooLarge *http.MaxBytesError
	if errors.As(err, &tooLarge) {
		httpresp.WriteError(w, http.StatusRequestEntityTooLarge,
			fmt.Sprintf("the request body exceeds %d bytes; %s", tooLarge.Limit, advice))
		return
	}
	httpresp.WriteError(w, http.StatusBadRequest, "body must be a JSON object: "+err.Error())
}

// answersRefusal is a readable approve-clear body that is not accepted. Its
// text is the whole 400 message.
type answersRefusal string

func (r answersRefusal) Error() string { return string(r) }

var errTooManyAnswers = answersRefusal(fmt.Sprintf("at most %d answers in one request; send the rest in another", controlimport.MaxClearAnswers))

const (
	errAnswersTwice = answersRefusal("answers is given twice; send it once")
	errTrailingText = answersRefusal("there is text after the JSON object; send the object alone")
)

// readClearAnswers reads {"answers": [...]} one element at a time and stops
// past controlimport.MaxClearAnswers, so a large array of empty answers is
// never built in memory. An empty body or null has no answers. Only white
// space may follow.
func readClearAnswers(dec *json.Decoder) ([]controlimport.ClearAnswer, error) {
	answers, err := readAnswersObject(dec)
	if err != nil {
		return nil, err
	}
	var tooLarge *http.MaxBytesError
	switch _, err := dec.Token(); {
	case errors.Is(err, io.EOF):
		return answers, nil
	case errors.As(err, &tooLarge):
		return nil, err
	default:
		return nil, errTrailingText
	}
}

func readAnswersObject(dec *json.Decoder) ([]controlimport.ClearAnswer, error) {
	start, err := dec.Token()
	if errors.Is(err, io.EOF) || (err == nil && start == nil) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	if start != json.Delim('{') {
		return nil, errors.New("want an object")
	}
	var answers []controlimport.ClearAnswer
	seen := false
	for dec.More() {
		key, err := dec.Token()
		if err != nil {
			return nil, unexpected(err)
		}
		if name, _ := key.(string); !strings.EqualFold(name, "answers") {
			return nil, fmt.Errorf("json: unknown field %q", name)
		}
		if seen {
			return nil, errAnswersTwice
		}
		seen = true
		open, err := dec.Token()
		if err != nil {
			return nil, unexpected(err)
		}
		if open == nil {
			continue
		}
		if open != json.Delim('[') {
			return nil, errors.New("answers must be an array")
		}
		for dec.More() {
			if len(answers) == controlimport.MaxClearAnswers {
				return nil, errTooManyAnswers
			}
			// A pointer, because null leaves a struct untouched without an error.
			var a *controlimport.ClearAnswer
			if err := dec.Decode(&a); err != nil {
				return nil, unexpected(err)
			}
			if a == nil {
				return nil, answersRefusal(fmt.Sprintf("answers[%d] is null; send an object for each row", len(answers)))
			}
			answers = append(answers, *a)
		}
		if _, err := dec.Token(); err != nil {
			return nil, unexpected(err)
		}
	}
	if _, err := dec.Token(); err != nil {
		return nil, unexpected(err)
	}
	return answers, nil
}

// unexpected names an end of input inside the object as the error it is.
func unexpected(err error) error {
	if errors.Is(err, io.EOF) {
		return io.ErrUnexpectedEOF
	}
	return err
}

func writeDecisionError(w http.ResponseWriter, r *http.Request, err error) {
	msg := strings.TrimPrefix(err.Error(), "controlimport: ")
	switch {
	case errors.Is(err, controlimport.ErrRowNotFound), errors.Is(err, controlimport.ErrBatchNotFound):
		httpresp.WriteError(w, http.StatusNotFound, "staged row not found in this import batch")
	case errors.Is(err, controlimport.ErrRowDecided),
		errors.Is(err, controlimport.ErrBundleIDTaken),
		errors.Is(err, controlimport.ErrNoBatchRelease),
		errors.Is(err, controlimport.ErrCandidateChanged),
		errors.Is(err, controlimport.ErrApproveClearRunning):
		httpresp.WriteError(w, http.StatusConflict, msg)
	case errors.Is(err, controlimport.ErrApproverRequired):
		httpresp.WriteError(w, http.StatusForbidden, msg)
	case errors.Is(err, controlimport.ErrAnchorChoice),
		errors.Is(err, controlimport.ErrCandidateNotFound),
		errors.Is(err, controlimport.ErrAnchorNotInRelease),
		errors.Is(err, controlimport.ErrInvalidApproval),
		errors.Is(err, controlimport.ErrReasonRequired):
		httpresp.WriteError(w, http.StatusBadRequest, msg)
	default:
		if changed, ok := control.FrameworkChanged(err); ok {
			httpresp.WriteError(w, http.StatusConflict, changed)
			return
		}
		httperr.WriteInternal(w, r, "controlimports", err)
	}
}

// FreshnessRefresher recomputes the freshness read model of the tenant in ctx.
type FreshnessRefresher interface {
	Refresh(ctx context.Context) (int, error)
}

// WithFreshness makes ApproveClear refresh the freshness read model once after
// it creates controls, so they are not shown stale until the next scheduled
// refresh (#3360).
func (h *Handler) WithFreshness(f FreshnessRefresher) *Handler {
	h.freshness = f
	return h
}

// freshnessRefreshTimeout bounds the refresh after approve-clear: the response
// waits for it, and a refresh stuck on a lock must not hold its connection.
const freshnessRefreshTimeout = time.Minute

// refreshFreshness is best-effort: the approvals it follows are committed, so
// a failure is logged and the next scheduled refresh picks them up. A caller
// that has gone away does not cancel it; freshnessRefreshTimeout does.
func (h *Handler) refreshFreshness(ctx context.Context) {
	if h.freshness == nil {
		return
	}
	rctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), freshnessRefreshTimeout)
	defer cancel()
	if _, err := h.freshness.Refresh(rctx); err != nil {
		slog.ErrorContext(ctx, "controlimports: freshness refresh after approve-clear", "err", err.Error())
	}
}

// ApproveClear approves the batch's clear rows the body answers for
// ({"answers": [{"row_id", "scf_id", "anchor_fit", "anchor_fit_note"}]}).
// The response reports the rows approved, marked duplicate and skipped with
// their reasons; every other row is left pending.
func (h *Handler) ApproveClear(w http.ResponseWriter, r *http.Request) {
	approver, ok := decidingPerson(w, r)
	if !ok {
		return
	}
	answers, err := readClearAnswers(boundedDecoder(w, r, maxApproveClearBody))
	var refused answersRefusal
	if errors.As(err, &refused) {
		httpresp.WriteError(w, http.StatusBadRequest, err.Error())
		return
	}
	if err != nil {
		writeBodyError(w, err, "send fewer answers or shorter notes")
		return
	}
	res, err := h.decisions.ApproveClear(r.Context(), controlimport.ApproveClearInput{
		BatchID:  chi.URLParam(r, "id"),
		Approver: approver,
		Answers:  answers,
	})
	// One refresh for the whole batch. A run that failed part-way still
	// approved the rows before the failure.
	if res.ApprovedCount > 0 {
		h.refreshFreshness(r.Context())
	}
	if err != nil {
		if errors.Is(err, controlimport.ErrBatchNotFound) {
			httpresp.WriteError(w, http.StatusNotFound, "import batch not found")
			return
		}
		writeDecisionError(w, r, err)
		return
	}
	httpresp.WriteJSON(w, http.StatusOK, res)
}
