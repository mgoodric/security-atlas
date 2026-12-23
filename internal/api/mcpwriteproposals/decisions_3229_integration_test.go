//go:build integration

// #3229: what the web Approvals queue reads and writes. A tenant admin sees
// each pending proposal in plain words, with current beside proposed; a
// decision is made once and recorded; no other role decides or sees the
// records a proposal names.

package mcpwriteproposals_test

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"regexp"
	"strings"
	"sync"
	"testing"

	"github.com/google/uuid"

	"github.com/mgoodric/security-atlas/internal/api/liveroletest"
)

type review3229 struct {
	CanDecide bool `json:"can_decide"`
	Proposal  struct {
		State     string `json:"state"`
		Principal string `json:"created_by_principal"`
	} `json:"proposal"`
	Review *struct {
		Summary string `json:"summary"`
		Version string `json:"version"`
		Blocked string `json:"blocked"`
		Changes []struct {
			Field    string  `json:"field"`
			Current  *string `json:"current"`
			Proposed string  `json:"proposed"`
		} `json:"changes"`
	} `json:"review"`
}

func (f filing) mustFile(tool, input string) string {
	f.t.Helper()
	status, body := f.file(f.userJWT, tool, input)
	if status != http.StatusCreated {
		f.t.Fatalf("file %s %s: %d %s", tool, input, status, body)
	}
	var out struct {
		Proposal struct{ ID string }
	}
	if err := json.Unmarshal([]byte(body), &out); err != nil {
		f.t.Fatalf("decode: %v", err)
	}
	return out.Proposal.ID
}

func (f filing) review(bearer, id string) review3229 {
	f.t.Helper()
	resp, raw := doJSON(f.t, http.MethodGet, f.url+"/"+id, bearer, "")
	if resp.StatusCode != http.StatusOK {
		f.t.Fatalf("get %s: %d %s", id, resp.StatusCode, raw)
	}
	var out review3229
	if err := json.Unmarshal(raw, &out); err != nil {
		f.t.Fatalf("decode: %v", err)
	}
	return out
}

func (f filing) admin3229() string {
	f.t.Helper()
	return liveroletest.PersonAs(f.t, f.srv, f.tenant, uuid.New(), "admin")
}

func (f filing) decisionRows(id string) string {
	f.t.Helper()
	var out string
	if err := f.admin.QueryRow(context.Background(), `
		SELECT COALESCE(string_agg(action, ',' ORDER BY action), '')
		FROM me_audit_log WHERE tenant_id = $1 AND after->>'proposal_id' = $2`,
		f.tenant, id).Scan(&out); err != nil {
		f.t.Fatalf("audit rows: %v", err)
	}
	return out
}

