//go:build integration

// #3228: a proposal that could never be applied is refused when filed,
// writing nothing; confirm never answers bad input with a 500; and a filer
// can list and withdraw their own proposals.

package mcpwriteproposals_test

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"google.golang.org/protobuf/types/known/structpb"
	"google.golang.org/protobuf/types/known/timestamppb"

	evidencev1 "github.com/mgoodric/security-atlas/gen/proto/evidence/v1"
	"github.com/mgoodric/security-atlas/internal/api"
	"github.com/mgoodric/security-atlas/internal/api/credstore"
	"github.com/mgoodric/security-atlas/internal/api/liveroletest"
	"github.com/mgoodric/security-atlas/internal/api/schemaregistry"
	"github.com/mgoodric/security-atlas/internal/api/testjwt"
	"github.com/mgoodric/security-atlas/internal/dbtest"
	"github.com/mgoodric/security-atlas/internal/evidence/ingest"
	"github.com/mgoodric/security-atlas/internal/tenancy"
)

type filing struct {
	reg               *schemaregistry.Service
	t                 *testing.T
	admin             *pgxpool.Pool
	srv               *api.Server
	url, tenant       string
	adminJWT          string
	user              uuid.UUID
	userJWT, otherJWT string
	controlID, riskID uuid.UUID
}

func newFiling(t *testing.T) filing {
	t.Helper()
	admin := dbtest.NewMigratePool(t)
	app := dbtest.NewAppPool(t)
	tenant := dbtest.SeedTenant(t, admin, "me_audit_log", "evidence_audit_log", "evidence_records",
		"controls", "mcp_write_proposals", "risk_audit_log", "risks", "org_risk_categories")
	ctx := context.Background()
	reg := schemaregistry.NewService(admin)
	if _, _, err := reg.ImportPlatformSchemas(ctx, schemaregistry.PlatformSchemasFS()); err != nil {
		t.Fatalf("ImportPlatformSchemas: %v", err)
	}
	srv := api.New(api.Config{RotationGrace: time.Hour, IngestService: ingest.New(app, reg), SchemaRegistry: reg})
	srv.AttachDB(app)
	liveroletest.Attach(t, srv, app)
	f := filing{reg: reg, t: t, admin: admin, srv: srv, tenant: tenant, user: uuid.New()}
	f.adminJWT = liveroletest.Bearer(t, srv, tenant, "admin")
	f.userJWT = liveroletest.PersonAs(t, srv, tenant, f.user, "grc_engineer")
	f.otherJWT = liveroletest.Bearer(t, srv, tenant, "grc_engineer")
	ts := httptest.NewServer(srv.HTTPHandlerForTests())
	t.Cleanup(ts.Close)
	f.url = ts.URL + "/v1/mcp/write-proposals"

	f.controlID = uuid.New()
	if _, err := admin.Exec(ctx, `
		INSERT INTO controls (id, tenant_id, title, control_family, implementation_type, bundle_id)
		VALUES ($1, $2, 'Target', 'GOV', 'manual_attested', $3)`,
		f.controlID, tenant, "legacy_"+f.controlID.String()); err != nil {
		t.Fatalf("seed control: %v", err)
	}
	f.riskID = seedLinkRisk(t, admin, tenant, "org")
	return f
}

func (f filing) file(bearer, tool, input string) (int, string) {
	f.t.Helper()
	body := fmt.Sprintf(`{"tool_name":%q,"tool_input":%s,"ai_model_name":"m","ai_model_version":"v"}`, tool, input)
	resp, raw := doJSON(f.t, http.MethodPost, f.url, bearer, body)
	return resp.StatusCode, string(raw)
}

// program counts every row a filing could leave behind.
func (f filing) program() string {
	f.t.Helper()
	var out []string
	for _, table := range []string{"mcp_write_proposals", "risks", "risk_audit_log",
		"org_risk_categories", "evidence_records", "evidence_audit_log"} {
		var n int
		if err := f.admin.QueryRow(context.Background(),
			`SELECT count(*) FROM `+table+` WHERE tenant_id = $1`, f.tenant).Scan(&n); err != nil {
			f.t.Fatalf("count %s: %v", table, err)
		}
		out = append(out, fmt.Sprintf("%s=%d", table, n))
	}
	return strings.Join(out, " ")
}

