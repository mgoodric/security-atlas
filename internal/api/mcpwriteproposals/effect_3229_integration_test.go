//go:build integration

// #3229 review round 2: the review page shows the stored effect of the
// applier, so these tests read the stored rows with their own SQL and hold
// the page to them.

package mcpwriteproposals_test

import (
	"context"
	"encoding/json"
	"fmt"
	"math/rand/v2"
	"net/http"
	"strings"
	"testing"

	"github.com/google/uuid"
)

// approve confirms with the version of the review shown.
func (f filing) approve(admin, id string, r review3229) (int, string) {
	f.t.Helper()
	resp, raw := doJSON(f.t, http.MethodPost, f.url+"/"+id+"/confirm", admin,
		fmt.Sprintf(`{"review_version":%q}`, r.Review.Version))
	return resp.StatusCode, string(raw)
}

// shown is every proposed value on the page.
func (r review3229) shown() string {
	var b strings.Builder
	for _, c := range r.Review.Changes {
		fmt.Fprintf(&b, "%s: %s\n", c.Field, c.Proposed)
	}
	return b.String()
}

// row is a stored row as text values, empty ones left out.
func (f filing) row(table string, id any) map[string]string {
	f.t.Helper()
	var raw []byte
	if err := f.admin.QueryRow(context.Background(),
		`SELECT to_jsonb(t) FROM `+table+` t WHERE id = $1`, id).Scan(&raw); err != nil {
		f.t.Fatalf("read %s %v: %v", table, id, err)
	}
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(raw, &fields); err != nil {
		f.t.Fatalf("decode row: %v", err)
	}
	out := map[string]string{}
	for k, v := range fields {
		s := string(v)
		var text string
		if json.Unmarshal(v, &text) == nil {
			s = text
		}
		if s != "" && s != "null" && s != "{}" && s != "[]" && s != "false" {
			out[k] = s
		}
	}
	return out
}

func (f filing) subject(id string) string {
	f.t.Helper()
	var s string
	if err := f.admin.QueryRow(context.Background(),
		`SELECT applied_subject::text FROM mcp_write_proposals WHERE id = $1`, id).Scan(&s); err != nil {
		f.t.Fatalf("subject: %v", err)
	}
	return s
}

func (f filing) exec(sql string, args ...any) {
	f.t.Helper()
	if _, err := f.admin.Exec(context.Background(), sql, args...); err != nil {
		f.t.Fatalf("%s: %v", sql, err)
	}
}

// person adds a user of the tenant.
func (f filing) person(name string) uuid.UUID {
	f.t.Helper()
	id := uuid.New()
	f.exec(`INSERT INTO users (id, tenant_id, email, display_name, idp_issuer, idp_subject)
		VALUES ($1, $2, $3, $4, 'test', $5)`, id, f.tenant, id.String()+"@example.test", name, id.String())
	return id
}

func pick(r *rand.Rand, v ...string) string { return v[r.IntN(len(v))] }

func words3229(v string) string { return strings.ReplaceAll(v, "_", " ") }

