//go:build integration

// #3227 — the MCP read tools answer "what's failing, and why?" and "what
// evidence is stale?" end to end: the real tools, over the production router
// (JWT, tenancy, OPA), on real Postgres under RLS, with control state written
// by the real evaluation engine over more than 60 controls.
//
// Requires DATABASE_URL_APP (atlas_app, RLS) and DATABASE_URL (migrate role).
package api_test

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/mgoodric/security-atlas/internal/api/testjwt"
	"github.com/mgoodric/security-atlas/internal/eval"
	"github.com/mgoodric/security-atlas/internal/evidence/routed"
	"github.com/mgoodric/security-atlas/internal/mcp"
	"github.com/mgoodric/security-atlas/internal/mcp/tools"
	"github.com/mgoodric/security-atlas/internal/scope"
	"github.com/mgoodric/security-atlas/internal/tenancy"
)

// sentinel3227 sits in every seeded payload; no tool may ever return it.
const sentinel3227 = "SENTINEL-3227-raw-payload"

type mcpSeed3227 struct {
	*naEnv2134
	queryFail, recordFail, stale, missing, excepted, twinA, twinB, imported, superseded uuid.UUID
	badSyntax, badRuntime, runaway, slow                                                uuid.UUID
}

func seedMCP3227(t *testing.T) *mcpSeed3227 {
	t.Helper()
	s := &mcpSeed3227{naEnv2134: newNAEnv2134(t)}
	ctx := context.Background()
	tenant := s.fx.A.ID
	now := time.Now().UTC()
	t.Cleanup(func() {
		// Before the fixture's cleanup of controls (cleanups run LIFO).
		for _, table := range []string{"evidence_records", "control_owner_assignments", "exceptions", "control_evaluations"} {
			_, _ = s.migrate.Exec(context.Background(), "DELETE FROM "+table+" WHERE tenant_id = $1", tenant)
		}
	})
	exec := func(q string, args ...any) {
		t.Helper()
		if _, err := s.migrate.Exec(ctx, q, args...); err != nil {
			t.Fatalf("seed: %v", err)
		}
	}
	var mine []uuid.UUID
	control := func(title, scfID, bundleID, queries, refs string) uuid.UUID {
		t.Helper()
		id := uuid.New()
		exec(`INSERT INTO controls (id, tenant_id, scf_id, title, control_family, implementation_type,
				bundle_id, evidence_queries, external_refs, applicability_expr, freshness_class, lifecycle_state)
			VALUES ($1, $2, $3, $4, 'IAC', 'automated', $5, $6::jsonb, $7::jsonb, 'true', 'monthly', 'active')`,
			id, tenant, scfID, title, bundleID, queries, refs)
		mine = append(mine, id)
		return id
	}
	evidence := func(controlID *uuid.UUID, ref, kind, result string, age time.Duration) {
		t.Helper()
		id := uuid.New()
		at := now.Add(-age)
		exec(`INSERT INTO evidence_records (id, tenant_id, control_id, control_ref, evidence_kind,
				observed_at, ingested_at, provenance, result, payload, hash)
			VALUES ($1, $2, $3, $4, $5, $6, $6, '{}'::jsonb, $7, $8::jsonb, $9)`,
			id, tenant, controlID, ref, kind, at, result,
			fmt.Sprintf(`{"encrypted":false,"note":%q}`, sentinel3227), "hash-3227-"+id.String())
	}
	bound := func(id uuid.UUID, kind, result string, age time.Duration) {
		t.Helper()
		evidence(&id, id.String(), kind, result, age)
	}
	const day = 24 * time.Hour

	for i := 0; i < 60; i++ {
		id := control(fmt.Sprintf("Passing control %02d", i), fmt.Sprintf("PAS-%02d", i), fmt.Sprintf("pas-%02d", i), "[]", "[]")
		bound(id, "test.pass.v1", "pass", day)
	}
	// The record says pass; the control's query says fail.
	s.queryFail = control("Disks are encrypted", "CRY-01", "cry-disk",
		`[{"id":"enc","language":"jsonpath","expression":"$.encrypted","evidence_kind":"test.disk.v1"}]`, "[]")
	bound(s.queryFail, "test.disk.v1", "pass", day)
	s.recordFail = control("MFA is enforced", "IAC-06", "iac-mfa", "[]", "[]")
	bound(s.recordFail, "test.mfa.v1", "fail", 2*day)
	bound(s.recordFail, "test.mfa.v1", "pass", 3*day)
	s.stale = control("Access review is done", "IAC-17", "iac-review", "[]", "[]")
	bound(s.stale, "test.review.v1", "pass", 200*day)
	s.missing = control("Backups are tested", "BCD-11", "bcd-restore",
		`[{"id":"r","language":"jsonpath","expression":"$.encrypted","evidence_kind":"test.restore.v1"}]`, "[]")
	bound(s.missing, "test.other.v1", "pass", day)
	s.excepted = control("Legacy host is patched", "VPM-05", "vpm-legacy", "[]", "[]")
	bound(s.excepted, "test.patch.v1", "fail", day)
	exec(`INSERT INTO exceptions (id, tenant_id, control_id, scope_cell_predicate, justification,
			requested_by, requested_at, expires_at, activated_at, status)
		VALUES ($1, $2, $3, '{}'::jsonb, 'legacy host', 'tester', now(), $4, now(), 'active')`,
		uuid.New(), tenant, s.excepted, now.Add(30*day))
	s.twinA = control("Logs are retained, app", "MON-10", "mon-app", "[]", "[]")
	s.twinB = control("Logs are retained, infra", "MON-10", "mon-infra", "[]", "[]")
	s.imported = control("Visitor access is logged", "PES-03", "org-ac-7-visitors", "[]",
		`[{"system":"organisation","kind":"reference","id":"AC.7 (visitors)"},{"system":"soc2","kind":"tested_under","id":"CC6.4"}]`)
	bound(s.imported, "test.visitor.v1", "pass", day)
	// Records with no control_id. Only the control's UUID in control_ref
	// makes one count, and never for a routed kind.
	evidence(nil, s.imported.String(), "test.byuuid.v1", "pass", day)
	evidence(nil, "org-ac-7-visitors", "test.byslug.v1", "pass", day)
	evidence(nil, s.imported.String(), routed.Kinds()[0], "pass", day)
	// A replaced control version keeps its ledger rows.
	s.superseded = uuid.New()
	exec(`INSERT INTO controls (id, tenant_id, scf_id, title, control_family, implementation_type,
			bundle_id, evidence_queries, applicability_expr, freshness_class, lifecycle_state, superseded_by)
		VALUES ($1, $2, 'PES-03', 'Visitor log, first version', 'IAC', 'automated', 'org-ac-7-visitors',
			'[]'::jsonb, 'true', 'monthly', 'active', $3)`, s.superseded, tenant, s.imported)
	bound(s.superseded, "test.oldversion.v1", "pass", day)

	// Queries that cannot run. The engine can write no evaluation for them,
	// so the stored state is seeded.
	broken := func(title, scfID, language, expr string) uuid.UUID {
		t.Helper()
		queries, err := json.Marshal([]map[string]string{{"id": "q", "language": language, "expression": expr, "evidence_kind": "test.broken.v1"}})
		if err != nil {
			t.Fatal(err)
		}
		id := control(title, scfID, "broken-"+scfID, string(queries), "[]")
		mine = mine[:len(mine)-1]
		bound(id, "test.broken.v1", "pass", day)
		exec(`INSERT INTO control_evaluations (id, tenant_id, control_id, eval_run_id, evaluated_at,
				result, freshness_status, evidence_count_in_window, trigger)
			VALUES ($1, $2, $3, $4, now(), 'inconclusive', 'fresh', 1, 'manual')`,
			uuid.New(), tenant, id, uuid.New())
		return id
	}
	s.badSyntax = broken("Query with a syntax error", "BRK-01", "sql", "SELECT FROM WHERE")
	s.runaway = broken("Query that runs away", "BRK-03", "rego", runawayRego3227)
	s.slow = broken("Slow but valid query", "BRK-04", "rego", slowRego3227)
	s.badRuntime = broken("Query with a runtime error", "BRK-02", "sql",
		"SELECT CASE WHEN (payload->>'note')::int > 0 THEN 'pass' ELSE 'fail' END FROM evidence")

	exec(`INSERT INTO control_owner_assignments (tenant_id, control_id, owner_user_id, assigned_by)
		VALUES ($1, $2, $3, $3)`, tenant, s.queryFail, s.fx.A.Owner)

	tctx, err := tenancy.WithTenant(ctx, tenant)
	if err != nil {
		t.Fatalf("tenant ctx: %v", err)
	}
	engine := eval.NewEngine(eval.NewStore(s.app), scope.NewStore(s.app))
	for _, id := range mine {
		if _, err := engine.EvaluateControl(tctx, id, eval.TriggerManual, eval.FarFuture); err != nil {
			t.Fatalf("evaluate %s: %v", id, err)
		}
	}
	return s
}

