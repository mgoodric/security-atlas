package tools_test

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/mgoodric/security-atlas/internal/mcp"
	"github.com/mgoodric/security-atlas/internal/mcp/tools"
)

// newTestClient spins up an httptest.Server with the given handler and
// returns a wired *mcp.Client + the server (caller closes).
func newTestClient(t *testing.T, h http.HandlerFunc) (*mcp.Client, *httptest.Server) {
	t.Helper()
	srv := httptest.NewServer(h)
	c, err := mcp.NewClient(srv.URL, "test-bearer", "v0.0.0-test")
	if err != nil {
		srv.Close()
		t.Fatalf("NewClient: %v", err)
	}
	return c, srv
}

// ===== list_controls =====

// TestListControls_HappyPath verifies AC-6: the tool dispatches to
// /v1/controls and returns the canonical row shape with limit/capped
// metadata.
func TestListControls_HappyPath(t *testing.T) {
	t.Parallel()

	client, srv := newTestClient(t, func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v1/controls" {
			t.Errorf("path = %q, want /v1/controls", r.URL.Path)
		}
		_, _ = fmt.Fprint(w, `{"controls":[{"id":"00000000-0000-0000-0000-000000000001","title":"T","control_family":"IAC","scf_id":"IAC-37","lifecycle_state":"active","bundle_id":"b1"}],"count":1}`)
	})
	defer srv.Close()

	tool := tools.NewListControls(client)
	out, err := tool.Handle(context.Background(), json.RawMessage(`{}`))
	if err != nil {
		t.Fatalf("Handle: %v", err)
	}
	m := out.(map[string]any)
	if m["count"].(int) != 1 {
		t.Errorf("count = %v, want 1", m["count"])
	}
	if m["limit"].(int) != tools.DefaultLimit {
		t.Errorf("limit = %v, want %d", m["limit"], tools.DefaultLimit)
	}
}

// TestListControls_RejectsUnknownArgs verifies AC-12 — DisallowUnknownFields
// rejects typos rather than silently ignoring (P0-A3).
func TestListControls_RejectsUnknownArgs(t *testing.T) {
	t.Parallel()

	client, srv := newTestClient(t, func(w http.ResponseWriter, r *http.Request) {
		t.Errorf("HTTP should not be hit: %s", r.URL.Path)
	})
	defer srv.Close()

	tool := tools.NewListControls(client)
	_, err := tool.Handle(context.Background(), json.RawMessage(`{"framework_ide":"x"}`))
	if err == nil || !strings.Contains(err.Error(), "invalid arguments") {
		t.Errorf("expected invalid-arguments error, got: %v", err)
	}
}

// TestListControls_LimitOverCap verifies P0-A9: a limit > 500 errors
// rather than silently truncating.
func TestListControls_LimitOverCap(t *testing.T) {
	t.Parallel()

	client, srv := newTestClient(t, func(w http.ResponseWriter, r *http.Request) {
		t.Errorf("HTTP should not be hit on cap rejection")
	})
	defer srv.Close()

	tool := tools.NewListControls(client)
	_, err := tool.Handle(context.Background(), json.RawMessage(`{"limit":501}`))
	if err == nil || !strings.Contains(err.Error(), "exceeds max 500") {
		t.Errorf("expected cap-exceeded error, got: %v", err)
	}
}

// TestListControls_UnsupportedFiltersRejected verifies framework_id /
// scope filter rejection (the platform endpoint doesn't accept them
// yet). P0-A3 — don't relax validators.
func TestListControls_UnsupportedFiltersRejected(t *testing.T) {
	t.Parallel()

	client, srv := newTestClient(t, func(w http.ResponseWriter, r *http.Request) {
		t.Errorf("HTTP should not be hit on rejected filter")
	})
	defer srv.Close()

	tool := tools.NewListControls(client)
	for _, body := range []string{
		`{"framework_id":"soc2"}`,
		`{"scope":"prod"}`,
	} {
		_, err := tool.Handle(context.Background(), json.RawMessage(body))
		if err == nil || !strings.Contains(err.Error(), "not yet supported") {
			t.Errorf("body %s: expected not-yet-supported error, got: %v", body, err)
		}
	}
}

// ===== get_control =====

