//go:build integration

package questionnaires

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/mgoodric/security-atlas/internal/questionnaire"
)

func patchForLibrary(t *testing.T, h *Handler, tenant, qid, narrative string, toLibrary bool) *httptest.ResponseRecorder {
	t.Helper()
	b, _ := json.Marshal(map[string]any{
		"answer_value": "yes", "narrative": narrative,
		"save_to_library": toLibrary, "scf_anchor_id": "TST-01",
	})
	w := httptest.NewRecorder()
	h.UpsertAnswer(w, aiReq(t, tenant, string(b), map[string]string{"qid": qid}))
	return w
}

func libraryCount(t *testing.T, admin *pgxpool.Pool, tenant string) (n int) {
	t.Helper()
	if err := admin.QueryRow(context.Background(),
		`SELECT count(*) FROM answer_library WHERE tenant_id = $1`, tenant).Scan(&n); err != nil {
		t.Fatalf("count library: %v", err)
	}
	return n
}

// exported returns the narrative the PDF export selects for one question.
func exported(t *testing.T, h *Handler, admin *pgxpool.Pool, tenant, qid string) string {
	t.Helper()
	var qnID, code string
	if err := admin.QueryRow(context.Background(),
		`SELECT questionnaire_id::text, code FROM questionnaire_questions WHERE id = $1`, qid).Scan(&qnID, &code); err != nil {
		t.Fatalf("read question: %v", err)
	}
	qs, err := h.store.ListQuestionsWithAnswers(aiReq(t, tenant, "{}", nil).Context(), qnID)
	if err != nil {
		t.Fatalf("list: %v", err)
	}
	for _, it := range questionnaire.PDFItems(qs) {
		if it.Code == code {
			return it.Narrative
		}
	}
	t.Fatalf("question %s missing from export", code)
	return ""
}

func TestAnswerState_HandEditedDraft(t *testing.T) {
	app := aiPool(t, aiAppDSN(t))
	admin := aiPool(t, aiAdminDSN(t))
	tenant := aiFreshTenant(t, admin)
	h, answerID := rejectSeedDraft(t, app, admin, tenant)
	var qid, draft string
	if err := admin.QueryRow(context.Background(),
		`SELECT question_id::text, narrative FROM questionnaire_answers WHERE id = $1`, answerID).Scan(&qid, &draft); err != nil {
		t.Fatalf("read draft: %v", err)
	}

	const edit = "Invented hand edit."
	if w := patchForLibrary(t, h, tenant, qid, edit, false); w.Code != http.StatusOK ||
		!strings.Contains(w.Body.String(), `"ai_assisted":true`) {
		t.Fatalf("hand edit: code=%d body=%s", w.Code, w.Body.String())
	}
	if got := exported(t, h, admin, tenant, qid); got != "" {
		t.Errorf("export of edited draft = %q, want empty", got)
	}

	w := patchForLibrary(t, h, tenant, qid, "Invented second edit.", true)
	if w.Code != http.StatusConflict || !strings.Contains(w.Body.String(), "unapproved AI draft") {
		t.Fatalf("library copy of draft: code=%d body=%s", w.Code, w.Body.String())
	}
	var stored string
	if err := admin.QueryRow(context.Background(),
		`SELECT narrative FROM questionnaire_answers WHERE id = $1`, answerID).Scan(&stored); err != nil {
		t.Fatalf("read: %v", err)
	}
	if stored != edit || libraryCount(t, admin, tenant) != 0 {
		t.Errorf("refused request wrote: narrative=%q library=%d", stored, libraryCount(t, admin, tenant))
	}
}

func TestAnswerState_ApprovedAndHandWrittenReachLibrary(t *testing.T) {
	app := aiPool(t, aiAppDSN(t))
	admin := aiPool(t, aiAdminDSN(t))
	tenant := aiFreshTenant(t, admin)
	h, qid, answerID, text := approvedAnswer(t, app, admin, tenant)

	if w := patchForLibrary(t, h, tenant, qid, text, true); w.Code != http.StatusOK || libraryCount(t, admin, tenant) != 1 {
		t.Fatalf("approved: code=%d body=%s library=%d", w.Code, w.Body.String(), libraryCount(t, admin, tenant))
	}
	if got := exported(t, h, admin, tenant, qid); got != text {
		t.Errorf("export of approved = %q, want %q", got, text)
	}

	// Changing approved text and copying it in one request is refused whole.
	if w := patchForLibrary(t, h, tenant, qid, "Invented change.", true); w.Code != http.StatusConflict {
		t.Fatalf("changed approved: code=%d", w.Code)
	}
	if got := exported(t, h, admin, tenant, qid); got != text || libraryCount(t, admin, tenant) != 1 {
		t.Errorf("refused change wrote: export=%q library=%d", got, libraryCount(t, admin, tenant))
	}

	if _, err := admin.Exec(context.Background(),
		`DELETE FROM questionnaire_answers WHERE id = $1`, answerID); err != nil {
		t.Fatalf("clear answer: %v", err)
	}
	const own = "Invented hand-written answer."
	if w := patchForLibrary(t, h, tenant, qid, own, true); w.Code != http.StatusOK || libraryCount(t, admin, tenant) != 2 {
		t.Fatalf("hand-written: code=%d library=%d", w.Code, libraryCount(t, admin, tenant))
	}
	if got := exported(t, h, admin, tenant, qid); got != own {
		t.Errorf("export of hand-written = %q, want %q", got, own)
	}
}