// Every column create_risk stores is on the page as it is stored.
func TestEffect3229_PropertyCreateRisk(t *testing.T) {
	f := newFiling(t)
	admin := f.admin3229()
	owner := f.person("Jane Owner")
	seed := rand.Uint64()
	t.Logf("seed %d", seed)
	r := rand.New(rand.NewPCG(seed, 1))
	for i := range 8 {
		in := map[string]any{"title": fmt.Sprintf("risk %d", r.IntN(1000)), "category": "operational"}
		if r.IntN(2) == 0 {
			in["description"] = pick(r, "plain", "two\nlines", "<b>x</b>")
		}
		if m := pick(r, "", "nist_800_30", "fair"); m != "" {
			in["methodology"] = m
		}
		if in["methodology"] != "fair" && r.IntN(2) == 0 {
			in["inherent_score"] = map[string]any{"likelihood": 1 + r.IntN(5), "impact": 1 + r.IntN(5)}
		}
		switch r.IntN(4) {
		case 0:
			in["treatment"] = "avoid"
		case 1:
			in["treatment"], in["acceptance_status"] = "accept", "proposed"
			in["justification"], in["proposed_until"] = "low value", "2099-01-02"
		}
		switch r.IntN(3) {
		case 0:
			in["treatment_owner"] = "Ops team"
		case 1:
			in["owner_user_id"] = owner.String()
		}
		raw, err := json.Marshal(in)
		if err != nil {
			t.Fatal(err)
		}
		id := f.mustFile("create_risk", string(raw))
		got := f.review(admin, id)
		if status, body := f.approve(admin, id, got); status != http.StatusOK {
			t.Fatalf("case %d %s: %d %s", i, raw, status, body)
		}
		page := got.shown()
		for column, value := range f.row("risks", f.subject(id)) {
			want := ""
			switch column {
			case "id", "tenant_id", "created_at", "updated_at":
				continue
			case "review_due_at", "acceptance_proposed_at":
				want = "at approval"
			case "category_id":
				want = `"Operational" (operational)`
			case "owner_user_id":
				want = "Jane Owner (" + value[:8] + ")"
			case "methodology", "treatment", "acceptance_status", "level", "status":
				want = words3229(value)
			case "inherent_score", "residual_score":
				want = "likelihood"
				if in["methodology"] == "fair" {
					want = "{"
				}
			case "acceptance_proposed_by":
				want = "("
			default:
				want = value
			}
			if !strings.Contains(page, want) {
				t.Errorf("case %d %s: stored %s=%q is not on the page:\n%s", i, raw, column, value, page)
			}
		}
		if in["inherent_score"] == nil && !strings.Contains(page, "unscored") {
			t.Errorf("case %d: unscored risk not said:\n%s", i, page)
		}
		f.exec(`DELETE FROM mcp_write_proposals WHERE id = $1`, id)
	}
}

// Every column update_risk_treatment changes is on the page, and a linked
// owner it leaves in place is shown as staying.
func TestEffect3229_PropertyRiskTreatment(t *testing.T) {
	f := newFiling(t)
	admin := f.admin3229()
	jane, bob := f.person("Jane Owner"), f.person("Bob Next")
	seed := rand.Uint64()
	t.Logf("seed %d", seed)
	r := rand.New(rand.NewPCG(seed, 2))
	for i := range 10 {
		risk := seedLinkRisk(t, f.admin, f.tenant, "team")
		if r.IntN(2) == 0 {
			f.exec(`UPDATE risks SET owner_user_id = $2 WHERE id = $1`, risk, jane)
		}
		in := map[string]any{"risk_id": risk, "treatment": pick(r, "avoid", "accept", "untreated")}
		if in["treatment"] == "accept" {
			in["acceptance_status"] = "proposed"
			in["justification"], in["accepted_until"] = "kept low", "2099-03-04"
		}
		switch r.IntN(3) {
		case 0:
			in["treatment_owner"] = "Ops team"
		case 1:
			in["owner_user_id"] = bob.String()
		}
		raw, err := json.Marshal(in)
		if err != nil {
			t.Fatal(err)
		}
		before := f.row("risks", risk)
		id := f.mustFile("update_risk_treatment", string(raw))
		got := f.review(admin, id)
		if status, body := f.approve(admin, id, got); status != http.StatusOK {
			t.Fatalf("case %d %s: %d %s", i, raw, status, body)
		}
		after := f.row("risks", risk)
		fields := map[string]string{
			"treatment": "Treatment", "owner_user_id": "Owner (user)",
			"treatment_owner":           "Owner note (free text, not linked to a user)",
			"acceptance_status":         "Acceptance",
			"acceptance_justification":  "Acceptance justification",
			"acceptance_proposed_by":    "Acceptance proposed by",
			"acceptance_proposed_until": "Acceptance proposed until",
			"acceptance_proposed_at":    "Acceptance proposed at",
		}
		for column := range after {
			if after[column] == before[column] || column == "updated_at" {
				continue
			}
			if got.line(fields[column]) == "" {
				t.Errorf("case %d %s: %s changed %q -> %q and is not shown:\n%s", i, raw, column, before[column], after[column], got.shown())
			}
		}
		// A: the linked owner is whatever is stored afterwards.
		if v := after["owner_user_id"]; v != "" {
			if !strings.HasSuffix(got.line("Owner (user)"), "("+v[:8]+")") {
				t.Errorf("case %d %s: owner line %q, stored %s", i, raw, got.line("Owner (user)"), v)
			}
		}
		// E: the target is told apart from another of its title.
		if !strings.Contains(got.Review.Summary, risk.String()[:8]) {
			t.Errorf("summary %q lacks the risk's id", got.Review.Summary)
		}
		f.exec(`DELETE FROM mcp_write_proposals WHERE id = $1`, id)
	}
}