func TestGetControl_RequiresID(t *testing.T) {
	t.Parallel()

	client, srv := newTestClient(t, func(http.ResponseWriter, *http.Request) {})
	defer srv.Close()

	tool := tools.NewGetControl(client)
	_, err := tool.Handle(context.Background(), json.RawMessage(`{}`))
	if err == nil || !strings.Contains(err.Error(), "required") {
		t.Errorf("expected required error, got: %v", err)
	}
}

// #3227: get_control names one of the tenant's own controls, by any of
// its identifiers, and reads its state with the explanation.
func TestGetControl_ResolvesRefThenExplains(t *testing.T) {
	t.Parallel()

	wantID := "00000000-0000-0000-0000-000000000001"
	client, srv := newTestClient(t, func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/v1/controls":
			if got := r.URL.Query().Get("ref"); got != "IAC-37" {
				t.Errorf("ref = %q, want IAC-37", got)
			}
			_, _ = fmt.Fprintf(w, `{"controls":[{"id":%q,"title":"T","state":{"result":"fail"}}],"total":1}`, wantID)
		case "/v1/controls/" + wantID + "/state":
			if got := r.URL.Query().Get("include"); got != "explanation" {
				t.Errorf("include = %q, want explanation", got)
			}
			_, _ = fmt.Fprint(w, `{"states":[{"result":"fail"}],"explanation":{"recomputed_result":"fail"}}`)
		default:
			t.Errorf("unexpected path %q", r.URL.Path)
		}
	})
	defer srv.Close()

	out, err := tools.NewGetControl(client).Handle(context.Background(), json.RawMessage(`{"anchor_id":" IAC-37 "}`))
	if err != nil {
		t.Fatalf("Handle: %v", err)
	}
	m := out.(map[string]any)
	for _, key := range []string{"control", "states", "explanation"} {
		if _, ok := m[key]; !ok {
			t.Errorf("missing %s in %+v", key, m)
		}
	}
}

func TestGetControl_UnknownAndAmbiguous(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct{ name, body, want string }{
		{"unknown", `{"controls":[],"total":0}`, "control not found"},
		{"ambiguous", `{"controls":[{"id":"a","bundle_id":"b-a","title":"A"},{"id":"b","bundle_id":"b-b","title":"B"}],"total":2}`, "ambiguous control"},
	} {
		client, srv := newTestClient(t, func(w http.ResponseWriter, _ *http.Request) { _, _ = fmt.Fprint(w, tc.body) })
		_, err := tools.NewGetControl(client).Handle(context.Background(), json.RawMessage(`{"anchor_id":"IAC-37"}`))
		srv.Close()
		if err == nil || !strings.Contains(err.Error(), tc.want) {
			t.Errorf("%s: err = %v, want %q", tc.name, err, tc.want)
		}
	}
}

func TestListControls_ForwardsFiltersAndReportsCapped(t *testing.T) {
	t.Parallel()

	client, srv := newTestClient(t, func(w http.ResponseWriter, r *http.Request) {
		q := r.URL.Query()
		for k, want := range map[string]string{"include": "state", "result": "fail", "freshness": "stale", "limit": "1", "offset": "2"} {
			if got := q.Get(k); got != want {
				t.Errorf("%s = %q, want %q", k, got, want)
			}
		}
		_, _ = fmt.Fprint(w, `{"controls":[{"id":"a"}],"total":5}`)
	})
	defer srv.Close()

	out, err := tools.NewListControls(client).Handle(context.Background(), json.RawMessage(`{"state":"fail","freshness":"stale","limit":1,"offset":2}`))
	if err != nil {
		t.Fatalf("Handle: %v", err)
	}
	m := out.(map[string]any)
	if m["total"].(int) != 5 || m["capped"] != true {
		t.Errorf("total/capped = %v/%v, want 5/true", m["total"], m["capped"])
	}
}

// ===== list_needs_attention =====