// badInputs is one or more refused inputs per write tool, and the field the
// refusal must name.
func (f filing) badInputs() []struct{ tool, input, field string } {
	missing := uuid.NewString()
	push := func(control, kind, extra string) string {
		return fmt.Sprintf(`{"control_id":%q,"kind":%q,"result":"pass"%s}`, control, kind, extra)
	}
	ok := `,"payload":{"attestor":"a","statement":"s"}`
	c, r := f.controlID.String(), f.riskID.String()
	return []struct{ tool, input, field string }{
		{"create_risk", `{"title":"t"}`, "category"},
		{"create_risk", `{"category":"operational"}`, "title"},
		{"create_risk", `{"title":5,"category":"operational"}`, "title"},
		{"create_risk", `{"title":"t","category":"nope"}`, "category"},
		{"create_risk", `{"title":"t","category":"operational","treatment":"nope"}`, "treatment"},
		{"create_risk", `{"title":"t","category":"operational","methodology":"nope"}`, "methodology"},
		{"create_risk", `{"title":"a\u0000b","category":"operational"}`, "in tool_input.title "},
		{"update_control_state", fmt.Sprintf(`{"control_id":%q,"state":"pass"}`, missing), "control_id"},
		{"update_control_state", fmt.Sprintf(`{"control_id":%q,"state":"maybe"}`, c), "update_control_state: state: "},
		{"update_control_state", fmt.Sprintf(`{"control_id":%q}`, c), "update_control_state: state is required"},
		{"push_evidence", push(missing, "manual.attestation.v1", ok), "control_id"},
		{"push_evidence", push("x", "manual.attestation.v1", ok), "control_id"},
		{"push_evidence", push(c, "no.such.kind.v1", ok), "kind"},
		{"push_evidence", push(c, "policy.acknowledgment.v1", ok), "kind"},
		{"push_evidence", push(c, "manual.attestation.v1", `,"payload":{"attestor":"a"}`), "statement"},
		{"push_evidence", push(c, "manual.attestation.v1", ok+`,"observed_at":"yesterday"`), "observed_at"},
		{"update_risk_treatment", fmt.Sprintf(`{"risk_id":%q,"treatment":"avoid"}`, missing), "risk_id"},
		{"update_risk_treatment", fmt.Sprintf(`{"risk_id":%q,"treatment":"mitigate"}`, r), "mitigate"},
		{"update_risk_treatment", fmt.Sprintf(`{"risk_id":%q,"treatment":"accept","acceptance_status":"proposed","justification":"j"}`, r), "accepted_until"},
		{"link_child_risks", fmt.Sprintf(`{"parent_risk_id":%q,"child_risk_ids":[%q]}`, missing, r), "parent_risk_id"},
		{"link_child_risks", fmt.Sprintf(`{"parent_risk_id":%q,"child_risk_ids":[%q]}`, r, missing), "child_risk_ids"},
		{"unlink_child_risk", fmt.Sprintf(`{"parent_risk_id":%q,"child_risk_id":%q}`, r, missing), "child_risk_id"},
	}
}

func TestFiling3228_RefusesBadInputAndWritesNothing(t *testing.T) {
	f := newFiling(t)
	before := f.program()
	for _, tc := range f.badInputs() {
		status, body := f.file(f.userJWT, tc.tool, tc.input)
		if status != http.StatusBadRequest || !strings.Contains(body, tc.field) {
			t.Errorf("file %s %s: %d %s; want 400 naming %q", tc.tool, tc.input, status, body, tc.field)
		}
	}
	if after := f.program(); after != before {
		t.Fatalf("refused filings wrote rows:\n before %s\n after  %s", before, after)
	}
}

// A valid filing of an evidence tool stores the proposal and nothing else.
func TestFiling3228_ValidFilingWritesOnlyTheProposal(t *testing.T) {
	f := newFiling(t)
	before := f.program()
	for tool, input := range map[string]string{
		"push_evidence": fmt.Sprintf(`{"control_id":%q,"kind":"manual.attestation.v1","result":"pass","payload":{"attestor":"a","statement":"s"}}`, f.controlID),
		"create_risk":   `{"title":"t","category":"operational"}`,
	} {
		if status, body := f.file(f.userJWT, tool, input); status != http.StatusCreated {
			t.Fatalf("file %s: %d %s", tool, status, body)
		}
	}
	want := strings.Replace(before, "mcp_write_proposals=0", "mcp_write_proposals=2", 1)
	if after := f.program(); after != want {
		t.Fatalf("after valid filings:\n got  %s\n want %s", after, want)
	}
}

