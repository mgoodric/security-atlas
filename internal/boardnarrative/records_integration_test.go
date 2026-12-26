//go:build integration

// #3440 — the stored-section read and the reject behind the narrative page,
// through the HTTP handlers, against real Postgres with RLS.

package boardnarrative_test

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"testing"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/mgoodric/security-atlas/internal/api/authctx"
	boardnarrativeapi "github.com/mgoodric/security-atlas/internal/api/boardnarrative"
	"github.com/mgoodric/security-atlas/internal/api/credstore"
	"github.com/mgoodric/security-atlas/internal/boardnarrative"
	"github.com/mgoodric/security-atlas/internal/dbtest"
)

const recordsPeriod = "2026-05-31"

type recordsFixture struct {
	admin    *pgxpool.Pool
	tenant   string
	draft    string
	recordID string
	svc      *boardnarrative.Service
	store    *boardnarrative.Store
	h        *boardnarrativeapi.Handler
}

func newRecordsFixture(t *testing.T) recordsFixture {
	t.Helper()
	app := dbtest.NewAppPool(t)
	admin := dbtest.NewMigratePool(t)
	tenant := freshTenant(t, admin)
	ctrlID, _ := seedControlWithEvidence(t, admin, tenant, "Access reviews")
	draft := validStubDraft(ctrlID)
	svc, store := newService(t, app, fixedRollup(recordsPeriod, ctrlID), draft)
	out, err := svc.Generate(tenantCtx(t, tenant), boardnarrative.GenerateParams{PeriodEnd: recordsPeriod, AuthoredBy: "u1"})
	if err != nil || out.Suppressed {
		t.Fatalf("Generate: %v %q", err, out.Reason)
	}
	return recordsFixture{
		admin: admin, tenant: tenant, draft: draft, recordID: out.RecordID,
		svc: svc, store: store,
		h: boardnarrativeapi.New(svc).WithRecords(store),
	}
}

func (f recordsFixture) call(t *testing.T, fn http.HandlerFunc, tenant string, admin bool, method, target, body string) *httptest.ResponseRecorder {
	t.Helper()
	cred := credstore.Credential{ID: "key_3440", TenantID: tenant, IsAdmin: admin}
	if !admin {
		cred.TenantRoles = []string{"grc_engineer"}
	}
	ctx := authctx.WithCredential(tenantCtx(t, tenant), cred)
	rr := httptest.NewRecorder()
	fn(rr, httptest.NewRequest(method, target, strings.NewReader(body)).WithContext(ctx))
	return rr
}

func (f recordsFixture) list(t *testing.T, tenant string, admin bool) []boardnarrative.SectionRecord {
	t.Helper()
	rr := f.call(t, f.h.List, tenant, admin, http.MethodGet, "/v1/board/narrative?period_end="+recordsPeriod, "")
	if rr.Code != http.StatusOK {
		t.Fatalf("list: %d %s", rr.Code, rr.Body)
	}
	var out struct {
		Sections []boardnarrative.SectionRecord `json:"sections"`
	}
	if err := json.Unmarshal(rr.Body.Bytes(), &out); err != nil {
		t.Fatalf("decode: %v", err)
	}
	return out.Sections
}

// loadedHash is the content_hash the page holds for the fixture's section.
func (f recordsFixture) loadedHash(t *testing.T) string {
	t.Helper()
	got := f.list(t, f.tenant, true)
	if len(got) != 1 || len(got[0].ContentHash) != 64 {
		t.Fatalf("list: %+v", got)
	}
	return got[0].ContentHash
}

func (f recordsFixture) reject(t *testing.T, tenant string, admin bool, hash string) int {
	t.Helper()
	return f.call(t, f.h.Reject, tenant, admin, http.MethodPost, "/v1/board/narrative/reject",
		`{"record_id":"`+f.recordID+`","content_hash":"`+hash+`"}`).Code
}

// editedText is the draft reworded so that it still passes the text checks.
func (f recordsFixture) editedText() string {
	return strings.Replace(f.draft, "for the period", "this period", 1)
}

// approve posts what the page posts.
func (f recordsFixture) approve(t *testing.T, text, hash string) int {
	t.Helper()
	body, err := json.Marshal(map[string]string{"record_id": f.recordID, "final_text": text, "content_hash": hash})
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	return f.call(t, f.h.Approve, f.tenant, true, http.MethodPost, "/v1/board/narrative/approve", string(body)).Code
}

func (f recordsFixture) count(t *testing.T, query string, args ...any) int {
	t.Helper()
	var n int
	if err := f.admin.QueryRow(context.Background(), query, args...).Scan(&n); err != nil {
		t.Fatalf("count: %v", err)
	}
	return n
}