func TestListNeedsAttention_ForwardsAndReportsCapped(t *testing.T) {
	t.Parallel()

	client, srv := newTestClient(t, func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v1/needs-attention" {
			t.Errorf("path = %q", r.URL.Path)
		}
		q := r.URL.Query()
		if q.Get("for") != "all" || q.Get("type") != "control" || q.Get("limit") != "100" {
			t.Errorf("query = %v", q)
		}
		_, _ = fmt.Fprint(w, `{"for":"all","items":[{"band":"failing"}],"total":3}`)
	})
	defer srv.Close()

	tool := tools.NewListNeedsAttention(client)
	out, err := tool.Handle(context.Background(), json.RawMessage(`{"for":"all","type":"control"}`))
	if err != nil {
		t.Fatalf("Handle: %v", err)
	}
	if m := out.(map[string]any); m["capped"] != true || m["count"].(int) != 1 {
		t.Errorf("out = %+v", m)
	}
	if _, err := tool.Handle(context.Background(), json.RawMessage(`{"limit":101}`)); err == nil || !strings.Contains(err.Error(), "exceeds max 100") {
		t.Errorf("err = %v, want exceeds max 100", err)
	}
}

// ===== list_evidence naming (#3227) =====

func TestListEvidence_NamesControlsAndReportsCapped(t *testing.T) {
	t.Parallel()

	client, srv := newTestClient(t, func(w http.ResponseWriter, r *http.Request) {
		if got := r.URL.Query().Get("limit"); got != "200" {
			t.Errorf("limit = %q, want the API maximum 200", got)
		}
		if got := r.URL.Query().Get("since"); got != "2025-01-01T00:00:00Z" {
			t.Errorf("since = %q", got)
		}
		_, _ = fmt.Fprint(w, `{"evidence":[{"evidence_id":"e1","control_id":"c1","control":{"id":"c1","title":"One"},"payload":{"secret":"SENTINEL"}},{"evidence_id":"e2","control_ref":"b2","control":null}],"next_cursor":"more"}`)
	})
	defer srv.Close()

	out, err := tools.NewListEvidence(client).Handle(context.Background(), json.RawMessage(`{"limit":500,"since":"2025-01-01T00:00:00Z"}`))
	if err != nil {
		t.Fatalf("Handle: %v", err)
	}
	raw, err := json.Marshal(out)
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{`"title":"One"`, `"control":null`, `"capped":true`} {
		if !strings.Contains(string(raw), want) {
			t.Errorf("output lacks %s: %s", want, raw)
		}
	}
	if strings.Contains(string(raw), "SENTINEL") {
		t.Errorf("payload leaked: %s", raw)
	}
}

// ===== list_risks =====

func TestListRisks_ForwardsStatusFilter(t *testing.T) {
	t.Parallel()

	client, srv := newTestClient(t, func(w http.ResponseWriter, r *http.Request) {
		if got := r.URL.Query().Get("treatment"); got != "accept" {
			t.Errorf("treatment query = %q, want accept", got)
		}
		_, _ = fmt.Fprint(w, `{"risks":[],"count":0}`)
	})
	defer srv.Close()

	tool := tools.NewListRisks(client)
	_, err := tool.Handle(context.Background(), json.RawMessage(`{"status":"accept"}`))
	if err != nil {
		t.Fatalf("Handle: %v", err)
	}
}

// #2482: the platform pages the register, so list_risks asks for its limit
// and reports capped from the filtered total, not from the rows it got.
func TestListRisks_CappedFollowsPlatformTotal(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		name, body string
		capped     bool
	}{
		{"whole", `{"risks":[{"id":"r1"},{"id":"r2"}],"count":2,"total":2}`, false},
		{"more on the platform", `{"risks":[{"id":"r1"},{"id":"r2"}],"count":2,"total":900}`, true},
		{"no total, rows over limit", `{"risks":[{"id":"r1"},{"id":"r2"},{"id":"r3"}],"count":3}`, true},
	} {
		client, srv := newTestClient(t, func(w http.ResponseWriter, r *http.Request) {
			if got := r.URL.Query().Get("limit"); got != "2" {
				t.Errorf("%s: limit query = %q, want 2", tc.name, got)
			}
			_, _ = fmt.Fprint(w, tc.body)
		})
		got, err := tools.NewListRisks(client).Handle(context.Background(), json.RawMessage(`{"limit":2}`))
		srv.Close()
		if err != nil {
			t.Fatalf("%s: Handle: %v", tc.name, err)
		}
		if c := got.(map[string]any)["capped"].(bool); c != tc.capped {
			t.Errorf("%s: capped = %v, want %v", tc.name, c, tc.capped)
		}
	}
}