func TestDecisions3229_ReviewNamesWhatWouldChange(t *testing.T) {
	f := newFiling(t)
	admin := f.admin3229()
	child := seedLinkRisk(t, f.admin, f.tenant, "team")
	c, r := f.controlID.String(), f.riskID.String()
	cases := []struct {
		tool, input, summary string
		// want is "field|current|proposed"; "-" for no current value.
		want []string
	}{
		{"create_risk", `{"title":"Vendor <b>x</b>","category":"operational"}`,
			`Create the risk "Vendor <b>x</b>"`,
			[]string{"Title|-|Vendor <b>x</b>", "Treatment|-|untreated", "Category|-|\"Operational\" (operational)"}},
		{"update_risk_treatment", fmt.Sprintf(`{"risk_id":%q,"treatment":"avoid","treatment_owner":"Ops"}`, r),
			"Change the treatment of the risk", []string{"Treatment|untreated|avoid", "Owner note (free text, not linked to a user)|none|Ops"}},
		{"update_control_state", fmt.Sprintf(`{"control_id":%q,"state":"fail","rationale":"why"}`, c),
			`Record a fail override naming the control "Target"`,
			[]string{"Control's state now|-|not evaluated", "Override recorded|-|fail", "Rationale|-|why"}},
		{"push_evidence", fmt.Sprintf(`{"control_id":%q,"kind":"manual.attestation.v1","result":"pass","payload":{"attestor":"a","statement":"s"}}`, c),
			`Add manual.attestation.v1 evidence naming the control "Target"`,
			[]string{"Result|-|pass", "Payload|-|{\n  \"attestor\": \"a\",\n  \"statement\": \"s\"\n}"}},
		{"link_child_risks", fmt.Sprintf(`{"parent_risk_id":%q,"child_risk_ids":[%q]}`, r, child),
			"Link child risks under the risk", []string{"Child risks|none|"}},
	}
	for _, tc := range cases {
		got := f.review(admin, f.mustFile(tc.tool, tc.input))
		if !got.CanDecide || got.Review == nil || got.Proposal.Principal != f.user.String() {
			t.Fatalf("%s: can_decide=%v principal=%q review=%v", tc.tool, got.CanDecide, got.Proposal.Principal, got.Review)
		}
		if !strings.Contains(got.Review.Summary, tc.summary) {
			t.Errorf("%s: summary %q, want it to contain %q", tc.tool, got.Review.Summary, tc.summary)
		}
		lines := map[string]bool{}
		for _, ch := range got.Review.Changes {
			current := "-"
			if ch.Current != nil {
				current = *ch.Current
			}
			line := ch.Field + "|" + current + "|" + shortIDs.ReplaceAllString(ch.Proposed, "")
			if ch.Field == "Child risks" {
				line = ch.Field + "|" + current + "|"
			}
			lines[line] = true
		}
		for _, w := range tc.want {
			if !lines[w] {
				t.Errorf("%s: no line %q in %v", tc.tool, w, lines)
			}
		}
		// The next filing must fit under the pending cap.
		f.reject(admin, f.pendingIDs()[0], "next")
	}
}

// shortIDs is the short id beside a record's name.
var shortIDs = regexp.MustCompile(` \([0-9a-f]{8}\)`)

func (f filing) pendingIDs() []string {
	f.t.Helper()
	rows, err := f.admin.Query(context.Background(),
		`SELECT id::text FROM mcp_write_proposals WHERE tenant_id = $1 AND state = 'ai_proposed'`, f.tenant)
	if err != nil {
		f.t.Fatalf("pending: %v", err)
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			f.t.Fatalf("scan: %v", err)
		}
		out = append(out, id)
	}
	return out
}

func (f filing) confirm(bearer, id string) (int, string) {
	f.t.Helper()
	resp, raw := doJSON(f.t, http.MethodPost, f.url+"/"+id+"/confirm", bearer, "")
	return resp.StatusCode, string(raw)
}

func (f filing) reject(bearer, id, reason string) (int, string) {
	f.t.Helper()
	resp, raw := doJSON(f.t, http.MethodPost, f.url+"/"+id+"/reject", bearer, fmt.Sprintf(`{"reason":%q}`, reason))
	return resp.StatusCode, string(raw)
}