func TestIntegration_ListHidesUnapprovedFromNonAdmins(t *testing.T) {
	f := newRecordsFixture(t)

	got := f.list(t, f.tenant, true)
	if len(got) != 1 || got[0].RecordID != f.recordID || got[0].Draft != f.draft || got[0].HumanApproved || len(got[0].Citations) != 1 {
		t.Fatalf("admin list: %+v", got)
	}
	if got := f.list(t, f.tenant, false); len(got) != 0 {
		t.Fatalf("non-admin sees an unapproved section: %+v", got)
	}

	edited := f.editedText()
	if code := f.approve(t, edited, f.loadedHash(t)); code != http.StatusOK {
		t.Fatalf("approve: %d", code)
	}
	got = f.list(t, f.tenant, false)
	if len(got) != 1 || got[0].FinalText != edited || got[0].Draft != "" || got[0].ContentHash != "" || !got[0].HumanApproved {
		t.Fatalf("non-admin list after approval: %+v", got)
	}
}

func TestIntegration_RejectDeletesDraftAndKeepsTheGeneration(t *testing.T) {
	f := newRecordsFixture(t)

	hash := f.loadedHash(t)
	if code := f.reject(t, f.tenant, false, hash); code != http.StatusForbidden {
		t.Fatalf("non-admin reject: %d", code)
	}
	if code := f.reject(t, f.tenant, true, hash); code != http.StatusNoContent {
		t.Fatalf("reject: %d", code)
	}
	if got := f.list(t, f.tenant, true); len(got) != 0 {
		t.Fatalf("draft still listed: %+v", got)
	}
	var generationID, raw string
	if err := f.admin.QueryRow(context.Background(),
		`SELECT id::text, raw_draft FROM ai_generations WHERE tenant_id = $1 AND surface_subject = $2`,
		f.tenant, recordsPeriod+":control_coverage_summary").Scan(&generationID, &raw); err != nil {
		t.Fatalf("generation record: %v", err)
	}
	if raw != f.draft {
		t.Fatalf("ledger lost the draft text: %q", raw)
	}
	var actor, reason string
	if err := f.admin.QueryRow(context.Background(),
		`SELECT user_id, reason FROM decision_audit_log
		 WHERE tenant_id = $1 AND action = 'board_narrative.reject' AND resource_id = $2`,
		f.tenant, f.recordID).Scan(&actor, &reason); err != nil {
		t.Fatalf("audit row: %v", err)
	}
	want := "section control_coverage_summary, period " + recordsPeriod + ", generation " + generationID
	if actor != "key_3440" || reason != want {
		t.Fatalf("audit row: actor %q reason %q", actor, reason)
	}
	if code := f.reject(t, f.tenant, true, hash); code != http.StatusNotFound {
		t.Fatalf("second reject: %d", code)
	}
}

func TestIntegration_RejectRefusesApprovedAndOtherTenants(t *testing.T) {
	f := newRecordsFixture(t)
	other := freshTenant(t, f.admin)

	if got := f.list(t, other, true); len(got) != 0 {
		t.Fatalf("other tenant sees sections: %+v", got)
	}
	hash := f.loadedHash(t)
	if code := f.reject(t, other, true, hash); code != http.StatusNotFound {
		t.Fatalf("cross-tenant reject: %d", code)
	}
	if _, err := f.svc.Approve(tenantCtx(t, f.tenant), boardnarrative.ApproveParams{
		RecordID: uuid.MustParse(f.recordID), FinalText: f.draft, Approver: "key_3440", ContentHash: f.loadedHash(t),
	}); err != nil {
		t.Fatalf("Approve: %v", err)
	}
	if code := f.reject(t, f.tenant, true, f.loadedHash(t)); code != http.StatusConflict {
		t.Fatalf("reject of approved: %d", code)
	}
	if n := f.count(t, `SELECT count(*) FROM board_narrative_sections WHERE tenant_id = $1`, f.tenant); n != 1 {
		t.Fatalf("approved section gone: %d", n)
	}
	if n := f.count(t, `SELECT count(*) FROM decision_audit_log WHERE tenant_id = $1 AND action = 'board_narrative.reject'`, f.tenant); n != 0 {
		t.Fatalf("refused reject left an audit row: %d", n)
	}
}

func TestIntegration_RejectRefusesAChangedSection(t *testing.T) {
	f := newRecordsFixture(t)
	loaded := f.loadedHash(t)

	// A regeneration after the page loaded keeps the record id.
	if _, err := f.admin.Exec(context.Background(),
		`UPDATE board_narrative_sections SET raw_draft = raw_draft || ' again' WHERE tenant_id = $1`,
		f.tenant); err != nil {
		t.Fatalf("change draft: %v", err)
	}
	if code := f.reject(t, f.tenant, true, loaded); code != http.StatusConflict {
		t.Fatalf("stale reject: %d", code)
	}
	if code := f.reject(t, f.tenant, true, ""); code != http.StatusBadRequest {
		t.Fatalf("reject without a hash: %d", code)
	}
	if n := f.count(t, `SELECT count(*) FROM board_narrative_sections WHERE tenant_id = $1`, f.tenant); n != 1 {
		t.Fatalf("changed section gone: %d", n)
	}
}