// #2217: list_risks leaves roll-ups to the platform default and forwards
// include_rollups only when asked; an included roll-up keeps its child_count.
func TestListRisks_ForwardsIncludeRollUps(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		args, want string
	}{
		{`{}`, ""},
		{`{"include_rollups":false}`, ""},
		{`{"include_rollups":true}`, "true"},
	} {
		client, srv := newTestClient(t, func(w http.ResponseWriter, r *http.Request) {
			if got := r.URL.Query().Get("include_rollups"); got != tc.want {
				t.Errorf("include_rollups = %q, want %q", got, tc.want)
			}
			_, _ = fmt.Fprint(w, `{"risks":[{"id":"r1","title":"Parent","child_count":2}],"count":1}`)
		})
		got, err := tools.NewListRisks(client).Handle(context.Background(), json.RawMessage(tc.args))
		srv.Close()
		if err != nil {
			t.Fatalf("Handle(%s): %v", tc.args, err)
		}
		b, _ := json.Marshal(got)
		if !strings.Contains(string(b), `"child_count":2`) {
			t.Errorf("Handle(%s) dropped child_count: %s", tc.args, b)
		}
	}
}

// #1815: list_risk_categories reads GET /v1/risks/categories and forwards
// include_archived only when asked.
func TestListRiskCategories_ForwardsIncludeArchived(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		args, want string
	}{
		{`{}`, ""},
		{`{"include_archived":true}`, "true"},
	} {
		client, srv := newTestClient(t, func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Path != "/v1/risks/categories" {
				t.Errorf("path = %q, want /v1/risks/categories", r.URL.Path)
			}
			if got := r.URL.Query().Get("include_archived"); got != tc.want {
				t.Errorf("include_archived = %q, want %q", got, tc.want)
			}
			_, _ = fmt.Fprint(w, `{"categories":[{"id":"c1","slug":"operational","name":"Operational","is_default":true,"risk_count":3}],"count":1}`)
		})
		got, err := tools.NewListRiskCategories(client).Handle(context.Background(), json.RawMessage(tc.args))
		srv.Close()
		if err != nil {
			t.Fatalf("Handle(%s): %v", tc.args, err)
		}
		raw, _ := json.Marshal(got)
		if !strings.Contains(string(raw), `"slug":"operational"`) || !strings.Contains(string(raw), `"count":1`) {
			t.Errorf("Handle(%s) = %s, want the operational category", tc.args, raw)
		}
	}
}

// #1815: the schemas suggest no category the platform would refuse; the
// old example values "technical" and "legal" were never valid.
func TestRiskToolSchemas_NoInvalidCategoryExamples(t *testing.T) {
	t.Parallel()

	client, _ := mcp.NewClient("http://localhost:8080", "test-bearer", "v0.0.0-test")
	for _, tool := range tools.AllWithWrites(client) {
		def := tool.Definition()
		for _, bad := range []string{"technical", "legal"} {
			if strings.Contains(string(def.InputSchema), bad) || strings.Contains(def.Description, bad) {
				t.Errorf("%s schema mentions invalid category example %q", def.Name, bad)
			}
		}
	}
}

func TestGetRisk_ParsesUUID(t *testing.T) {
	t.Parallel()

	client, srv := newTestClient(t, func(http.ResponseWriter, *http.Request) {
		t.Errorf("HTTP should not be hit on bad UUID")
	})
	defer srv.Close()

	tool := tools.NewGetRisk(client)
	_, err := tool.Handle(context.Background(), json.RawMessage(`{"risk_id":"not-a-uuid"}`))
	if err == nil || !strings.Contains(err.Error(), "must be a UUID") {
		t.Errorf("expected UUID error, got: %v", err)
	}
}

// ===== list_evidence =====