// session3227 is one assistant's tool set; calls counts tool calls.
type session3227 struct {
	tools map[string]mcp.Tool
	calls int
}

func (s *mcpSeed3227) session(t *testing.T, bearer string) *session3227 {
	t.Helper()
	client, err := mcp.NewClient(s.url, bearer, "v0.0.0-test")
	if err != nil {
		t.Fatalf("NewClient: %v", err)
	}
	out := &session3227{tools: map[string]mcp.Tool{}}
	for _, tool := range tools.All(client) {
		out.tools[tool.Definition().Name] = tool
	}
	return out
}

func (s *session3227) try(t *testing.T, name, args string) (string, error) {
	t.Helper()
	s.calls++
	res, err := s.tools[name].Handle(context.Background(), json.RawMessage(args))
	if err != nil {
		return "", err
	}
	raw, err := json.Marshal(res)
	if err != nil {
		t.Fatalf("marshal %s: %v", name, err)
	}
	if strings.Contains(string(raw), sentinel3227) {
		t.Errorf("%s %s returned a raw payload: %s", name, args, raw)
	}
	return string(raw), nil
}

func (s *session3227) call(t *testing.T, name, args string, into any) {
	t.Helper()
	raw, err := s.try(t, name, args)
	if err != nil {
		t.Fatalf("%s %s: %v", name, args, err)
	}
	if err := json.Unmarshal([]byte(raw), into); err != nil {
		t.Fatalf("decode %s: %v", name, err)
	}
}