// Rows filed before the check (inserted directly) are never a 500 on
// confirm, stay pending, and can be rejected.
func TestFiling3228_ConfirmOfOldBadRowsIsNever500(t *testing.T) {
	f := newFiling(t)
	cases := f.badInputs()
	cases = append(cases,
		struct{ tool, input, field string }{"create_risk", `[1]`, ""},
		struct{ tool, input, field string }{"push_evidence", `{}`, ""},
	)
	for _, tc := range cases {
		if strings.Contains(tc.input, `\u0000`) {
			continue // jsonb never stored it
		}
		id := seedProposal(t, f.admin, f.tenant, tc.tool, tc.input)
		resp, raw := doJSON(t, http.MethodPost, f.url+"/"+id+"/confirm", f.adminJWT, "")
		if resp.StatusCode < 400 || resp.StatusCode >= 500 || !strings.Contains(string(raw), tc.field) {
			t.Errorf("confirm %s %s: %d %s; want 4xx naming %q", tc.tool, tc.input, resp.StatusCode, raw, tc.field)
			continue
		}
		resp, raw = doJSON(t, http.MethodPost, f.url+"/"+id+"/reject", f.adminJWT, "")
		if resp.StatusCode != http.StatusOK {
			t.Errorf("reject %s: %d %s", tc.tool, resp.StatusCode, raw)
		}
	}
}

func TestFiling3228_CapListAndWithdrawFollowThePerson(t *testing.T) {
	f := newFiling(t)
	// A renewed token: same person, new jti.
	renewed := liveroletest.Session(t, f.srv, f.tenant, f.user, "grc_engineer")
	input := `{"title":"t","category":"operational"}`
	var ids []string
	for i, bearer := range []string{f.userJWT, f.userJWT, f.userJWT, renewed, renewed} {
		status, body := f.file(bearer, "create_risk", input)
		if status != http.StatusCreated {
			t.Fatalf("file %d: %d %s", i, status, body)
		}
		var env struct {
			Proposal struct{ ID string } `json:"proposal"`
		}
		_ = json.Unmarshal([]byte(body), &env)
		ids = append(ids, env.Proposal.ID)
	}
	if status, body := f.file(renewed, "create_risk", input); status != http.StatusTooManyRequests || !strings.Contains(body, "withdraw_proposal") {
		t.Fatalf("sixth: %d %s; want 429 saying how to free a place", status, body)
	}
	if status, body := f.file(f.otherJWT, "create_risk", `{"title":"theirs","category":"operational"}`); status != http.StatusCreated {
		t.Fatalf("another person's filing: %d %s", status, body)
	}

	mine := func(bearer string) (int, string) {
		resp, raw := doJSON(t, http.MethodGet, f.url+"?mine=true", bearer, "")
		if resp.StatusCode != http.StatusOK {
			t.Fatalf("list mine: %d %s", resp.StatusCode, raw)
		}
		var env struct {
			Count int `json:"count"`
		}
		_ = json.Unmarshal(raw, &env)
		return env.Count, string(raw)
	}
	if n, body := mine(renewed); n != 5 || strings.Contains(body, "theirs") {
		t.Fatalf("list mine = %d %s; want the person's 5", n, body)
	}

	withdraw := func(bearer, id string) (int, string) {
		resp, raw := doJSON(t, http.MethodPost, f.url+"/"+id+"/withdraw", bearer, "")
		return resp.StatusCode, string(raw)
	}
	for name, bearer := range map[string]string{"another grc_engineer": f.otherJWT, "an admin": f.adminJWT} {
		if status, body := withdraw(bearer, ids[0]); status != http.StatusForbidden {
			t.Fatalf("%s withdraws: %d %s; want 403", name, status, body)
		}
	}
	status, body := withdraw(renewed, ids[0])
	if status != http.StatusOK || !strings.Contains(body, `"state":"withdrawn"`) {
		t.Fatalf("withdraw own: %d %s", status, body)
	}
	if status, body := withdraw(renewed, ids[0]); status != http.StatusConflict {
		t.Fatalf("withdraw twice: %d %s; want 409", status, body)
	}
	if resp, raw := doJSON(t, http.MethodPost, f.url+"/"+ids[0]+"/confirm", f.adminJWT, ""); resp.StatusCode != http.StatusConflict {
		t.Fatalf("confirm withdrawn: %d %s; want 409", resp.StatusCode, raw)
	}

	var actor, principal, proposalID string
	if err := f.admin.QueryRow(context.Background(), `
		SELECT user_id::text, actor_principal, after->>'proposal_id' FROM me_audit_log
		WHERE tenant_id = $1 AND action = 'mcp_proposal_withdraw'`, f.tenant).Scan(&actor, &principal, &proposalID); err != nil {
		t.Fatalf("read audit row (want exactly one): %v", err)
	}
	if actor != f.user.String() || principal != f.user.String() || proposalID != ids[0] {
		t.Fatalf("audit row = %s %s %s; want %s twice and %s", actor, principal, proposalID, f.user, ids[0])
	}
	if status, body := f.file(renewed, "create_risk", input); status != http.StatusCreated {
		t.Fatalf("file after withdrawing: %d %s", status, body)
	}
}