// TestListEvidence_NoPayloadJSON_DefenseInDepth verifies P0-A5 at the
// strict level: even when the platform response includes a payload-like
// field with a different name, the typed evidenceRow struct drops it
// on unmarshal.
func TestListEvidence_NoPayloadJSON_DefenseInDepth(t *testing.T) {
	t.Parallel()

	// Inject a `payload_json` field into the platform response; the
	// typed struct must drop it.
	client, srv := newTestClient(t, func(w http.ResponseWriter, r *http.Request) {
		_, _ = fmt.Fprint(w, `{
			"control_id":"",
			"evidence":[{
				"evidence_id":"e1",
				"evidence_kind":"k",
				"observed_at":"2026-05-19T00:00:00Z",
				"source":{},
				"content_hash":"h",
				"scope_cell":null,
				"result":"pass",
				"payload_json":"THIS-SHOULD-NEVER-LEAK"
			}],
			"count":1
		}`)
	})
	defer srv.Close()

	tool := tools.NewListEvidence(client)
	out, err := tool.Handle(context.Background(), json.RawMessage(`{}`))
	if err != nil {
		t.Fatalf("Handle: %v", err)
	}
	// Marshal the tool output and assert payload_json is absent.
	body, _ := json.Marshal(out)
	if strings.Contains(string(body), "THIS-SHOULD-NEVER-LEAK") {
		t.Fatalf("P0-A5 violation: payload_json leaked into tool response: %s", string(body))
	}
	if strings.Contains(string(body), "payload_json") {
		t.Fatalf("P0-A5 violation: payload_json field appeared in tool response: %s", string(body))
	}
}

func TestListEvidence_ResultEnumValidation(t *testing.T) {
	t.Parallel()

	client, srv := newTestClient(t, func(http.ResponseWriter, *http.Request) {
		t.Errorf("HTTP should not be hit on bad enum")
	})
	defer srv.Close()

	tool := tools.NewListEvidence(client)
	_, err := tool.Handle(context.Background(), json.RawMessage(`{"result":"unknown"}`))
	if err == nil || !strings.Contains(err.Error(), "must be one of") {
		t.Errorf("expected enum error, got: %v", err)
	}
}

func TestListEvidence_ControlIDMustBeUUID(t *testing.T) {
	t.Parallel()

	client, srv := newTestClient(t, func(http.ResponseWriter, *http.Request) {
		t.Errorf("HTTP should not be hit on bad UUID")
	})
	defer srv.Close()

	tool := tools.NewListEvidence(client)
	_, err := tool.Handle(context.Background(), json.RawMessage(`{"control_id":"not-uuid"}`))
	if err == nil || !strings.Contains(err.Error(), "must be a UUID") {
		t.Errorf("expected UUID error, got: %v", err)
	}
}

// ===== list_audit_periods =====

func TestListAuditPeriods_FilterStatusClientSide(t *testing.T) {
	t.Parallel()

	client, srv := newTestClient(t, func(w http.ResponseWriter, r *http.Request) {
		_, _ = fmt.Fprint(w, `{
			"audit_periods":[
				{"id":"a1","name":"Open","status":"open","period_start":"2026-01-01T00:00:00Z","period_end":"2026-03-31T00:00:00Z","framework_version_id":"fv1","created_by":"u","created_at":"2026-01-01T00:00:00Z","updated_at":"2026-01-01T00:00:00Z"},
				{"id":"a2","name":"Frozen","status":"frozen","period_start":"2026-01-01T00:00:00Z","period_end":"2026-03-31T00:00:00Z","framework_version_id":"fv1","created_by":"u","created_at":"2026-01-01T00:00:00Z","updated_at":"2026-01-01T00:00:00Z"}
			],
			"count":2
		}`)
	})
	defer srv.Close()

	tool := tools.NewListAuditPeriods(client)
	out, err := tool.Handle(context.Background(), json.RawMessage(`{"status":"frozen"}`))
	if err != nil {
		t.Fatalf("Handle: %v", err)
	}
	m := out.(map[string]any)
	if m["count"].(int) != 1 {
		t.Errorf("count = %v, want 1 (status filter)", m["count"])
	}
}

func TestListAuditPeriods_StatusEnumValidation(t *testing.T) {
	t.Parallel()

	client, srv := newTestClient(t, func(http.ResponseWriter, *http.Request) {
		t.Errorf("HTTP should not be hit on bad enum")
	})
	defer srv.Close()

	tool := tools.NewListAuditPeriods(client)
	_, err := tool.Handle(context.Background(), json.RawMessage(`{"status":"in-flight"}`))
	if err == nil || !strings.Contains(err.Error(), "must be one of") {
		t.Errorf("expected enum error, got: %v", err)
	}
}

// ===== All() wires correctly =====