type mcpControl3227 struct {
	ID    string `json:"id"`
	State *struct {
		Result          string  `json:"result"`
		FreshnessStatus string  `json:"freshness_status"`
		EvaluatedAt     string  `json:"evaluated_at"`
		LastObservedAt  *string `json:"last_observed_at"`
	} `json:"state"`
	Frameworks []string `json:"frameworks"`
	OwnerName  string   `json:"owner_name"`
}

type mcpList3227 struct {
	Controls []mcpControl3227 `json:"controls"`
	Total    int              `json:"total"`
	Capped   bool             `json:"capped"`
}

func (l mcpList3227) ids() map[string]mcpControl3227 {
	out := map[string]mcpControl3227{}
	for _, c := range l.Controls {
		out[c.ID] = c
	}
	return out
}

type mcpGet3227 struct {
	Control     mcpControl3227 `json:"control"`
	Explanation struct {
		Recomputed string `json:"recomputed_result"`
		Queries    []struct {
			Kind   string `json:"evidence_kind"`
			Result string `json:"result"`
		} `json:"queries"`
		Missing         []string `json:"missing_evidence_kinds"`
		LastStaleAt     *string  `json:"last_stale_observed_at"`
		RecordsWithheld bool     `json:"records_withheld"`
		RecordTotal     int      `json:"record_total"`
		Records         []struct {
			ID     string `json:"evidence_id"`
			Result string `json:"result"`
		} `json:"records"`
	} `json:"explanation"`
}

func TestMCPAnswers3227_FailingAndWhy(t *testing.T) {
	s := seedMCP3227(t)
	ai := s.session(t, s.owner)

	var failing mcpList3227
	ai.call(t, "list_controls", `{"state":"fail"}`, &failing)
	got := failing.ids()
	want := []uuid.UUID{s.queryFail, s.recordFail, s.fx.A.FailingControl}
	if failing.Total != len(want) || failing.Capped {
		t.Fatalf("failing total=%d capped=%v; want %d, false", failing.Total, failing.Capped, len(want))
	}
	why := map[uuid.UUID]mcpGet3227{}
	for _, id := range want {
		c, ok := got[id.String()]
		if !ok || c.State == nil || c.State.Result != "fail" || c.State.EvaluatedAt == "" || c.Frameworks == nil {
			t.Fatalf("failing list lacks state for %s: %+v", id, c)
		}
		var one mcpGet3227
		ai.call(t, "get_control", fmt.Sprintf(`{"anchor_id":%q}`, id), &one)
		why[id] = one
	}
	if ai.calls > 5 {
		t.Errorf("what's failing and why took %d tool calls; want at most 5", ai.calls)
	}

	q := why[s.queryFail]
	if q.Control.OwnerName != "Owner A" {
		t.Errorf("owner = %q; want Owner A", q.Control.OwnerName)
	}
	if x := q.Explanation; x.Recomputed != "fail" || len(x.Queries) != 1 || x.Queries[0].Result != "fail" ||
		x.Queries[0].Kind != "test.disk.v1" || len(x.Records) != 1 || x.Records[0].Result != "pass" {
		t.Errorf("query failure explanation = %+v; want one failing query over one passing record", x)
	}
	if x := why[s.recordFail].Explanation; x.RecordTotal != 2 || len(x.Records) != 2 || x.Records[0].Result != "fail" {
		t.Errorf("record failure explanation = %+v; want the failing record first of 2", x)
	}
}

