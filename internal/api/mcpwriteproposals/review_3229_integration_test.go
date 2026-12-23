//go:build integration

// #3229 review round 1: what the review page states is what confirm
// applies, and a confirm carries the values that were on screen.

package mcpwriteproposals_test

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"
	"testing"

	"github.com/google/uuid"
)

// pend inserts a pending row as one filed before filing refused it.
func (f filing) pend(tool, input string) string {
	f.t.Helper()
	var id string
	if err := f.admin.QueryRow(context.Background(), `
		INSERT INTO mcp_write_proposals (tenant_id, tool_name, tool_input, ai_model_name, ai_model_version, created_by)
		VALUES ($1, $2, $3, 'm', 'v', 'key_old') RETURNING id::text`,
		f.tenant, tool, input).Scan(&id); err != nil {
		f.t.Fatalf("insert pending: %v", err)
	}
	return id
}

// Each of these applies something other than its exact keys say, or states
// a change the applier never stores.
func (f filing) misleadingInputs() []struct{ tool, input, names string } {
	c, r := f.controlID.String(), f.riskID.String()
	return []struct{ tool, input, names string }{
		{"update_control_state", fmt.Sprintf(`{"control_id":%q,"state":"fail","ſtate":"pass"}`, c), "ſtate"},
		{"update_risk_treatment", fmt.Sprintf(`{"risk_id":%q,"riſk_id":%q,"treatment":"avoid"}`, r, r), "riſk_id"},
		{"create_risk", `{"title":"t","category":"operational","Title":"other"}`, "Title"},
		{"create_risk", `{"title":"t","category":"operational","surprise":1}`, "surprise"},
		{"create_risk", `{"title":"t","category":"operational","inherent_score":{"likelihood":1,"impact":1,"Impact":5}}`, "Impact"},
		{"create_risk", `{"title":"t","category":"operational","justification":"j"}`, "justification"},
		{"update_risk_treatment", fmt.Sprintf(`{"risk_id":%q,"treatment":"avoid","justification":"j"}`, r), "justification"},
		{"update_risk_treatment", fmt.Sprintf(`{"risk_id":%q,"treatment":"avoid","accepted_until":"2099-01-01"}`, r), "accepted_until"},
		{"update_risk_treatment", fmt.Sprintf(`{"risk_id":%q,"treatment":"accept","acceptance_status":"approved","accepted_until":"2099-01-01","justification":"j"}`, r), "justification"},
	}
}

func TestReview3229_MisleadingInputIsRefusedAtFilingAndConfirm(t *testing.T) {
	f := newFiling(t)
	admin := f.admin3229()
	for _, tc := range f.misleadingInputs() {
		if status, body := f.file(f.userJWT, tc.tool, tc.input); status != http.StatusBadRequest || !strings.Contains(body, tc.names) {
			t.Errorf("file %s %s: %d %s; want 400 naming %q", tc.tool, tc.input, status, body, tc.names)
		}
		id := f.pend(tc.tool, tc.input)
		got := f.review(admin, id)
		if got.Review == nil || !strings.Contains(got.Review.Blocked, tc.names) ||
			strings.Contains(got.Review.Blocked, "apply ") || strings.Contains(got.Review.Blocked, "invalid mcp") {
			t.Errorf("review %s: %+v; want it blocked, naming %q", tc.input, got.Review, tc.names)
		}
		if status, body := f.confirm(admin, id); status != http.StatusBadRequest || !strings.Contains(body, tc.names) {
			t.Errorf("confirm %s: %d %s; want 400 naming %q", tc.input, status, body, tc.names)
		}
		if status, body := f.reject(admin, id, "no"); status != http.StatusOK {
			t.Errorf("reject %s: %d %s", tc.input, status, body)
		}
	}
}

// line is the change under field as "current|proposed".
func (r review3229) line(field string) string {
	if r.Review != nil {
		for _, c := range r.Review.Changes {
			if c.Field == field {
				current := "-"
				if c.Current != nil {
					current = *c.Current
				}
				return current + "|" + c.Proposed
			}
		}
	}
	return ""
}

func TestReview3229_ChildRisksAreComparedByID(t *testing.T) {
	f := newFiling(t)
	admin := f.admin3229()
	// Two risks with one title: one linked already, one to be linked.
	linked := seedLinkRisk(t, f.admin, f.tenant, "team")
	added := seedLinkRisk(t, f.admin, f.tenant, "team")
	input := func(child uuid.UUID) string {
		return fmt.Sprintf(`{"parent_risk_id":%q,"child_risk_ids":[%q]}`, f.riskID, child)
	}
	if status, body := f.confirm(admin, f.mustFile("link_child_risks", input(linked))); status != http.StatusOK {
		t.Fatalf("link: %d %s", status, body)
	}
	got := f.review(admin, f.mustFile("link_child_risks", input(added)))
	current, proposed, _ := strings.Cut(got.line("Child risks"), "|")
	if len(strings.Split(proposed, "\n")) != 2 || proposed == current {
		t.Errorf("current %q proposed %q; want the second risk of the same title listed", current, proposed)
	}
	if !strings.Contains(proposed, added.String()[:8]) {
		t.Errorf("proposed %q does not tell the two apart", proposed)
	}
}