// The child risks shown after linking and unlinking are the stored ones.
func TestEffect3229_PropertyHierarchy(t *testing.T) {
	f := newFiling(t)
	admin := f.admin3229()
	children := []uuid.UUID{
		seedLinkRisk(t, f.admin, f.tenant, "team"), seedLinkRisk(t, f.admin, f.tenant, "team"),
		seedLinkRisk(t, f.admin, f.tenant, "team"),
	}
	seed := rand.Uint64()
	t.Logf("seed %d", seed)
	r := rand.New(rand.NewPCG(seed, 3))
	linked := map[uuid.UUID]bool{}
	for i := range 8 {
		child := children[r.IntN(len(children))]
		tool, input := "link_child_risks", fmt.Sprintf(`{"parent_risk_id":%q,"child_risk_ids":[%q]}`, f.riskID, child)
		if linked[child] {
			tool, input = "unlink_child_risk", fmt.Sprintf(`{"parent_risk_id":%q,"child_risk_id":%q}`, f.riskID, child)
		}
		id := f.mustFile(tool, input)
		got := f.review(admin, id)
		if status, body := f.approve(admin, id, got); status != http.StatusOK {
			t.Fatalf("case %d %s: %d %s", i, input, status, body)
		}
		linked[child] = !linked[child]
		_, proposed, _ := strings.Cut(got.line("Child risks"), "|")
		for _, c := range children {
			if strings.Contains(proposed, c.String()[:8]) != linked[c] {
				t.Errorf("case %d %s: shown %q, linked %v", i, input, proposed, linked)
			}
		}
		if !strings.Contains(got.line("Parent risk"), f.riskID.String()[:8]) {
			t.Errorf("parent %q lacks its id", got.line("Parent risk"))
		}
		f.exec(`DELETE FROM mcp_write_proposals WHERE id = $1`, id)
	}
}

// evidence files, reviews, approves and holds the page to the stored row.
func (f filing) evidence(admin, tool, input string) (review3229, map[string]string) {
	f.t.Helper()
	id := f.mustFile(tool, input)
	got := f.review(admin, id)
	if status, body := f.approve(admin, id, got); status != http.StatusOK {
		f.t.Fatalf("%s: %d %s", input, status, body)
	}
	row := f.row("evidence_records", f.subject(id))
	page := got.shown()
	for _, column := range []string{"evidence_kind", "schema_version", "result"} {
		if !strings.Contains(page, row[column]) {
			f.t.Errorf("%s: stored %s=%q is not on the page:\n%s", input, column, row[column], page)
		}
	}
	var payload map[string]json.RawMessage
	if err := json.Unmarshal([]byte(row["payload"]), &payload); err != nil {
		f.t.Fatalf("payload: %v", err)
	}
	for k, v := range payload {
		if !strings.Contains(page, fmt.Sprintf("%q: %s", k, v)) {
			f.t.Errorf("%s: stored payload %s=%s is not on the page:\n%s", input, k, v, page)
		}
	}
	if v := row["control_id"]; v != "" && !strings.Contains(got.line("Control"), v[:8]) {
		f.t.Errorf("%s: control %q, stored %s", input, got.line("Control"), v)
	}
	f.exec(`DELETE FROM mcp_write_proposals WHERE id = $1`, id)
	return got, row
}