func TestMCPAnswers3227_StaleEvidence(t *testing.T) {
	s := seedMCP3227(t)
	ai := s.session(t, s.owner)

	var stale, none mcpList3227
	ai.call(t, "list_controls", `{"freshness":"stale"}`, &stale)
	ai.call(t, "list_controls", `{"freshness":"no_evidence"}`, &none)
	var one mcpGet3227
	ai.call(t, "get_control", `{"anchor_id":"IAC-17"}`, &one)
	if ai.calls > 5 {
		t.Errorf("what evidence is stale took %d tool calls; want at most 5", ai.calls)
	}
	c, ok := stale.ids()[s.stale.String()]
	if !ok || stale.Total != 1 || c.State.LastObservedAt == nil {
		t.Errorf("stale = %+v; want only %s with its last observation", stale, s.stale)
	}
	if _, ok := none.ids()[s.twinA.String()]; !ok {
		t.Errorf("no_evidence lacks the control nothing was pushed for")
	}
	if x := one.Explanation; x.LastStaleAt == nil || x.RecordTotal != 0 {
		t.Errorf("stale explanation = %+v; want last_stale_observed_at and no records used", x)
	}

	var missing mcpGet3227
	ai.call(t, "get_control", `{"anchor_id":"bcd-restore"}`, &missing)
	if x := missing.Explanation; len(x.Missing) != 1 || x.Missing[0] != "test.restore.v1" {
		t.Errorf("missing kinds = %v; want test.restore.v1", x.Missing)
	}
	var excepted mcpGet3227
	ai.call(t, "get_control", `{"anchor_id":"vpm-05"}`, &excepted)
	if excepted.Control.State.Result != "excepted" || excepted.Explanation.Recomputed != "fail" {
		t.Errorf("excepted control = %s, recomputed %s; want excepted over fail", excepted.Control.State.Result, excepted.Explanation.Recomputed)
	}
}