// A proposal filed through the API while valid, and not valid any more when
// confirmed, gets the reason and can still be rejected.
func TestFiling3228_StaleProposalGivesReasonAndCanBeRejected(t *testing.T) {
	f := newFiling(t)
	ctx := context.Background()
	cases := []struct{ name, input, stale, want string }{
		{"archived category", `{"title":"t","category":"privacy"}`,
			`UPDATE org_risk_categories SET archived = true WHERE tenant_id = $1 AND slug = 'privacy'`, "archived"},
		{"disabled owner", fmt.Sprintf(`{"title":"t","category":"operational","owner_user_id":%q}`, f.user),
			`UPDATE users SET status = 'disabled' WHERE tenant_id = $1 AND id = '` + f.user.String() + `'`, "owner_user_id"},
	}
	if _, err := f.admin.Exec(ctx, `SELECT seed_risk_categories($1)`, f.tenant); err != nil {
		t.Fatalf("seed categories: %v", err)
	}
	ids := make([]string, len(cases))
	for i, tc := range cases {
		status, body := f.file(f.userJWT, "create_risk", tc.input)
		if status != http.StatusCreated {
			t.Fatalf("file %s: %d %s", tc.name, status, body)
		}
		var env struct {
			Proposal struct{ ID string } `json:"proposal"`
		}
		_ = json.Unmarshal([]byte(body), &env)
		ids[i] = env.Proposal.ID
	}
	for i, tc := range cases {
		if _, err := f.admin.Exec(ctx, tc.stale, f.tenant); err != nil {
			t.Fatalf("make %s stale: %v", tc.name, err)
		}
		resp, raw := doJSON(t, http.MethodPost, f.url+"/"+ids[i]+"/confirm", f.adminJWT, "")
		if resp.StatusCode != http.StatusBadRequest || !strings.Contains(string(raw), tc.want) {
			t.Errorf("confirm %s: %d %s; want 400 saying %q", tc.name, resp.StatusCode, raw, tc.want)
		}
		resp, raw = doJSON(t, http.MethodPost, f.url+"/"+ids[i]+"/reject", f.adminJWT, "")
		if resp.StatusCode != http.StatusOK {
			t.Errorf("reject %s: %d %s", tc.name, resp.StatusCode, raw)
		}
	}
}

// ----- #3287 -----

// filedID files a proposal that must be accepted and returns its id.
func (f filing) filedID(bearer, tool, input string) string {
	f.t.Helper()
	status, body := f.file(bearer, tool, input)
	var env struct {
		Proposal struct{ ID string } `json:"proposal"`
	}
	_ = json.Unmarshal([]byte(body), &env)
	if status != http.StatusCreated || env.Proposal.ID == "" {
		f.t.Fatalf("file %s: %d %s; want 201", tool, status, body)
	}
	return env.Proposal.ID
}

func (f filing) post(bearer, id, verb, body string) (int, string) {
	f.t.Helper()
	resp, raw := doJSON(f.t, http.MethodPost, f.url+"/"+id+"/"+verb, bearer, body)
	return resp.StatusCode, string(raw)
}