func TestAll_WiresReadTools(t *testing.T) {
	t.Parallel()

	client, _ := mcp.NewClient("http://localhost:8080", "test-bearer", "v0.0.0-test")
	all := tools.All(client)
	if len(all) != 13 {
		t.Fatalf("All() = %d tools, want 13 read tools (slice 172 P0-A10 + widened surface + #1815 + #3227)", len(all))
	}
	// Read tools are the first thirteen entries of CanonicalToolOrder.
	for i, want := range mcp.CanonicalToolOrder[:13] {
		if got := all[i].Definition().Name; got != want {
			t.Errorf("all[%d] = %q, want %q (CanonicalToolOrder)", i, got, want)
		}
	}
}

// TestAllWithWrites_WiresAllTools — the full surface is 22 tools
// (13 reads + 9 writes). Order is fixed by mcp.CanonicalToolOrder.
func TestAllWithWrites_WiresAllTools(t *testing.T) {
	t.Parallel()

	client, _ := mcp.NewClient("http://localhost:8080", "test-bearer", "v0.0.0-test")
	all := tools.AllWithWrites(client)
	if len(all) != 22 {
		t.Fatalf("AllWithWrites() = %d tools, want 22 (13 reads + 9 writes)", len(all))
	}
	for i, want := range mcp.CanonicalToolOrder {
		if got := all[i].Definition().Name; got != want {
			t.Errorf("all[%d] = %q, want %q (CanonicalToolOrder)", i, got, want)
		}
	}
}

// ===== slice 173 write tools =====

// TestCreateRiskTool_DispatchesToWriteProposals — the write tool POSTs to
// /v1/mcp/write-proposals with tool_name=create_risk.
func TestCreateRiskTool_DispatchesToWriteProposals(t *testing.T) {
	t.Parallel()

	gotPath := ""
	gotBody := []byte{}
	client, srv := newTestClient(t, func(w http.ResponseWriter, r *http.Request) {
		gotPath = r.URL.Path
		gotBody, _ = readAll(r)
		_, _ = fmt.Fprint(w, `{"proposal":{"id":"p1","state":"ai_proposed","tool_name":"create_risk"}}`)
	})
	defer srv.Close()

	tool := tools.NewCreateRisk(client)
	out, err := tool.Handle(context.Background(),
		json.RawMessage(`{"title":"Test","category":"operational"}`))
	if err != nil {
		t.Fatalf("Handle: %v", err)
	}
	if gotPath != "/v1/mcp/write-proposals" {
		t.Errorf("path = %q, want /v1/mcp/write-proposals", gotPath)
	}
	if !strings.Contains(string(gotBody), `"tool_name":"create_risk"`) {
		t.Errorf("body missing tool_name=create_risk: %s", gotBody)
	}
	if !strings.Contains(string(gotBody), `"ai_model_name"`) {
		t.Errorf("body missing ai_model_name: %s", gotBody)
	}
	p := out.(map[string]any)
	if p["state"] != "ai_proposed" {
		t.Errorf("proposal state = %v, want ai_proposed", p["state"])
	}
}

// TestWriteTools_UseWriteUserAgent — slice 173 anti-criterion: write
// tools carry ai_assisted=write in the User-Agent, distinct from reads.
func TestWriteTools_UseWriteUserAgent(t *testing.T) {
	t.Parallel()

	gotUA := ""
	client, srv := newTestClient(t, func(w http.ResponseWriter, r *http.Request) {
		gotUA = r.Header.Get("User-Agent")
		_, _ = fmt.Fprint(w, `{"proposal":{"id":"p1","state":"ai_proposed"}}`)
	})
	defer srv.Close()

	tool := tools.NewCreateRisk(client)
	_, err := tool.Handle(context.Background(),
		json.RawMessage(`{"title":"T","category":"c"}`))
	if err != nil {
		t.Fatalf("Handle: %v", err)
	}
	if !strings.Contains(gotUA, "ai_assisted=write") {
		t.Errorf("User-Agent missing ai_assisted=write: %q", gotUA)
	}
	if strings.Contains(gotUA, "ai_assisted=read-only") {
		t.Errorf("User-Agent must not include read-only for write tools: %q", gotUA)
	}
}

