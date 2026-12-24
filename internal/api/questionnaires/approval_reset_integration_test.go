//go:build integration

package questionnaires

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/jackc/pgx/v5/pgxpool"
)

// approvedAnswer drives suggest -> approve and returns the handler, question
// id, answer id and the approved text.
func approvedAnswer(t *testing.T, app, admin *pgxpool.Pool, tenant string) (*Handler, string, string, string) {
	t.Helper()
	h, answerID := rejectSeedDraft(t, app, admin, tenant)
	var qid string
	if err := admin.QueryRow(context.Background(),
		`SELECT question_id::text FROM questionnaire_answers WHERE id = $1`, answerID).Scan(&qid); err != nil {
		t.Fatalf("read question id: %v", err)
	}
	const text = "Invented approved answer."
	body, _ := json.Marshal(map[string]any{"answer_id": answerID, "narrative": text, "answer_value": "yes", "content_hash": shownHash(t, admin, answerID)})
	w := httptest.NewRecorder()
	h.AIApprove(w, aiReq(t, tenant, string(body), nil))
	if w.Code != http.StatusOK {
		t.Fatalf("AIApprove = %d; body=%s", w.Code, w.Body.String())
	}
	return h, qid, answerID, text
}

func resavedAnswer(t *testing.T, h *Handler, tenant, qid string, body map[string]any) map[string]any {
	t.Helper()
	b, _ := json.Marshal(body)
	w := httptest.NewRecorder()
	h.UpsertAnswer(w, aiReq(t, tenant, string(b), map[string]string{"qid": qid}))
	if w.Code != http.StatusOK {
		t.Fatalf("UpsertAnswer = %d; body=%s", w.Code, w.Body.String())
	}
	var out map[string]any
	if err := json.Unmarshal(w.Body.Bytes(), &out); err != nil {
		t.Fatalf("decode: %v", err)
	}
	return out
}

// An answer's approval covers the text that was approved: changing it
// afterwards asks for approval again.
func TestUpsertAnswer_ContentChangeNeedsNewApproval(t *testing.T) {
	app := aiPool(t, aiAppDSN(t))
	admin := aiPool(t, aiAdminDSN(t))
	tenant := aiFreshTenant(t, admin)
	h, qid, _, _ := approvedAnswer(t, app, admin, tenant)

	got := resavedAnswer(t, h, tenant, qid, map[string]any{"answer_value": "yes", "narrative": "Invented replacement answer."})
	if got["human_approved"] != false {
		t.Errorf("human_approved = %v, want false", got["human_approved"])
	}
	if a, ok := got["human_approver"]; ok && a != "" {
		t.Errorf("human_approver = %v, want empty", a)
	}
}

// Repeating an approved answer changes nothing; a new value or citation
// withdraws the approval once, with an audit row.
func TestUpsertAnswer_ApprovalFollowsContent(t *testing.T) {
	app := aiPool(t, aiAppDSN(t))
	admin := aiPool(t, aiAdminDSN(t))
	tenant := aiFreshTenant(t, admin)
	h, qid, answerID, text := approvedAnswer(t, app, admin, tenant)
	resets := func() (n int) {
		t.Helper()
		if err := admin.QueryRow(context.Background(), `SELECT count(*) FROM decision_audit_log
			WHERE tenant_id = $1 AND action = 'approval_reset' AND resource_id = $2`, tenant, answerID).Scan(&n); err != nil {
			t.Fatalf("count audit: %v", err)
		}
		return n
	}
	citations := func() (s string) {
		t.Helper()
		if err := admin.QueryRow(context.Background(),
			`SELECT citations::text FROM questionnaire_answers WHERE id = $1`, answerID).Scan(&s); err != nil {
			t.Fatalf("read citations: %v", err)
		}
		return s
	}

	stored := citations()
	got := resavedAnswer(t, h, tenant, qid, map[string]any{"answer_value": "yes", "narrative": text})
	if got["human_approved"] != true || citations() != stored || resets() != 0 {
		t.Fatalf("repeat save: approved=%v citations=%s resets=%d", got["human_approved"], citations(), resets())
	}
	got = resavedAnswer(t, h, tenant, qid, map[string]any{"answer_value": "no", "narrative": text})
	if got["human_approved"] != false || resets() != 1 {
		t.Fatalf("value change: approved=%v resets=%d", got["human_approved"], resets())
	}

	// A new AI draft over an approved answer is audited too.
	// The change dropped the draft's citations, so the text must cite again.
	var cites []struct {
		ID string `json:"id"`
	}
	if err := json.Unmarshal([]byte(stored), &cites); err != nil || len(cites) == 0 {
		t.Fatalf("draft citations: %v %s", err, stored)
	}
	body, _ := json.Marshal(map[string]any{"answer_id": answerID, "narrative": text + " (" + cites[0].ID + ")", "answer_value": "no", "content_hash": shownHash(t, admin, answerID)})
	w := httptest.NewRecorder()
	h.AIApprove(w, aiReq(t, tenant, string(body), nil))
	if w.Code != http.StatusOK {
		t.Fatalf("re-approve = %d; body=%s", w.Code, w.Body.String())
	}
	w = httptest.NewRecorder()
	other, _ := json.Marshal(map[string]any{"answer_id": answerID, "narrative": "Other text (" + cites[0].ID + ")", "answer_value": "no", "content_hash": shownHash(t, admin, answerID)})
	h.AIApprove(w, aiReq(t, tenant, string(other), nil))
	if w.Code != http.StatusOK || resets() != 2 {
		t.Fatalf("approve other text: code=%d resets=%d", w.Code, resets())
	}
	w = httptest.NewRecorder()
	h.AISuggest(w, aiReq(t, tenant, "{}", map[string]string{"qid": qid}))
	if w.Code != http.StatusOK || resets() != 3 {
		t.Fatalf("re-suggest: code=%d resets=%d", w.Code, resets())
	}
}