// The hash the read returns is the one approve takes, before and after the
// section holds an edit.
func TestIntegration_ApproveTakesTheReadHash(t *testing.T) {
	f := newRecordsFixture(t)
	loaded := f.loadedHash(t)

	if code := f.approve(t, f.draft, ""); code != http.StatusConflict {
		t.Fatalf("no hash: %d", code)
	}
	if code := f.approve(t, f.editedText(), loaded); code != http.StatusOK {
		t.Fatalf("approve with the read hash: %d", code)
	}
	if code := f.approve(t, f.draft, loaded); code != http.StatusConflict {
		t.Fatalf("hash from before the approval: %d", code)
	}
	if code := f.approve(t, f.draft, f.loadedHash(t)); code != http.StatusOK {
		t.Fatalf("approve with the hash read after an edit: %d", code)
	}
}

// A signed-in person is one id in both the approval and its audit rows.
func TestIntegration_ReplacedApprovalNamesThePerson(t *testing.T) {
	f := newRecordsFixture(t)
	user := uuid.NewString()
	cred := credstore.Credential{ID: "jwt:" + uuid.NewString(), UserID: "user:" + user, TenantID: f.tenant, IsAdmin: true}
	for _, text := range []string{f.draft, f.editedText()} {
		body, err := json.Marshal(map[string]string{"record_id": f.recordID, "final_text": text, "content_hash": f.loadedHash(t)})
		if err != nil {
			t.Fatalf("marshal: %v", err)
		}
		ctx := authctx.WithCredential(tenantCtx(t, f.tenant), cred)
		rr := httptest.NewRecorder()
		f.h.Approve(rr, httptest.NewRequest(http.MethodPost, "/x", strings.NewReader(string(body))).WithContext(ctx))
		if rr.Code != http.StatusOK {
			t.Fatalf("approve: %d %s", rr.Code, rr.Body)
		}
	}
	var actor string
	if err := f.admin.QueryRow(context.Background(),
		`SELECT user_id FROM decision_audit_log WHERE tenant_id = $1 AND action = 'approval_reset' AND resource_id = $2`,
		f.tenant, f.recordID).Scan(&actor); err != nil {
		t.Fatalf("audit row: %v", err)
	}
	if actor != user {
		t.Fatalf("actor = %q, want %q", actor, user)
	}
}

// approvalRows returns the reason of each approval row of the fixture's
// section, oldest first (#3508).
func (f recordsFixture) approvalRows(t *testing.T) []map[string]any {
	t.Helper()
	rows, err := f.admin.Query(context.Background(),
		`SELECT user_id, reason FROM decision_audit_log
		 WHERE tenant_id = $1 AND action = $2 AND resource_type = 'board_narrative_section' AND resource_id = $3
		 ORDER BY occurred_at`,
		f.tenant, "board_narrative.approve", f.recordID) // the stored literal
	if err != nil {
		t.Fatalf("approval rows: %v", err)
	}
	defer rows.Close()
	var out []map[string]any
	for rows.Next() {
		var actor, reason string
		if err := rows.Scan(&actor, &reason); err != nil {
			t.Fatalf("scan: %v", err)
		}
		if actor != "key_3440" {
			t.Fatalf("approver = %q", actor)
		}
		var rec map[string]any
		if err := json.Unmarshal([]byte(reason), &rec); err != nil {
			t.Fatalf("decode %q: %v", reason, err)
		}
		out = append(out, rec)
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("approval rows: %v", err)
	}
	return out
}

func (f recordsFixture) resets(t *testing.T) int {
	t.Helper()
	return f.count(t, `SELECT count(*) FROM decision_audit_log
		WHERE tenant_id = $1 AND action = 'approval_reset' AND resource_id = $2`, f.tenant, f.recordID)
}