// TestConfirmWriteTool_PathParam — confirm_write builds the
// /v1/mcp/write-proposals/{id}/confirm path correctly.
func TestConfirmWriteTool_PathParam(t *testing.T) {
	t.Parallel()

	id := "550e8400-e29b-41d4-a716-446655440000"
	gotPath := ""
	client, srv := newTestClient(t, func(w http.ResponseWriter, r *http.Request) {
		gotPath = r.URL.Path
		_, _ = fmt.Fprint(w, `{"proposal":{"id":"`+id+`","state":"applied"}}`)
	})
	defer srv.Close()

	tool := tools.NewConfirmWrite(client)
	out, err := tool.Handle(context.Background(),
		json.RawMessage(`{"proposal_id":"`+id+`"}`))
	if err != nil {
		t.Fatalf("Handle: %v", err)
	}
	wantPath := "/v1/mcp/write-proposals/" + id + "/confirm"
	if gotPath != wantPath {
		t.Errorf("path = %q, want %q", gotPath, wantPath)
	}
	p := out.(map[string]any)
	if p["state"] != "applied" {
		t.Errorf("state = %v, want applied", p["state"])
	}
}

// TestConfirmWriteTool_RequiresUUID — defense-in-depth: a non-UUID
// proposal_id is rejected before round-tripping.
func TestConfirmWriteTool_RequiresUUID(t *testing.T) {
	t.Parallel()

	client, srv := newTestClient(t, func(http.ResponseWriter, *http.Request) {
		t.Errorf("HTTP should not be hit on bad UUID")
	})
	defer srv.Close()

	tool := tools.NewConfirmWrite(client)
	_, err := tool.Handle(context.Background(), json.RawMessage(`{"proposal_id":"not-uuid"}`))
	if err == nil || !strings.Contains(err.Error(), "must be a UUID") {
		t.Errorf("expected UUID error, got: %v", err)
	}
}

// TestPushEvidenceTool_RequiresFields — the input schema declares
// control_id+kind+result required; an empty arg list errors.
func TestPushEvidenceTool_RequiresFields(t *testing.T) {
	t.Parallel()

	client, srv := newTestClient(t, func(http.ResponseWriter, *http.Request) {
		t.Errorf("HTTP should not be hit on empty input")
	})
	defer srv.Close()

	tool := tools.NewPushEvidence(client)
	_, err := tool.Handle(context.Background(), json.RawMessage(``))
	if err == nil || !strings.Contains(err.Error(), "requires arguments") {
		t.Errorf("expected requires-arguments error, got: %v", err)
	}
}

// readAll is a tiny helper so the import set stays small.
func readAll(r *http.Request) ([]byte, error) {
	buf := make([]byte, r.ContentLength)
	if r.ContentLength <= 0 {
		return nil, nil
	}
	_, err := r.Body.Read(buf)
	return buf, err
}

// #3228: list_my_proposals asks only for the caller's own, and
// withdraw_proposal POSTs to the withdraw route.
func TestOwnProposalTools_Dispatch(t *testing.T) {
	t.Parallel()
	var got []string
	client, srv := newTestClient(t, func(w http.ResponseWriter, r *http.Request) {
		got = append(got, r.Method+" "+r.URL.RequestURI())
		_, _ = fmt.Fprint(w, `{"proposals":[],"proposal":{}}`)
	})
	defer srv.Close()
	id := "11111111-1111-1111-1111-111111111111"
	if _, err := tools.NewListMyProposals(client).Handle(context.Background(), json.RawMessage(`{"state":"ai_proposed"}`)); err != nil {
		t.Fatalf("list: %v", err)
	}
	if _, err := tools.NewWithdrawProposal(client).Handle(context.Background(), json.RawMessage(`{"proposal_id":"`+id+`"}`)); err != nil {
		t.Fatalf("withdraw: %v", err)
	}
	if _, err := tools.NewWithdrawProposal(client).Handle(context.Background(), json.RawMessage(`{"proposal_id":"x"}`)); err == nil {
		t.Fatal("withdraw(non-UUID) = nil err")
	}
	want := []string{
		"GET /v1/mcp/write-proposals?mine=true&state=ai_proposed",
		"POST /v1/mcp/write-proposals/" + id + "/withdraw",
	}
	if len(got) != len(want) || got[0] != want[0] || got[1] != want[1] {
		t.Fatalf("requests = %v, want %v", got, want)
	}
}