func (f filing) count(query string, args ...any) int {
	f.t.Helper()
	var n int
	if err := f.admin.QueryRow(context.Background(), query, args...).Scan(&n); err != nil {
		f.t.Fatalf("count: %v", err)
	}
	return n
}

func (f filing) proposalState(id string) string {
	f.t.Helper()
	var s string
	if err := f.admin.QueryRow(context.Background(),
		`SELECT state FROM mcp_write_proposals WHERE id = $1`, id).Scan(&s); err != nil {
		f.t.Fatalf("state: %v", err)
	}
	return s
}

// held runs requests while lockSQL is held by another transaction, and
// releases it once two of them wait on a lock matching waiting. The requests
// return their status and body.
func (f filing) held(lockSQL, waiting string, requests []*http.Request) (statuses []int, bodies []string) {
	f.t.Helper()
	ctx := context.Background()
	tx, err := f.admin.Begin(ctx)
	if err != nil {
		f.t.Fatalf("begin: %v", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	if _, err := tx.Exec(ctx, lockSQL); err != nil {
		f.t.Fatalf("hold lock: %v", err)
	}
	type answer struct {
		status int
		body   string
	}
	answers := make(chan answer, len(requests))
	for _, req := range requests {
		go func() {
			resp, err := http.DefaultClient.Do(req)
			if err != nil {
				answers <- answer{body: err.Error()}
				return
			}
			defer func() { _ = resp.Body.Close() }()
			raw, _ := io.ReadAll(resp.Body)
			answers <- answer{resp.StatusCode, string(raw)}
		}()
	}
	deadline := time.Now().Add(10 * time.Second)
	for f.count(`SELECT count(*) FROM pg_locks WHERE NOT granted AND `+waiting) < 2 {
		if time.Now().After(deadline) {
			f.t.Fatal("two requests never waited on the held lock")
		}
		time.Sleep(20 * time.Millisecond)
	}
	if err := tx.Commit(ctx); err != nil {
		f.t.Fatalf("release: %v", err)
	}
	for range requests {
		a := <-answers
		statuses, bodies = append(statuses, a.status), append(bodies, a.body)
	}
	return statuses, bodies
}

func (f filing) request(bearer, url, body string) *http.Request {
	f.t.Helper()
	req, err := http.NewRequest(http.MethodPost, url, strings.NewReader(body))
	if err != nil {
		f.t.Fatalf("request: %v", err)
	}
	req.Header.Set("Authorization", "Bearer "+bearer)
	req.Header.Set("Content-Type", "application/json")
	return req
}

func TestFiling3287_ConcurrentFilingsCannotPassTheCap(t *testing.T) {
	f := newFiling(t)
	input := `{"title":"t","category":"operational"}`
	for range 4 {
		f.filedID(f.userJWT, "create_risk", input)
	}
	body := `{"tool_name":"create_risk","tool_input":` + input + `,"ai_model_name":"m","ai_model_version":"v"}`
	var requests []*http.Request
	for range 4 {
		requests = append(requests, f.request(f.userJWT, f.url, body))
	}
	// Inserts wait while the table is locked and counts do not, so without
	// serialisation every filing counts four.
	statuses, bodies := f.held(`LOCK TABLE mcp_write_proposals IN SHARE MODE`,
		`(relation = 'mcp_write_proposals'::regclass OR (locktype = 'advisory' AND classid = 23))`, requests)
	created := 0
	for i, status := range statuses {
		switch status {
		case http.StatusCreated:
			created++
		case http.StatusTooManyRequests:
		default:
			t.Errorf("filing: %d %s; want 201 or 429", status, bodies[i])
		}
	}
	pending := f.count(`SELECT count(*) FROM mcp_write_proposals WHERE tenant_id = $1 AND state = 'ai_proposed'`, f.tenant)
	if created != 1 || pending != 5 {
		t.Fatalf("created %d, pending %d; want 1 and 5", created, pending)
	}
}

func TestFiling3287_WithdrawRacingConfirmEndsOneWay(t *testing.T) {
	f := newFiling(t)
	id := f.filedID(f.userJWT, "push_evidence", fmt.Sprintf(
		`{"control_id":%q,"kind":"manual.attestation.v1","result":"pass","payload":{"attestor":"a","statement":"s"}}`, f.controlID))
	_, raw := doJSON(t, http.MethodGet, f.url+"/"+id, f.adminJWT, "")
	var shown struct {
		Review struct{ Version string } `json:"review"`
	}
	if err := json.Unmarshal(raw, &shown); err != nil || shown.Review.Version == "" {
		t.Fatalf("review: %v %s", err, raw)
	}
	statuses, bodies := f.held(`SELECT 1 FROM mcp_write_proposals WHERE id = '`+id+`' FOR UPDATE`,
		`locktype IN ('transactionid', 'tuple')`, []*http.Request{
			f.request(f.adminJWT, f.url+"/"+id+"/confirm", `{"review_version":"`+shown.Review.Version+`"}`),
			f.request(f.userJWT, f.url+"/"+id+"/withdraw", ""),
		})
	won, lost := 0, 0
	if statuses[0] != http.StatusOK {
		won, lost = 1, 0
	} else {
		lost = 1
	}
	if statuses[won] != http.StatusOK || statuses[lost] != http.StatusConflict ||
		!strings.Contains(bodies[lost], `"already_decided"`) {
		t.Fatalf("%v %v; want one 200 and one 409 already_decided", statuses, bodies)
	}
	state := f.proposalState(id)
	records := f.count(`SELECT count(*) FROM evidence_records WHERE tenant_id = $1`, f.tenant)
	if (state == "applied" && records != 1) || (state == "withdrawn" && records != 0) ||
		(state != "applied" && state != "withdrawn") {
		t.Fatalf("state %s with %d evidence records", state, records)
	}
}

// written records the evidence proposal id wrote, as its applier builds it.
func (f filing) written(id, tool, kind, fields string) string {
	f.t.Helper()
	payload := &structpb.Struct{}
	if err := payload.UnmarshalJSON([]byte(fields)); err != nil {
		f.t.Fatalf("payload: %v", err)
	}
	tenantCtx, err := tenancy.WithTenant(context.Background(), f.tenant)
	if err != nil {
		f.t.Fatalf("tenant ctx: %v", err)
	}
	tenantCtx, _ = ingest.WithAuditOutbox(tenantCtx)
	app := dbtest.NewAppPool(f.t)
	rec := &evidencev1.EvidenceRecord{
		IdempotencyKey: "mcp-proposal:" + id,
		EvidenceKind:   kind,
		SchemaVersion:  "1.0.0",
		ControlId:      f.controlID.String(),
		Scope:          []*evidencev1.ScopeDimension{{Key: "mcp_tool", Values: []string{tool}}},
		ObservedAt:     timestamppb.Now(),
		Result:         evidencev1.Result_RESULT_PASS,
		Payload:        payload,
		SourceAttribution: &evidencev1.SourceAttribution{
			ActorType: "system", ActorId: "mcp." + tool, SessionId: id,
		},
	}
	var receipt ingest.Receipt
	if err := pgx.BeginTxFunc(tenantCtx, app, pgx.TxOptions{}, func(tx pgx.Tx) error {
		if err := tenancy.ApplyTenant(tenantCtx, tx); err != nil {
			return err
		}
		var perr error
		receipt, _, perr = ingest.New(app, f.reg).ProcessInTx(tenantCtx, tx, rec,
			credstore.Credential{ID: "key_earlier", TenantID: f.tenant}, ingest.LedgerOptions{ProposalKey: true})
		return perr
	}); err != nil {
		f.t.Fatalf("write the earlier record: %v", err)
	}
	return receipt.RecordID
}

// The evidence a proposal wrote, as an earlier build could leave it, keeps
// the proposal from being ended as if nothing happened.
func TestFiling3287_RecordedEvidenceBlocksWithdrawAndReject(t *testing.T) {
	f := newFiling(t)
	for tool, input := range map[string]string{
		"push_evidence": fmt.Sprintf(
			`{"control_id":%q,"kind":"manual.attestation.v1","result":"pass","payload":{"attestor":"a","statement":"s"}}`, f.controlID),
		"update_control_state": fmt.Sprintf(`{"control_id":%q,"state":"pass"}`, f.controlID),
	} {
		id := f.filedID(f.userJWT, tool, input)
		kind, fields := "manual.attestation.v1", `{"attestor":"a","statement":"s"}`
		if tool == "update_control_state" {
			kind, fields = "manual.control_state_override.v1", `{"override_state":"pass","ai_proposed":true}`
		}
		record := f.written(id, tool, kind, fields)

		for verb, bearer := range map[string]string{"withdraw": f.userJWT, "reject": f.adminJWT} {
			status, body := f.post(bearer, id, verb, "")
			if status != http.StatusConflict || !strings.Contains(body, `"evidence_already_recorded"`) {
				t.Errorf("%s %s: %d %s; want 409 evidence_already_recorded", verb, tool, status, body)
			}
		}
		if state := f.proposalState(id); state != "ai_proposed" {
			t.Fatalf("%s: state %s; want ai_proposed", tool, state)
		}
		if n := f.count(`SELECT count(*) FROM me_audit_log WHERE tenant_id = $1 AND after->>'proposal_id' = $2`, f.tenant, id); n != 0 {
			t.Fatalf("%s: %d audit rows for a refused ending", tool, n)
		}
		status, body := f.post(f.adminJWT, id, "confirm", "")
		if status != http.StatusOK || !strings.Contains(body, `"applied_subject":"`+record+`"`) {
			t.Fatalf("confirm %s: %d %s; want 200 adopting record %s", tool, status, body, record)
		}
	}
}

func TestFiling3287_AnotherTenantCannotWithdraw(t *testing.T) {
	f := newFiling(t)
	id := f.filedID(f.userJWT, "create_risk", `{"title":"t","category":"operational"}`)
	other := dbtest.SeedTenant(t, f.admin, "me_audit_log", "mcp_write_proposals")
	for _, role := range []string{"grc_engineer", "admin"} {
		status, body := f.post(liveroletest.Bearer(t, f.srv, other, role), id, "withdraw", "")
		if status != http.StatusNotFound {
			t.Errorf("%s of another tenant: %d %s; want 404", role, status, body)
		}
	}
	if state := f.proposalState(id); state != "ai_proposed" {
		t.Fatalf("state %s; want ai_proposed", state)
	}
}

// A row filed before principals were recorded belongs to the credential that
// filed it, and to no other token of that person (D10).
func TestFiling3287_RowsFromBeforeTheChange(t *testing.T) {
	f := newFiling(t)
	input := `{"title":"t","category":"operational"}`
	// Test sessions carry no jti, so mint two that do: a real token's
	// credential id is its jti.
	token := func() string {
		claims := testjwt.OwnerFor(uuid.MustParse(f.tenant), []string{"grc_engineer"})
		claims.Subject, claims.ID = "user:"+f.user.String(), uuid.NewString()
		return f.srv.IssueTestJWT(t, claims)
	}
	filer, renewed := token(), token()
	var ids []string
	for range 5 {
		ids = append(ids, f.filedID(filer, "create_risk", input))
	}
	if _, err := f.admin.Exec(context.Background(),
		`UPDATE mcp_write_proposals SET created_by_principal = NULL WHERE tenant_id = $1`, f.tenant); err != nil {
		t.Fatalf("age the rows: %v", err)
	}
	if status, body := f.file(filer, "create_risk", input); status != http.StatusTooManyRequests {
		t.Fatalf("same credential: %d %s; want 429", status, body)
	}
	f.filedID(renewed, "create_risk", input)
	mine := func(bearer string) int {
		_, raw := doJSON(t, http.MethodGet, f.url+"?mine=true", bearer, "")
		var env struct{ Count int }
		_ = json.Unmarshal(raw, &env)
		return env.Count
	}
	// The filing credential also owns the new row: same person.
	if old, fresh := mine(filer), mine(renewed); old != 6 || fresh != 1 {
		t.Fatalf("mine = %d and %d; want 6 and 1", old, fresh)
	}
	if status, body := f.post(renewed, ids[0], "withdraw", ""); status != http.StatusForbidden {
		t.Fatalf("renewed token withdraws an old row: %d %s; want 403", status, body)
	}
	if status, body := f.post(filer, ids[0], "withdraw", ""); status != http.StatusOK {
		t.Fatalf("filing credential withdraws: %d %s", status, body)
	}
}

// The same, for a kind with redaction rules: the record read back from the
// ledger, redacted, with numbers, nested objects and lists, is recognised.
func TestFiling3287_RedactedEvidenceIsRecognised(t *testing.T) {
	f := newFiling(t)
	ctx := context.Background()
	if _, err := f.reg.Register(ctx, schemaregistry.RegisterRequest{
		TenantID: f.tenant, Kind: "acme.secret.v1", Semver: "1.0.0", Owner: "acme",
		IsAdmin: true, HasCredential: true,
		SchemaJSON: []byte(`{"$schema":"https://json-schema.org/draft/2020-12/schema","type":"object",
			"x-redaction-rules":["$.api_key","$.items[*].token"],"additionalProperties":true}`),
	}); err != nil {
		t.Fatalf("register: %v", err)
	}
	fields := `{"api_key":"hunter2","count":3,"ratio":0.5,"none":null,"items":[{"token":"t","n":1.25}],"nested":{"ok":true,"list":[1,"two"]}}`
	id := f.filedID(f.userJWT, "push_evidence", fmt.Sprintf(
		`{"control_id":%q,"kind":"acme.secret.v1","result":"pass","payload":%s}`, f.controlID, fields))
	f.written(id, "push_evidence", "acme.secret.v1", fields)
	var stored string
	if err := f.admin.QueryRow(ctx, `SELECT payload::text FROM evidence_records WHERE tenant_id = $1`,
		f.tenant).Scan(&stored); err != nil || strings.Contains(stored, "hunter2") {
		t.Fatalf("stored payload %s: %v; want it redacted", stored, err)
	}
	if status, body := f.post(f.userJWT, id, "withdraw", ""); status != http.StatusConflict {
		t.Fatalf("withdraw: %d %s; want 409", status, body)
	}
}

// An earlier build ignored a field this tool does not take. Such a proposal
// cannot be confirmed, so it can still be rejected, and the record is logged
// by id.
func TestFiling3287_InputNoRecordCanBeBuiltFromIsLogged(t *testing.T) {
	f := newFiling(t)
	id := seedProposal(t, f.admin, f.tenant, "push_evidence", fmt.Sprintf(
		`{"control_id":%q,"kind":"manual.attestation.v1","result":"pass","extra":"x","payload":{"attestor":"a","statement":"secret-statement"}}`, f.controlID))
	record := f.written(id, "push_evidence", "manual.attestation.v1", `{"attestor":"a","statement":"secret-statement"}`)

	var log bytes.Buffer
	prev := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(&log, nil)))
	t.Cleanup(func() { slog.SetDefault(prev) })
	if status, body := f.post(f.adminJWT, id, "reject", ""); status != http.StatusOK {
		t.Fatalf("reject: %d %s", status, body)
	}
	line := log.String()
	if !strings.Contains(line, "proposal_id="+id) || !strings.Contains(line, "record_id="+record) ||
		strings.Contains(line, "secret-statement") {
		t.Fatalf("log %q; want both ids and no payload", line)
	}
}