func TestEffect3229_PropertyEvidence(t *testing.T) {
	f := newFiling(t)
	admin := f.admin3229()
	seed := rand.Uint64()
	t.Logf("seed %d", seed)
	r := rand.New(rand.NewPCG(seed, 4))
	for range 4 {
		f.evidence(admin, "push_evidence", fmt.Sprintf(
			`{"control_id":%q,"kind":"manual.attestation.v1","result":%q,"payload":{"attestor":"a%d","statement":"s"}}`,
			f.controlID, pick(r, "pass", "fail", "na", "inconclusive"), r.IntN(1000)))
		f.evidence(admin, "update_control_state", fmt.Sprintf(
			`{"control_id":%q,"state":%q,"rationale":"r%d"}`,
			f.controlID, pick(r, "pass", "fail", "na", "inconclusive"), r.IntN(1000)))
	}
}

// B and D: a routed kind is bound to no control, and a number is shown as
// it is stored.
func TestEffect3229_RoutedKindAndStoredNumbers(t *testing.T) {
	f := newFiling(t)
	got, row := f.evidence(f.admin3229(), "push_evidence", fmt.Sprintf(
		`{"control_id":%q,"kind":"github.repo_protection.v2","schema_version":"2.0.0","result":"pass",`+
			`"payload":{"repo_id":9007199254740993,"repo_full_name":"o/r","default_branch":"main"}}`, f.controlID))
	if row["control_id"] != "" || !strings.Contains(got.line("Control"), "every control") {
		t.Errorf("control %q, stored %q; want it said to count for every control", got.line("Control"), row["control_id"])
	}
}

// B: a superseded control's evidence goes to the one that replaced it.
func TestEffect3229_SupersededControlIsNamedAsStored(t *testing.T) {
	f := newFiling(t)
	old, active := uuid.New(), uuid.New()
	insert := func(id uuid.UUID, title string, version int, supersededBy *uuid.UUID) {
		f.exec(`INSERT INTO controls (id, tenant_id, title, control_family, implementation_type, bundle_id, version, superseded_by)
			VALUES ($1, $2, $3, 'GOV', 'manual_attested', 'shared-bundle', $4, $5)`, id, f.tenant, title, version, supersededBy)
	}
	insert(active, "New control", 2, nil)
	insert(old, "Old control", 1, &active)
	got, row := f.evidence(f.admin3229(), "update_control_state", fmt.Sprintf(`{"control_id":%q,"state":"fail"}`, old))
	if row["control_id"] != active.String() || !strings.Contains(got.line("Control"), "New control") ||
		!strings.Contains(got.line("Requested control"), "Old control") {
		t.Errorf("control %q, requested %q, stored %s", got.line("Control"), got.line("Requested control"), row["control_id"])
	}
}

// C and F: approving an acceptance shows what is accepted and who proposed
// it, and a new proposal with the same words is a different one.
func TestEffect3229_AcceptanceApprovalShowsWhatIsAccepted(t *testing.T) {
	f := newFiling(t)
	admin := f.admin3229()
	proposer := f.person("Pat Proposer")
	propose := func() {
		f.exec(`UPDATE risks SET treatment = 'accept', acceptance_status = 'proposed',
			acceptance_justification = 'the loss is small', acceptance_proposed_until = '2099-01-01',
			acceptance_proposed_by = $2, acceptance_proposed_at = clock_timestamp() WHERE id = $1`, f.riskID, proposer.String())
	}
	propose()
	id := f.mustFile("update_risk_treatment", fmt.Sprintf(
		`{"risk_id":%q,"treatment":"accept","acceptance_status":"approved","accepted_until":"2099-01-01"}`, f.riskID))
	got := f.review(admin, id)
	for field, want := range map[string]string{
		"Acceptance justification": "the loss is small",
		"Acceptance proposed by":   "Pat Proposer",
	} {
		if !strings.Contains(got.line(field), want) {
			t.Errorf("%s: %q, want %q", field, got.line(field), want)
		}
	}
	propose()
	if status, body := f.approve(admin, id, got); status != http.StatusConflict || !strings.Contains(body, "review_changed") {
		t.Errorf("approve after a new proposal: %d %s; want 409 review_changed", status, body)
	}
	if status, body := f.approve(admin, id, f.review(admin, id)); status != http.StatusOK {
		t.Errorf("approve what is shown now: %d %s", status, body)
	}
}