func TestMCPAnswers3227_Naming(t *testing.T) {
	s := seedMCP3227(t)
	ai := s.session(t, s.owner)

	for _, ref := range []string{"AC.7 (visitors)", "org-ac-7-visitors", "PES-03", s.imported.String()} {
		var one mcpGet3227
		ai.call(t, "get_control", fmt.Sprintf(`{"anchor_id":%q}`, ref), &one)
		if one.Control.ID != s.imported.String() {
			t.Errorf("get_control %q = %s; want %s", ref, one.Control.ID, s.imported)
		}
	}
	// CC6.4 is what the control is tested under, not its name.
	for ref, want := range map[string]string{"CC6.4": "control not found", "NOPE-1": "control not found", "MON-10": "ambiguous control"} {
		_, err := ai.try(t, "get_control", fmt.Sprintf(`{"anchor_id":%q}`, ref))
		if err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("get_control %q: err = %v; want %q", ref, err, want)
		}
	}

	type evidenceList struct {
		Evidence []struct {
			ID      string `json:"evidence_id"`
			Kind    string `json:"evidence_kind"`
			Ref     string `json:"control_ref"`
			Control *struct {
				ID    string `json:"id"`
				Title string `json:"title"`
			} `json:"control"`
		} `json:"evidence"`
		Capped     bool   `json:"capped"`
		NextCursor string `json:"next_cursor"`
	}
	var all evidenceList
	ai.call(t, "list_evidence", `{}`, &all)
	kinds, titles := map[string]string{}, map[string]string{}
	for _, row := range all.Evidence {
		kinds[row.Kind] = ""
		if row.Control != nil {
			kinds[row.Kind], titles[row.Kind] = row.Control.ID, row.Control.Title
		}
	}
	for kind, want := range map[string]string{
		"test.disk.v1":       s.queryFail.String(),
		"test.byuuid.v1":     s.imported.String(),
		"test.byslug.v1":     "",
		routed.Kinds()[0]:    "",
		"test.oldversion.v1": s.superseded.String(),
	} {
		got, listed := kinds[kind]
		if !listed || got != want {
			t.Errorf("%s: control %q (listed %v); want %q", kind, got, listed, want)
		}
	}
	if titles["test.oldversion.v1"] != "Visitor log, first version" {
		t.Errorf("superseded control title = %q", titles["test.oldversion.v1"])
	}
	if _, ok := kinds["test.review.v1"]; ok {
		t.Errorf("a 200-day-old record is in the default 30-day window")
	}
	// The per-control list agrees with what the evaluator counts.
	var own evidenceList
	ai.call(t, "list_evidence", fmt.Sprintf(`{"control_id":%q}`, s.imported), &own)
	var counted mcpGet3227
	ai.call(t, "get_control", fmt.Sprintf(`{"anchor_id":%q}`, s.imported), &counted)
	if len(own.Evidence) != counted.Explanation.RecordTotal {
		t.Errorf("list_evidence %d rows, evaluator counts %d", len(own.Evidence), counted.Explanation.RecordTotal)
	}
	for _, row := range own.Evidence {
		if row.Control == nil || row.Control.ID != s.imported.String() {
			t.Errorf("per-control row %s control = %+v", row.ID, row.Control)
		}
	}
	var old evidenceList
	ai.call(t, "list_evidence", fmt.Sprintf(`{"control_id":%q,"since":"2000-01-01T00:00:00Z"}`, s.stale), &old)
	if len(old.Evidence) != 1 || old.Evidence[0].Control == nil || old.Evidence[0].Control.ID != s.stale.String() {
		t.Errorf("stale control's evidence with since = %+v", old.Evidence)
	}

	var page, next evidenceList
	ai.call(t, "list_evidence", `{"limit":5}`, &page)
	if !page.Capped || page.NextCursor == "" || len(page.Evidence) != 5 {
		t.Fatalf("limit 5: capped=%v cursor=%q rows=%d", page.Capped, page.NextCursor, len(page.Evidence))
	}
	ai.call(t, "list_evidence", fmt.Sprintf(`{"limit":5,"cursor":%q}`, page.NextCursor), &next)
	if len(next.Evidence) != 5 || next.Evidence[0].ID == page.Evidence[0].ID {
		t.Errorf("cursor did not advance")
	}
	var few mcpList3227
	ai.call(t, "list_controls", `{"limit":10}`, &few)
	if !few.Capped || few.Total < 60 || len(few.Controls) != 10 {
		t.Errorf("limit 10: capped=%v total=%d rows=%d", few.Capped, few.Total, len(few.Controls))
	}
}

const runawayRego3227 = `package evidence.query

default result := "pass"

result := "fail" if {
	count(input.records) > 0
	some a in numbers.range(1, 100000)
	some b in numbers.range(1, 100000)
	a + b < 0
}
`

const slowRego3227 = `package evidence.query

result := "pass" if {
	count([1 | some a in numbers.range(1, 500); some b in numbers.range(1, 500); a == b]) == 500
}
`

// POST /evaluate shares the evaluator's Rego limit: slow but valid passes.
func TestMCPAnswers3227_SlowRegoStillEvaluatesByPOST(t *testing.T) {
	s := seedMCP3227(t)
	req, err := http.NewRequestWithContext(context.Background(), http.MethodPost,
		s.url+"/v1/controls/"+s.slow.String()+"/evaluate", nil)
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Authorization", "Bearer "+s.other) // the admin
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = res.Body.Close() }()
	body, err := io.ReadAll(res.Body)
	if err != nil {
		t.Fatal(err)
	}
	if res.StatusCode != http.StatusOK || !strings.Contains(string(body), `"result":"pass"`) {
		t.Fatalf("evaluate = %d %s; want 200 pass", res.StatusCode, body)
	}
}