func TestReview3229_HiddenCharactersAndQuotesAreShown(t *testing.T) {
	f := newFiling(t)
	admin := f.admin3229()
	input, err := json.Marshal(map[string]string{
		"title":       "a\"\n\"b\u202Ec\u200B",
		"description": "line one\nx\u202Ey",
		"category":    "operational",
	})
	if err != nil {
		t.Fatal(err)
	}
	got := f.review(admin, f.mustFile("create_risk", string(input)))
	if want := `Create the risk "a\"\n\"b‹U+202E›c‹U+200B›"`; got.Review.Summary != want {
		t.Errorf("summary %q, want %q", got.Review.Summary, want)
	}
	if want := "-|line one\nx‹U+202E›y"; got.line("Description") != want {
		t.Errorf("description %q, want %q", got.line("Description"), want)
	}
}

func TestReview3229_ConfirmRefusesValuesThatChangedSinceTheyWereShown(t *testing.T) {
	f := newFiling(t)
	admin := f.admin3229()
	id := f.mustFile("update_risk_treatment", fmt.Sprintf(`{"risk_id":%q,"treatment":"avoid"}`, f.riskID))
	shown := f.review(admin, id).Review.Version
	if shown == "" {
		t.Fatal("review carries no version")
	}
	if _, err := f.admin.Exec(context.Background(), `UPDATE risks SET treatment = 'transfer', instrument_reference = 'policy 1' WHERE id = $1`, f.riskID); err != nil {
		t.Fatalf("change the risk: %v", err)
	}
	confirm := func(version string) (int, string) {
		resp, raw := doJSON(t, http.MethodPost, f.url+"/"+id+"/confirm", admin, fmt.Sprintf(`{"review_version":%q}`, version))
		return resp.StatusCode, string(raw)
	}
	if status, body := confirm(shown); status != http.StatusConflict || !strings.Contains(body, `"review_changed"`) {
		t.Fatalf("confirm the old values: %d %s; want 409 review_changed", status, body)
	}
	if status, body := confirm(f.review(admin, id).Review.Version); status != http.StatusOK {
		t.Fatalf("confirm what is shown now: %d %s", status, body)
	}
}

func TestReview3229_FailedApplyHasAPlainMessage(t *testing.T) {
	f := newFiling(t)
	admin := f.admin3229()
	id := f.pend("update_risk_treatment", fmt.Sprintf(`{"risk_id":%q,"treatment":"mitigate"}`, f.riskID))
	status, body := f.confirm(admin, id)
	var out struct{ Code, Message string }
	_ = json.Unmarshal([]byte(body), &out)
	if status < 400 || out.Message == "" || strings.Contains(out.Message, "apply") {
		t.Errorf("confirm: %d %s; want a plain message beside code %q", status, body, out.Code)
	}
}

func TestReview3229_OneFailedReviewDoesNotFailTheList(t *testing.T) {
	f := newFiling(t)
	admin := f.admin3229()
	good := f.mustFile("create_risk", `{"title":"Fine","category":"operational"}`)
	// A tool_input no tool can read.
	bad := f.pend("create_risk", `[1]`)
	base := strings.TrimSuffix(f.url, "/v1/mcp/write-proposals")
	for _, path := range []string{"/v1/approvals", "/v1/approvals?counts=true"} {
		resp, raw := doJSON(t, http.MethodGet, base+path, admin, "")
		var out struct {
			Items  []struct{ ID string }
			Counts map[string]int
		}
		_ = json.Unmarshal(raw, &out)
		if resp.StatusCode != http.StatusOK || out.Counts["ai_proposal"] != 2 {
			t.Errorf("%s: %d %s; want 2 proposals", path, resp.StatusCode, raw)
		}
		if strings.Contains(path, "counts") && len(out.Items) != 0 {
			t.Errorf("%s: %d items; want counts only", path, len(out.Items))
		}
		if !strings.Contains(path, "counts") && (!strings.Contains(string(raw), good) || !strings.Contains(string(raw), bad)) {
			t.Errorf("%s: %s; want both rows", path, raw)
		}
	}
}