// H: the pair is refused when it is filed.
func TestEffect3229_BothOwnerFieldsAreRefused(t *testing.T) {
	f := newFiling(t)
	owner := f.person("Jane Owner")
	for tool, input := range map[string]string{
		"create_risk":           fmt.Sprintf(`{"title":"t","category":"operational","treatment_owner":"Ops","owner_user_id":%q}`, owner),
		"update_risk_treatment": fmt.Sprintf(`{"risk_id":%q,"treatment":"avoid","treatment_owner":"Ops","owner_user_id":%q}`, f.riskID, owner),
	} {
		if status, body := f.file(f.userJWT, tool, input); status != http.StatusBadRequest || !strings.Contains(body, "treatment_owner") {
			t.Errorf("%s: %d %s; want 400 naming treatment_owner", tool, status, body)
		}
	}
}

// Opening a proposal leaves nothing behind, whether its trial run succeeds
// or is refused.
func TestEffect3229_ReviewWritesNothing(t *testing.T) {
	f := newFiling(t)
	admin := f.admin3229()
	child := seedLinkRisk(t, f.admin, f.tenant, "team")
	ids := []string{
		f.mustFile("create_risk", `{"title":"t","category":"operational"}`),
		f.mustFile("update_risk_treatment", fmt.Sprintf(`{"risk_id":%q,"treatment":"avoid"}`, f.riskID)),
		f.mustFile("link_child_risks", fmt.Sprintf(`{"parent_risk_id":%q,"child_risk_ids":[%q]}`, f.riskID, child)),
		f.mustFile("update_control_state", fmt.Sprintf(`{"control_id":%q,"state":"fail"}`, f.controlID)),
		f.pend("push_evidence", fmt.Sprintf(`{"control_id":%q,"kind":"manual.attestation.v1","result":"pass","observed_at":"2001-01-01T00:00:00Z","payload":{"attestor":"a","statement":"s"}}`, f.controlID)),
	}
	counts := func() string {
		var out string
		if err := f.admin.QueryRow(context.Background(), `SELECT concat_ws(' ',
			(SELECT count(*) FROM risks WHERE tenant_id = $1), (SELECT count(*) FROM risk_audit_log WHERE tenant_id = $1),
			(SELECT count(*) FROM risk_aggregations WHERE tenant_id = $1), (SELECT count(*) FROM evidence_records WHERE tenant_id = $1),
			(SELECT count(*) FROM evidence_audit_log WHERE tenant_id = $1), (SELECT count(*) FROM me_audit_log WHERE tenant_id = $1),
			(SELECT max(updated_at) FROM risks WHERE tenant_id = $1))`, f.tenant).Scan(&out); err != nil {
			t.Fatalf("count: %v", err)
		}
		return out
	}
	before := counts()
	for _, id := range ids {
		first, second := f.review(admin, id), f.review(admin, id)
		if first.Review == nil || second.Review == nil || first.Review.Version != second.Review.Version {
			t.Errorf("%s: two reviews of one state differ: %+v %+v", id, first.Review, second.Review)
		}
	}
	if after := counts(); after != before {
		t.Errorf("reviews wrote: %s -> %s", before, after)
	}
}

// A tenant that has not used a category yet gets its defaults from the run
// itself, with new ids each time. Its first risk can still be approved.
func TestEffect3229_FirstRiskOfATenantCanBeApproved(t *testing.T) {
	f := newFiling(t)
	admin := f.admin3229()
	f.exec(`DELETE FROM risks WHERE tenant_id = $1`, f.tenant)
	f.exec(`DELETE FROM org_risk_categories WHERE tenant_id = $1`, f.tenant)
	id := f.mustFile("create_risk", `{"title":"First","category":"operational"}`)
	got := f.review(admin, id)
	if status, body := f.approve(admin, id, got); status != http.StatusOK {
		t.Fatalf("approve: %d %s\n%s", status, body, got.shown())
	}
}