// A query that cannot run still leaves "why?" answered, without its error
// text, which can quote a payload.
func TestMCPAnswers3227_BrokenQuery(t *testing.T) {
	s := seedMCP3227(t)
	ai := s.session(t, s.owner)

	for id, language := range map[uuid.UUID]string{s.badSyntax: "sql", s.badRuntime: "sql", s.runaway: "rego"} {
		var one struct {
			Control     mcpControl3227 `json:"control"`
			Explanation struct {
				Unevaluable bool   `json:"unevaluable"`
				Recomputed  string `json:"recomputed_result"`
				Queries     []struct {
					Kind     string `json:"evidence_kind"`
					Language string `json:"language"`
					Result   string `json:"result"`
				} `json:"queries"`
				RecordTotal int `json:"record_total"`
			} `json:"explanation"`
		}
		ai.call(t, "get_control", fmt.Sprintf(`{"anchor_id":%q}`, id), &one)
		x := one.Explanation
		if !x.Unevaluable || x.Recomputed != "" || x.RecordTotal != 1 || len(x.Queries) != 1 ||
			x.Queries[0].Result != "error" || x.Queries[0].Language != language || x.Queries[0].Kind != "test.broken.v1" {
			t.Errorf("%s explanation = %+v; want one unevaluable query over 1 record", id, x)
		}
		if one.Control.State == nil || one.Control.State.Result != "inconclusive" {
			t.Errorf("%s lost its stored state: %+v", id, one.Control.State)
		}
	}
}

func TestMCPAnswers3227_RolesAndTenants(t *testing.T) {
	s := seedMCP3227(t)

	// The needs-attention tool is the API's answer for the same caller.
	var viaTool struct {
		For    string            `json:"for"`
		Items  []json.RawMessage `json:"items"`
		Total  int               `json:"total"`
		Capped bool              `json:"capped"`
	}
	ai := s.session(t, s.other)
	ai.call(t, "list_needs_attention", `{"for":"all"}`, &viaTool)
	viaAPI := s.mustList(t, s.other, "?for=all&limit=100")
	if viaTool.Total != viaAPI.Total || len(viaTool.Items) != len(viaAPI.Items) || viaTool.Total == 0 {
		t.Errorf("tool total=%d items=%d; API total=%d items=%d", viaTool.Total, len(viaTool.Items), viaAPI.Total, len(viaAPI.Items))
	}
	ai.call(t, "list_needs_attention", `{"for":"all","limit":1}`, &viaTool)
	if !viaTool.Capped || len(viaTool.Items) != 1 {
		t.Errorf("limit 1: capped=%v items=%d", viaTool.Capped, len(viaTool.Items))
	}

	for _, role := range []string{"viewer", "auditor"} {
		c := testjwt.OwnerFor(uuid.MustParse(s.fx.A.ID), []string{role})
		c.Subject = "user:" + s.fx.A.Other.String()
		// The live role decides, so grant exactly this one.
		if _, err := s.migrate.Exec(context.Background(), `UPDATE user_roles SET role = $1 WHERE tenant_id = $2 AND user_id = $3`,
			role, s.fx.A.ID, s.fx.A.Other.String()); err != nil {
			t.Fatalf("set role: %v", err)
		}
		limited := s.session(t, s.srv.IssueTestJWT(t, c))
		if _, err := limited.try(t, "list_needs_attention", `{"for":"all"}`); err == nil || !strings.Contains(err.Error(), "403") {
			t.Errorf("%s for=all: err = %v; want 403", role, err)
		}
		var one mcpGet3227
		limited.call(t, "get_control", `{"anchor_id":"CRY-01"}`, &one)
		if x := one.Explanation; !x.RecordsWithheld || len(x.Records) != 0 || len(x.Queries) != 1 {
			t.Errorf("%s explanation = %+v; want queries with records withheld", role, x)
		}
		if _, err := limited.try(t, "list_evidence", `{}`); err == nil || !strings.Contains(err.Error(), "403") {
			t.Errorf("%s list_evidence: err = %v; want 403", role, err)
		}
	}

	// Tenant B sees none of tenant A's controls or evidence.
	b := s.session(t, s.otherB)
	for _, ref := range []string{"CRY-01", "AC.7 (visitors)", s.queryFail.String()} {
		if _, err := b.try(t, "get_control", fmt.Sprintf(`{"anchor_id":%q}`, ref)); err == nil || !strings.Contains(err.Error(), "control not found") {
			t.Errorf("tenant B get_control %q: err = %v", ref, err)
		}
	}
	for _, tool := range []string{"list_controls", "list_evidence", "list_needs_attention"} {
		raw, err := b.try(t, tool, `{}`)
		if err != nil {
			t.Fatalf("tenant B %s: %v", tool, err)
		}
		if strings.Contains(raw, s.queryFail.String()) || strings.Contains(raw, "Disks are encrypted") {
			t.Errorf("tenant B %s shows tenant A: %s", tool, raw)
		}
	}
}
