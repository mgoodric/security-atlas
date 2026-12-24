//go:build integration

package questionnaires

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/mgoodric/security-atlas/internal/api/authctx"
	"github.com/mgoodric/security-atlas/internal/api/credstore"
	"github.com/mgoodric/security-atlas/internal/db/dbx"
)

func seededDraft(t *testing.T) (h *Handler, admin *pgxpool.Pool, tenant, qid, answerID, text string) {
	t.Helper()
	app := aiPool(t, aiAppDSN(t))
	admin = aiPool(t, aiAdminDSN(t))
	tenant = aiFreshTenant(t, admin)
	h, answerID = rejectSeedDraft(t, app, admin, tenant)
	if err := admin.QueryRow(context.Background(),
		`SELECT question_id::text, narrative FROM questionnaire_answers WHERE id = $1`, answerID).Scan(&qid, &text); err != nil {
		t.Fatalf("read draft: %v", err)
	}
	return h, admin, tenant, qid, answerID, text
}

func approveShown(t *testing.T, h *Handler, tenant, answerID, narrative, hash string) *httptest.ResponseRecorder {
	t.Helper()
	body := map[string]any{"answer_id": answerID, "narrative": narrative}
	if hash != "" {
		body["content_hash"] = hash
	}
	b, _ := json.Marshal(body)
	w := httptest.NewRecorder()
	h.AIApprove(w, aiReq(t, tenant, string(b), nil))
	return w
}

// Load, edit, approve: the approval the page sends is for what it loaded.
func TestAIApprove_RefusesContentNotShown(t *testing.T) {
	h, admin, tenant, qid, answerID, text := seededDraft(t)
	loaded := shownHash(t, admin, answerID)

	if w := approveShown(t, h, tenant, answerID, text, ""); w.Code != http.StatusConflict {
		t.Errorf("no hash: code=%d body=%s", w.Code, w.Body.String())
	}
	// Only the citations change.
	if _, err := admin.Exec(context.Background(),
		`UPDATE questionnaire_answers SET citations = '[]' WHERE id = $1`, answerID); err != nil {
		t.Fatalf("edit citations: %v", err)
	}
	if w := approveShown(t, h, tenant, answerID, text, loaded); w.Code != http.StatusConflict {
		t.Errorf("changed citations: code=%d body=%s", w.Code, w.Body.String())
	}
	loaded = shownHash(t, admin, answerID)
	saved := resavedAnswer(t, h, tenant, qid, map[string]any{"narrative": "Invented later edit."})
	if w := approveShown(t, h, tenant, answerID, text, loaded); w.Code != http.StatusConflict {
		t.Errorf("edited after load: code=%d body=%s", w.Code, w.Body.String())
	}
	// The save's own response carries the hash of what it stored, and a
	// blank text is refused on its content.
	fresh, _ := saved["content_hash"].(string)
	if w := approveShown(t, h, tenant, answerID, " ", fresh); w.Code != http.StatusUnprocessableEntity {
		t.Errorf("blank: code=%d body=%s", w.Code, w.Body.String())
	}
	var approved bool
	if err := admin.QueryRow(context.Background(),
		`SELECT human_approved FROM questionnaire_answers WHERE id = $1`, answerID).Scan(&approved); err != nil || approved {
		t.Fatalf("approved=%v err=%v", approved, err)
	}
}