// A record under a proposal's key that differs from it: the proposal page
// still loads, confirm answers 409, and reject works.
func TestFiling_DifferingRecordUnderKeyCanBeRejected(t *testing.T) {
	f := newFiling(t)
	id := f.filedID(f.userJWT, "push_evidence", fmt.Sprintf(
		`{"control_id":%q,"kind":"manual.attestation.v1","result":"pass","payload":{"attestor":"a","statement":"s"}}`, f.controlID))
	f.written(id, "push_evidence", "manual.attestation.v1", `{"attestor":"a","statement":"other"}`)

	resp, raw := doJSON(t, http.MethodGet, f.url+"/"+id, f.adminJWT, "")
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("get: %d %s", resp.StatusCode, raw)
	}
	var page struct {
		Review struct{ Blocked, Version string } `json:"review"`
	}
	if err := json.Unmarshal(raw, &page); err != nil || page.Review.Blocked == "" {
		t.Fatalf("review = %s (%v), want a blocked reason", raw, err)
	}
	status, body := f.post(f.adminJWT, id, "confirm", fmt.Sprintf(`{"review_version":%q}`, page.Review.Version))
	if status != http.StatusConflict || !strings.Contains(body, "idempotency_mismatch") {
		t.Fatalf("confirm: %d %s, want 409 idempotency_mismatch", status, body)
	}
	if status, body = f.post(f.adminJWT, id, "reject", `{"reason":"sample"}`); status != http.StatusOK {
		t.Fatalf("reject: %d %s", status, body)
	}
}