func TestDecisions3229_DecidedOnceAndRecorded(t *testing.T) {
	f := newFiling(t)
	one, two := f.admin3229(), f.admin3229()
	const risk = `{"title":"Raced","category":"operational"}`

	for name, second := range map[string]func(id string) (int, string){
		"confirm twice":      func(id string) (int, string) { return f.confirm(two, id) },
		"confirm and reject": func(id string) (int, string) { return f.reject(two, id, "no") },
	} {
		id := f.mustFile("create_risk", risk)
		var (
			wg       sync.WaitGroup
			statuses [2]int
			bodies   [2]string
		)
		wg.Add(2)
		go func() { defer wg.Done(); statuses[0], bodies[0] = f.confirm(one, id) }()
		go func() { defer wg.Done(); statuses[1], bodies[1] = second(id) }()
		wg.Wait()

		winner := 0
		if statuses[1] == http.StatusOK {
			winner = 1
		}
		loser := 1 - winner
		if statuses[winner] != http.StatusOK || statuses[loser] != http.StatusConflict ||
			!strings.Contains(bodies[loser], `"already_decided"`) {
			t.Fatalf("%s: %v %v; want one 200 and one 409 already_decided", name, statuses, bodies)
		}
		state := f.review(one, id).Proposal.State
		if !strings.Contains(bodies[loser], `"state":"`+state+`"`) {
			t.Errorf("%s: loser told %s, state is %s", name, bodies[loser], state)
		}
		want := "mcp_proposal_approve"
		if state == "rejected" {
			want = "mcp_proposal_reject"
		}
		if got := f.decisionRows(id); got != want {
			t.Errorf("%s: audit rows %q, want %q", name, got, want)
		}
	}

	// Withdrawn while someone is looking at it.
	id := f.mustFile("create_risk", risk)
	if resp, raw := doJSON(t, http.MethodPost, f.url+"/"+id+"/withdraw", f.userJWT, ""); resp.StatusCode != http.StatusOK {
		t.Fatalf("withdraw: %d %s", resp.StatusCode, raw)
	}
	status, body := f.confirm(one, id)
	if status != http.StatusConflict || !strings.Contains(body, `"state":"withdrawn"`) {
		t.Errorf("confirm a withdrawn proposal: %d %s", status, body)
	}
	if got := f.decisionRows(id); got != "mcp_proposal_withdraw" {
		t.Errorf("audit rows %q, want the withdrawal only", got)
	}
}

func TestDecisions3229_FailedApplyStaysRejectable(t *testing.T) {
	f := newFiling(t)
	admin := f.admin3229()
	id := f.mustFile("update_risk_treatment", fmt.Sprintf(`{"risk_id":%q,"treatment":"avoid"}`, f.riskID))
	if _, err := f.admin.Exec(context.Background(), `DELETE FROM risks WHERE id = $1`, f.riskID); err != nil {
		t.Fatalf("delete risk: %v", err)
	}
	if got := f.review(admin, id); got.Review == nil || !strings.Contains(got.Review.Summary, "(not found)") {
		t.Errorf("review of a proposal whose risk is gone: %+v", got.Review)
	}
	if status, body := f.confirm(admin, id); status < 400 || !strings.Contains(body, `"error"`) {
		t.Fatalf("confirm: %d %s; want a refusal with a reason", status, body)
	}
	if got := f.decisionRows(id); got != "" {
		t.Errorf("a failed apply wrote %q", got)
	}
	if status, body := f.reject(admin, id, "the risk is gone"); status != http.StatusOK {
		t.Fatalf("reject: %d %s", status, body)
	}
}

func TestDecisions3229_QueueAndDecisionsAreTheAdminsOnly(t *testing.T) {
	f := newFiling(t)
	admin := f.admin3229()
	id := f.mustFile("create_risk", `{"title":"Queued","category":"operational"}`)
	base := strings.TrimSuffix(f.url, "/v1/mcp/write-proposals")
	get := func(path, bearer string) string {
		resp, raw := doJSON(t, http.MethodGet, base+path, bearer, "")
		if resp.StatusCode != http.StatusOK {
			t.Fatalf("get %s: %d %s", path, resp.StatusCode, raw)
		}
		return string(raw)
	}
	for _, path := range []string{"/v1/approvals", "/v1/needs-attention?type=ai_proposal"} {
		if got := get(path, admin); !strings.Contains(got, id) || !strings.Contains(got, `Create the risk \"Queued\"`) {
			t.Errorf("admin %s: %s; want the proposal", path, got)
		}
		if got := get(path, f.userJWT); strings.Contains(got, id) {
			t.Errorf("grc_engineer %s lists the proposal: %s", path, got)
		}
	}
	if got := f.review(f.userJWT, id); got.CanDecide || got.Review != nil {
		t.Errorf("grc_engineer: can_decide=%v review=%v; want neither", got.CanDecide, got.Review)
	}
	for name, decide := range map[string]func() (int, string){
		"confirm": func() (int, string) { return f.confirm(f.userJWT, id) },
		"reject":  func() (int, string) { return f.reject(f.userJWT, id, "no") },
	} {
		if status, body := decide(); status != http.StatusForbidden {
			t.Errorf("grc_engineer %s: %d %s; want 403", name, status, body)
		}
	}
}