// An edit that commits while the approval is waiting on the row refuses it.
func TestAIApprove_ComparesUnderRowLock(t *testing.T) {
	h, admin, tenant, _, answerID, text := seededDraft(t)
	loaded := shownHash(t, admin, answerID)
	ctx := context.Background()

	tx, err := admin.Begin(ctx)
	if err != nil {
		t.Fatalf("begin: %v", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	if _, err := tx.Exec(ctx,
		`UPDATE questionnaire_answers SET narrative = 'Invented concurrent edit.' WHERE id = $1`, answerID); err != nil {
		t.Fatalf("edit: %v", err)
	}
	done := make(chan *httptest.ResponseRecorder, 1)
	go func() { done <- approveShown(t, h, tenant, answerID, text, loaded) }()
	waitForBlockedBackend(t, admin)
	if err := tx.Commit(ctx); err != nil {
		t.Fatalf("commit: %v", err)
	}
	if w := <-done; w.Code != http.StatusConflict {
		t.Fatalf("code=%d body=%s", w.Code, w.Body.String())
	}
}

func waitForBlockedBackend(t *testing.T, admin *pgxpool.Pool) {
	t.Helper()
	for deadline := time.Now().Add(10 * time.Second); time.Now().Before(deadline); time.Sleep(10 * time.Millisecond) {
		var n int
		if err := admin.QueryRow(context.Background(), `SELECT count(*) FROM pg_stat_activity
			WHERE datname = current_database() AND wait_event_type = 'Lock'`).Scan(&n); err != nil {
			t.Fatalf("pg_stat_activity: %v", err)
		}
		if n > 0 {
			return
		}
	}
	t.Fatal("nothing blocked on the lock")
}

// An answer approved while a reject waits on the row is kept.
func TestAIReject_SeesApprovalUnderRowLock(t *testing.T) {
	h, admin, tenant, _, answerID, _ := seededDraft(t)
	ctx := context.Background()
	tx, err := admin.Begin(ctx)
	if err != nil {
		t.Fatalf("begin: %v", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	if _, err := tx.Exec(ctx, `UPDATE questionnaire_answers
		SET human_approved = TRUE, human_approver = 'key_other' WHERE id = $1`, answerID); err != nil {
		t.Fatalf("approve: %v", err)
	}
	done := make(chan *httptest.ResponseRecorder, 1)
	go func() {
		w := httptest.NewRecorder()
		h.AIReject(w, aiReq(t, tenant, `{"answer_id":"`+answerID+`"}`, nil))
		done <- w
	}()
	waitForBlockedBackend(t, admin)
	if err := tx.Commit(ctx); err != nil {
		t.Fatalf("commit: %v", err)
	}
	if w := <-done; w.Code != http.StatusConflict {
		t.Fatalf("code=%d body=%s", w.Code, w.Body.String())
	}
}

// A redraft that waits on an approval records whose approval it replaced.
func TestAISuggest_AuditsApprovalCommittedWhileWaiting(t *testing.T) {
	h, admin, tenant, qid, answerID, _ := seededDraft(t)
	ctx := context.Background()
	tx, err := admin.Begin(ctx)
	if err != nil {
		t.Fatalf("begin: %v", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	if _, err := tx.Exec(ctx, `UPDATE questionnaire_answers
		SET human_approved = TRUE, human_approver = 'key_other' WHERE id = $1`, answerID); err != nil {
		t.Fatalf("approve: %v", err)
	}
	done := make(chan *httptest.ResponseRecorder, 1)
	go func() {
		w := httptest.NewRecorder()
		h.AISuggest(w, aiReq(t, tenant, "{}", map[string]string{"qid": qid}))
		done <- w
	}()
	waitForBlockedBackend(t, admin)
	if err := tx.Commit(ctx); err != nil {
		t.Fatalf("commit: %v", err)
	}
	if w := <-done; w.Code != http.StatusOK || !strings.Contains(w.Body.String(), `"content_hash"`) {
		t.Fatalf("code=%d body=%s", w.Code, w.Body.String())
	}
	var n int
	if err := admin.QueryRow(ctx, `SELECT count(*) FROM decision_audit_log
		WHERE tenant_id = $1 AND action = 'approval_reset' AND resource_id = $2`, tenant, answerID).Scan(&n); err != nil || n != 1 {
		t.Fatalf("audit rows=%d err=%v", n, err)
	}
}

// The upsert itself never leaves overwritten text approved.
func TestUpsertQuery_ClearsApproval(t *testing.T) {
	_, admin, _, qid, answerID, _ := seededDraft(t)
	ctx := context.Background()
	if _, err := admin.Exec(ctx, `UPDATE questionnaire_answers
		SET human_approved = TRUE, human_approver = 'key_other' WHERE id = $1`, answerID); err != nil {
		t.Fatalf("approve: %v", err)
	}
	var tenant string
	if err := admin.QueryRow(ctx, `SELECT tenant_id::text FROM questionnaire_answers WHERE id = $1`, answerID).Scan(&tenant); err != nil {
		t.Fatalf("tenant: %v", err)
	}
	row, err := dbx.New(admin).UpsertQuestionnaireAnswer(ctx, dbx.UpsertQuestionnaireAnswerParams{
		ID: pgUUIDOf(t, answerID), TenantID: pgUUIDOf(t, tenant), QuestionID: pgUUIDOf(t, qid),
		Narrative: "Invented overwrite.", Citations: []byte("[]"),
	})
	if err != nil || row.HumanApproved || row.HumanApprover != nil {
		t.Fatalf("approved=%v err=%v", row.HumanApproved, err)
	}
}

// A web session's credential id is per token; the approval records the person.
func TestAIApprove_RecordsThePrincipal(t *testing.T) {
	h, admin, tenant, _, answerID, text := seededDraft(t)
	user := uuid.NewString()
	body, _ := json.Marshal(map[string]any{"answer_id": answerID, "narrative": text, "content_hash": shownHash(t, admin, answerID)})
	req := aiReq(t, tenant, string(body), nil)
	req = req.WithContext(authctx.WithCredential(req.Context(), credstore.Credential{
		ID: "jwt:" + uuid.NewString(), UserID: "user:" + user, TenantID: tenant, IsAdmin: true,
	}))
	w := httptest.NewRecorder()
	h.AIApprove(w, req)
	var approver string
	if err := admin.QueryRow(context.Background(),
		`SELECT COALESCE(human_approver, '') FROM questionnaire_answers WHERE id = $1`, answerID).Scan(&approver); err != nil {
		t.Fatalf("read approver: %v", err)
	}
	if w.Code != http.StatusOK || approver != user {
		t.Fatalf("code=%d approver=%q, want %q", w.Code, approver, user)
	}
}

// The audit row of a withdrawn approval names the person the approval did.
func TestUpsertAnswer_ResetNamesThePerson(t *testing.T) {
	h, admin, tenant, qid, answerID, text := seededDraft(t)
	user := uuid.NewString()
	cred := credstore.Credential{ID: "jwt:" + uuid.NewString(), UserID: "user:" + user, TenantID: tenant, IsAdmin: true}
	call := func(fn http.HandlerFunc, params map[string]string, body map[string]any) {
		t.Helper()
		b, _ := json.Marshal(body)
		req := aiReq(t, tenant, string(b), params)
		w := httptest.NewRecorder()
		fn(w, req.WithContext(authctx.WithCredential(req.Context(), cred)))
		if w.Code != http.StatusOK {
			t.Fatalf("code=%d body=%s", w.Code, w.Body.String())
		}
	}
	call(h.AIApprove, nil, map[string]any{"answer_id": answerID, "narrative": text, "content_hash": shownHash(t, admin, answerID)})
	call(h.UpsertAnswer, map[string]string{"qid": qid}, map[string]any{"narrative": "Invented later edit."})
	var actor string
	if err := admin.QueryRow(context.Background(),
		`SELECT user_id FROM decision_audit_log WHERE tenant_id = $1 AND action = 'approval_reset' AND resource_id = $2`,
		tenant, answerID).Scan(&actor); err != nil {
		t.Fatalf("audit row: %v", err)
	}
	if actor != user {
		t.Fatalf("actor = %q, want %q", actor, user)
	}
}