// jsonb keeps one of two equal keys, so only filing can see the repeat.
func TestReview3229_RepeatedKeyIsRefusedAtFiling(t *testing.T) {
	f := newFiling(t)
	input := fmt.Sprintf(`{"control_id":%q,"state":"fail","state":"pass"}`, f.controlID)
	if status, body := f.file(f.userJWT, "update_control_state", input); status != http.StatusBadRequest || !strings.Contains(body, "twice") {
		t.Errorf("file: %d %s; want 400, state twice", status, body)
	}
}

// A review whose lookup fails keeps the row, on the list and on its page,
// where it can still be rejected.
func TestReview3229_FailedLookupKeepsTheProposalRejectable(t *testing.T) {
	f := newFiling(t)
	admin := f.admin3229()
	id := f.mustFile("create_risk", `{"title":"Fine","category":"operational"}`)
	ctx := context.Background()
	if _, err := f.admin.Exec(ctx, `REVOKE SELECT ON org_risk_categories FROM atlas_app`); err != nil {
		t.Fatalf("revoke: %v", err)
	}
	t.Cleanup(func() {
		if _, err := f.admin.Exec(ctx, `GRANT SELECT ON org_risk_categories TO atlas_app`); err != nil {
			t.Errorf("grant: %v", err)
		}
	})
	base := strings.TrimSuffix(f.url, "/v1/mcp/write-proposals")
	resp, raw := doJSON(t, http.MethodGet, base+"/v1/approvals", admin, "")
	if resp.StatusCode != http.StatusOK || !strings.Contains(string(raw), id) {
		t.Errorf("list: %d %s", resp.StatusCode, raw)
	}
	got := f.review(admin, id)
	if !got.CanDecide || got.Review != nil {
		t.Errorf("get: %+v; want can_decide and no review", got)
	}
	if status, body := f.reject(admin, id, "no"); status != http.StatusOK {
		t.Errorf("reject: %d %s", status, body)
	}
}

// A version sent without a Content-Length is still compared.
func TestReview3229_ChunkedConfirmStillComparesTheVersion(t *testing.T) {
	f := newFiling(t)
	admin := f.admin3229()
	id := f.mustFile("create_risk", `{"title":"Fine","category":"operational"}`)
	req, err := http.NewRequest(http.MethodPost, f.url+"/"+id+"/confirm",
		struct{ io.Reader }{strings.NewReader(`{"review_version":"stale"}`)})
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Authorization", "Bearer "+admin)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusConflict {
		t.Errorf("confirm: %d; want 409", resp.StatusCode)
	}
}

// The page resolves a category as confirm does, so it cannot name one that
// confirm refuses as though it would be stored.
func TestReview3229_ArchivedCategoryIsNotShownAsUsable(t *testing.T) {
	f := newFiling(t)
	admin := f.admin3229()
	if _, err := f.admin.Exec(context.Background(),
		`INSERT INTO org_risk_categories (tenant_id, slug, name, archived) VALUES ($1, 'retired', 'Retired', false)`, f.tenant); err != nil {
		t.Fatalf("insert category: %v", err)
	}
	id := f.mustFile("create_risk", `{"title":"Fine","category":"retired"}`)
	if _, err := f.admin.Exec(context.Background(),
		`UPDATE org_risk_categories SET archived = true WHERE tenant_id = $1 AND slug = 'retired'`, f.tenant); err != nil {
		t.Fatalf("archive: %v", err)
	}
	got := f.review(admin, id)
	if got.Review == nil || !strings.Contains(got.Review.Blocked, "archived") {
		t.Errorf("review %+v; want it blocked as archived", got.Review)
	}
}

// A title that cannot be built keeps its row on the list.
func TestReview3229_FailedTitleKeepsTheRow(t *testing.T) {
	f := newFiling(t)
	admin := f.admin3229()
	id := f.mustFile("update_control_state", fmt.Sprintf(`{"control_id":%q,"state":"fail"}`, f.controlID))
	ctx := context.Background()
	if _, err := f.admin.Exec(ctx, `REVOKE SELECT ON controls FROM atlas_app`); err != nil {
		t.Fatalf("revoke: %v", err)
	}
	t.Cleanup(func() {
		if _, err := f.admin.Exec(ctx, `GRANT SELECT ON controls TO atlas_app`); err != nil {
			t.Errorf("grant: %v", err)
		}
	})
	base := strings.TrimSuffix(f.url, "/v1/mcp/write-proposals")
	resp, raw := doJSON(t, http.MethodGet, base+"/v1/approvals", admin, "")
	if resp.StatusCode != http.StatusOK || !strings.Contains(string(raw), id) || !strings.Contains(string(raw), "details unavailable") {
		t.Errorf("list: %d %s", resp.StatusCode, raw)
	}
}
