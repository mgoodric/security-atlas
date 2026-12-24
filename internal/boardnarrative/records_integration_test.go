//go:build integration

// #3440 — the stored-section read and the reject behind the narrative page,
// through the HTTP handlers, against real Postgres with RLS.

package boardnarrative_test

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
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

	if _, err := f.svc.Approve(tenantCtx(t, f.tenant), boardnarrative.ApproveParams{
		RecordID: uuid.MustParse(f.recordID), FinalText: "Edited final text.", Approver: "key_3440",
	}); err != nil {
		t.Fatalf("Approve: %v", err)
	}
	got = f.list(t, f.tenant, false)
	if len(got) != 1 || got[0].FinalText != "Edited final text." || got[0].Draft != "" || got[0].ContentHash != "" || !got[0].HumanApproved {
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
		RecordID: uuid.MustParse(f.recordID), FinalText: f.draft, Approver: "key_3440",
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