func TestIntegration_FirstApprovalIsRecorded(t *testing.T) {
	f := newRecordsFixture(t)
	row := f.list(t, f.tenant, true)[0]
	if code := f.approve(t, f.draft, row.ContentHash); code != http.StatusOK {
		t.Fatalf("approve: %d", code)
	}
	var prompt string
	if err := f.admin.QueryRow(context.Background(),
		`SELECT prompt_version FROM board_narrative_sections WHERE id = $1`, f.recordID).Scan(&prompt); err != nil {
		t.Fatalf("prompt version: %v", err)
	}
	want := map[string]any{
		"section": string(row.Section), "period_end": recordsPeriod,
		"model_name": row.ModelName, "model_version": row.ModelVersion,
		"prompt_version": prompt, "text_changed": false,
	}
	got := f.approvalRows(t)
	if len(got) != 1 || !reflect.DeepEqual(got[0], want) {
		t.Fatalf("records = %v, want one %v", got, want)
	}
}

// Every approval writes a row, and each difference is from the model draft.
func TestIntegration_ReplacedApprovalIsRecorded(t *testing.T) {
	f := newRecordsFixture(t)
	for _, text := range []string{f.editedText(), f.editedText(), f.draft} {
		if code := f.approve(t, text, f.loadedHash(t)); code != http.StatusOK {
			t.Fatalf("approve: %d", code)
		}
	}
	got := f.approvalRows(t)
	if len(got) != 3 {
		t.Fatalf("records = %v", got)
	}
	var removed, added []any
	draft, edited := strings.Split(f.draft, "\n"), strings.Split(f.editedText(), "\n")
	for i := range draft {
		if draft[i] != edited[i] {
			removed, added = append(removed, "- "+draft[i]), append(added, "+ "+edited[i])
		}
	}
	if len(removed) != 1 {
		t.Fatalf("the edit should change one line, got %v", removed)
	}
	for _, rec := range got[:2] {
		if rec["text_changed"] != true || !reflect.DeepEqual(rec["difference"], append(removed, added...)) {
			t.Fatalf("record = %v", rec)
		}
	}
	if got[2]["text_changed"] != false || got[2]["difference"] != nil {
		t.Fatalf("back to the draft: %v", got[2])
	}
	// Only the last approval replaced different approved text.
	if n := f.resets(t); n != 1 {
		t.Fatalf("approval_reset rows = %d, want 1", n)
	}
}

func TestIntegration_RejectionAndRefusalRecordNoApproval(t *testing.T) {
	f := newRecordsFixture(t)
	hash := f.loadedHash(t)
	if code := f.approve(t, f.draft, "stale"); code != http.StatusConflict {
		t.Fatalf("stale approve: %d", code)
	}
	if code := f.approve(t, "no citation", hash); code != http.StatusUnprocessableEntity {
		t.Fatalf("refused approve: %d", code)
	}
	if code := f.reject(t, f.tenant, true, hash); code != http.StatusNoContent {
		t.Fatalf("reject: %d", code)
	}
	if got := f.approvalRows(t); len(got) != 0 {
		t.Fatalf("approval rows = %v", got)
	}
	if n := f.count(t, `SELECT count(*) FROM decision_audit_log WHERE tenant_id = $1 AND action = $2`,
		f.tenant, boardnarrative.ActionReject); n != 1 {
		t.Fatalf("reject rows = %d", n)
	}
}

// The approval and its audit row commit together or not at all.
func TestIntegration_FailedAuditInsertLeavesTheSectionUnapproved(t *testing.T) {
	f := newRecordsFixture(t)
	ctx := context.Background()
	// Fails this tenant's approval rows only; other suites share the table.
	name := "fail_approval_audit_" + strings.ReplaceAll(f.tenant, "-", "")
	t.Cleanup(func() {
		for _, q := range []string{
			`DROP TRIGGER IF EXISTS ` + name + ` ON decision_audit_log`,
			`DROP FUNCTION IF EXISTS ` + name + `()`,
		} {
			if _, err := f.admin.Exec(context.Background(), q); err != nil {
				t.Errorf("cleanup: %v", err)
			}
		}
	})
	for _, q := range []string{
		`CREATE FUNCTION ` + name + `() RETURNS trigger LANGUAGE plpgsql AS
			$$ BEGIN RAISE EXCEPTION 'audit insert refused by the test'; END $$`,
		`CREATE TRIGGER ` + name + ` BEFORE INSERT ON decision_audit_log FOR EACH ROW
			WHEN (NEW.tenant_id = '` + uuid.MustParse(f.tenant).String() + `' AND NEW.action = 'board_narrative.approve')
			EXECUTE FUNCTION ` + name + `()`,
	} {
		if _, err := f.admin.Exec(ctx, q); err != nil {
			t.Fatalf("install trigger: %v", err)
		}
	}

	if code := f.approve(t, f.editedText(), f.loadedHash(t)); code != http.StatusInternalServerError {
		t.Fatalf("approve: %d", code)
	}
	got := f.list(t, f.tenant, true)[0]
	if got.HumanApproved || got.HumanApprover != "" || got.FinalText != "" {
		t.Fatalf("the section kept the approval: %+v", got)
	}
}
