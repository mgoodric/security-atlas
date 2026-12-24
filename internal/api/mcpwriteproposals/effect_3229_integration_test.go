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
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/mgoodric/security-atlas/internal/api/schemaregistry"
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

// labels is what the page calls each risk column.
var labels = map[string]string{
	"title": "Title", "description": "Description", "category_id": "Category",
	"methodology": "Methodology", "inherent_score": "Inherent score", "residual_score": "Residual score",
	"treatment": "Treatment", "acceptance_status": "Acceptance",
	"acceptance_justification": "Acceptance justification", "acceptance_proposed_by": "Acceptance proposed by",
	"acceptance_proposed_until": "Acceptance proposed until", "acceptance_proposed_at": "Acceptance proposed at",
	"accepted_until": "Accepted until", "accepter": "Accepted by", "acceptance_approved_at": "Acceptance approved at",
	"owner_user_id": "Owner (user)", "treatment_owner": "Owner note (free text, not linked to a user)",
	"level": "Level", "status": "Status", "review_due_at": "Review due",
}

// words is how the page writes the stored value v of a risk column; people
// is the tenant's users by id. The admin who confirms is not among them.
func words(column, v string, people map[string]string) string {
	switch {
	case v == "" && column == "inherent_score":
		return "unscored"
	case v == "":
		return "none"
	}
	switch column {
	case "category_id":
		return `"Operational" (operational)`
	case "owner_user_id", "acceptance_proposed_by":
		if name, ok := people[v]; ok {
			return name + " (" + v[:8] + ")"
		}
	case "methodology", "treatment", "acceptance_status", "level", "status":
		return words3229(v)
	}
	return v
}

// same compares a shown value with the stored one; a score as parsed JSON.
func same(column, shown, stored string) bool {
	if !strings.HasSuffix(column, "_score") || !strings.HasPrefix(stored, "{") {
		return shown == stored
	}
	var a, b any
	return json.Unmarshal([]byte(shown), &a) == nil && json.Unmarshal([]byte(stored), &b) == nil &&
		reflect.DeepEqual(a, b)
}

var fresh = map[string]bool{"review_due_at": true, "acceptance_proposed_at": true, "acceptance_approved_at": true}

// checkRisk holds the page to the stored rows both ways: each column that
// changed is shown with its value before and after, and each line that shows
// a difference is a column that changed. before is nil for a new risk.
func checkRisk(t *testing.T, name string, got review3229, before, after map[string]string, people map[string]string) {
	t.Helper()
	byLabel := map[string]string{}
	for column, label := range labels {
		byLabel[label] = column
	}
	lines := map[string]bool{}
	for _, c := range got.Review.Changes {
		column, ok := byLabel[c.Field]
		if !ok {
			if c.Field != "Risk" {
				t.Errorf("%s: a line for no stored column: %q", name, c.Field)
			}
			continue
		}
		lines[column] = true
		expect := func(shown string, row map[string]string, side string) {
			want := words(column, row[column], people)
			if side == "proposed" && fresh[column] && before[column] != after[column] && after[column] != "" {
				want = "set at approval"
			}
			// The person approving is named by the platform; only the form
			// of a name is known here.
			if column == "acceptance_proposed_by" && row[column] != "" && people[row[column]] == "" {
				if !strings.Contains(shown, row[column][:8]) && shown != row[column] {
					t.Errorf("%s: %s %s %q, stored %q", name, c.Field, side, shown, row[column])
				}
				return
			}
			if !same(column, shown, want) {
				t.Errorf("%s: %s %s %q, stored %q", name, c.Field, side, shown, want)
			}
		}
		expect(c.Proposed, after, "proposed")
		if before == nil {
			if c.Current != nil {
				t.Errorf("%s: %s has a current value on a new risk", name, c.Field)
			}
		} else if c.Current == nil {
			t.Errorf("%s: %s lacks its current value", name, c.Field)
		} else {
			expect(*c.Current, before, "current")
		}
	}
	for column := range labels {
		changed := before[column] != after[column]
		if changed && !lines[column] {
			t.Errorf("%s: %s changed %q -> %q and is not shown", name, column, before[column], after[column])
		}
	}
	for column := range after {
		if _, ok := labels[column]; !ok && column != "id" && column != "tenant_id" && column != "created_at" && column != "updated_at" {
			t.Errorf("%s: stored column %s is unknown to this test", name, column)
		}
	}
}

// decide files, reviews and approves, and returns the page with the risk as
// stored before and after.
func (f filing) decide(admin, tool, input string, risk uuid.UUID) (review3229, map[string]string, map[string]string) {
	f.t.Helper()
	var before map[string]string
	if risk != uuid.Nil {
		before = f.row("risks", risk)
	}
	id := f.mustFile(tool, input)
	got := f.review(admin, id)
	if status, body := f.approve(admin, id, got); status != http.StatusOK {
		f.t.Fatalf("%s: %d %s", input, status, body)
	}
	subject := f.subject(id)
	after := f.row("risks", subject)
	f.exec(`DELETE FROM mcp_write_proposals WHERE id = $1`, id)
	return got, before, after
}

// Every column create_risk stores is on the page as it is stored.
func TestEffect3229_PropertyCreateRisk(t *testing.T) {
	f := newFiling(t)
	admin := f.admin3229()
	owner := f.person("Jane Owner")
	seed := rand.Uint64()
	t.Logf("seed %d", seed)
	r := rand.New(rand.NewPCG(seed, 1))
	for range 8 {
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
		got, _, after := f.decide(admin, "create_risk", string(raw), uuid.Nil)
		checkRisk(t, string(raw), got, nil, after, map[string]string{owner.String(): "Jane Owner"})
	}
}

// G: a scored FAIR risk, whose residual score the platform copies.
func TestEffect3229_FairScoreAndItsCopyAreShown(t *testing.T) {
	f := newFiling(t)
	input := `{"title":"Fair","category":"operational","methodology":"fair","inherent_score":{"lef":2,"lm":100000}}`
	got, _, after := f.decide(f.admin3229(), "create_risk", input, uuid.Nil)
	if after["residual_score"] == "" || got.line("Residual score") == "" {
		t.Fatalf("residual stored %q, shown %q", after["residual_score"], got.line("Residual score"))
	}
	checkRisk(t, input, got, nil, after, nil)
}

// A: a free-text owner on a risk with a linked owner does not replace them.
func TestEffect3229_OwnerNoteLeavesTheLinkedOwner(t *testing.T) {
	f := newFiling(t)
	jane := f.person("Jane Owner")
	f.exec(`UPDATE risks SET owner_user_id = $2 WHERE id = $1`, f.riskID, jane)
	input := fmt.Sprintf(`{"risk_id":%q,"treatment":"avoid","treatment_owner":"Ops"}`, f.riskID)
	got, before, after := f.decide(f.admin3229(), "update_risk_treatment", input, f.riskID)
	name := "Jane Owner (" + jane.String()[:8] + ")"
	if after["owner_user_id"] != jane.String() || got.line("Owner (user)") != name+"|"+name {
		t.Errorf("owner %q, stored %s", got.line("Owner (user)"), after["owner_user_id"])
	}
	if got.line("Owner note (free text, not linked to a user)") != "none|Ops" {
		t.Errorf("note %q", got.line("Owner note (free text, not linked to a user)"))
	}
	checkRisk(t, input, got, before, after, map[string]string{jane.String(): "Jane Owner"})
}

// D: a kind's redaction rules show as they are applied.
func TestEffect3229_RedactedValuesAreShownRedacted(t *testing.T) {
	f := newFiling(t)
	if _, err := f.reg.Register(context.Background(), schemaregistry.RegisterRequest{
		TenantID: f.tenant, Kind: "acme.secret.v1", Semver: "1.0.0", Owner: "acme",
		IsAdmin: true, HasCredential: true,
		SchemaJSON: []byte(`{"$schema":"https://json-schema.org/draft/2020-12/schema","type":"object",
			"x-redaction-rules":["$.api_key"],"additionalProperties":true,"properties":{"api_key":{"type":"string"}}}`),
	}); err != nil {
		t.Fatalf("register: %v", err)
	}
	admin := f.admin3229()
	input := fmt.Sprintf(`{"control_id":%q,"kind":"acme.secret.v1","result":"pass","payload":{"api_key":"hunter2-secret","label":"x"}}`, f.controlID)
	got := f.review(admin, f.mustFile("push_evidence", input))
	page := got.shown()
	if !strings.Contains(page, "<<REDACTED>>") || !strings.Contains(page, "redacted before they are stored") ||
		strings.Contains(page, "hunter2-secret") {
		t.Errorf("page:\n%s", page)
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
	for range 10 {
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
		got, before, after := f.decide(admin, "update_risk_treatment", string(raw), risk)
		checkRisk(t, string(raw), got, before, after,
			map[string]string{jane.String(): "Jane Owner", bob.String(): "Bob Next"})
		// E: the target is told apart from another of its title.
		if !strings.Contains(got.Review.Summary, risk.String()[:8]) {
			t.Errorf("summary %q lacks the risk's id", got.Review.Summary)
		}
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

// evidenceLabels is what the page calls each evidence column.
var evidenceLabels = map[string]string{
	"evidence_kind": "Evidence kind", "schema_version": "Schema version", "result": "Result",
	"observed_at": "Observed at", "valid_until": "Valid until", "freshness_class": "Freshness",
	"payload": "Payload", "payload_uri": "Payload location",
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
	// Each column is compared with its own line; one with no value has none.
	for column, label := range evidenceLabels {
		want := row[column]
		switch {
		case column == "observed_at" && !strings.Contains(input, `"observed_at"`):
			want = "set at approval"
		case column == "freshness_class":
			want = words3229(want)
		}
		shown := got.line(label)
		if want != "" {
			want = "-|" + want
		}
		if column == "payload" {
			var a, b any
			value, ok := strings.CutPrefix(shown, "-|")
			if !ok || json.Unmarshal([]byte(value), &a) != nil || json.Unmarshal([]byte(row[column]), &b) != nil ||
				!reflect.DeepEqual(a, b) {
				f.t.Errorf("%s: %s %q, stored %q", tool, label, shown, row[column])
			}
			continue
		}
		if shown != want {
			f.t.Errorf("%s: %s %q, stored %q", tool, label, shown, row[column])
		}
	}
	for column := range row {
		switch column {
		case "control_id":
			// Below.
		case "id", "tenant_id", "created_at", "ingested_at", "hash", "idempotency_key", "control_ref",
			"provenance", "source_attribution", "scope_canonical", "scope_id", "observed_at_nanos",
			"credential_id", "ingestion_path":
			// Set by the server, and the page says so.
		default:
			if _, ok := evidenceLabels[column]; !ok {
				f.t.Errorf("%s: stored column %s=%q is unknown to this test", input, column, row[column])
			}
		}
	}
	if !strings.Contains(page, "The server sets the scope, source, credential and ingestion path.") {
		f.t.Errorf("%s: the page does not say what the server sets:\n%s", input, page)
	}
	var payload map[string]json.RawMessage
	if err := json.Unmarshal([]byte(row["payload"]), &payload); err != nil {
		f.t.Fatalf("payload: %v", err)
	}
	for k, v := range payload {
		if !strings.Contains(got.line("Payload"), fmt.Sprintf("%q: %s", k, v)) {
			f.t.Errorf("%s: stored payload %s=%s is not on its line: %q", input, k, v, got.line("Payload"))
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
	for i := range 4 {
		observed := ""
		if i%2 == 0 {
			// Inside ingest.MaxObservedAtSkew.
			observed = fmt.Sprintf(`,"observed_at":%q`,
				time.Now().UTC().Add(-time.Duration(r.IntN(3600))*time.Second).Format(time.RFC3339Nano))
		}
		f.evidence(admin, "push_evidence", fmt.Sprintf(
			`{"control_id":%q,"kind":"manual.attestation.v1","result":%q%s,"payload":{"attestor":"a%d","statement":"s"}}`,
			f.controlID, pick(r, "pass", "fail", "na", "inconclusive"), observed, r.IntN(1000)))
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
	for id, result := range map[uuid.UUID]string{old: "pass", active: "inconclusive"} {
		f.exec(`INSERT INTO control_evaluations (id, tenant_id, control_id, eval_run_id, evaluated_at, result, freshness_status, trigger)
			VALUES ($1, $2, $3, $4, now() - interval '1 hour', $5, 'fresh', 'manual')`,
			uuid.New(), f.tenant, id, uuid.New(), result)
	}
	got, row := f.evidence(f.admin3229(), "update_control_state", fmt.Sprintf(`{"control_id":%q,"state":"fail"}`, old))
	if row["control_id"] != active.String() || !strings.Contains(got.line("Control"), "New control") ||
		!strings.Contains(got.line("Requested control"), "Old control") {
		t.Errorf("control %q, requested %q, stored %s", got.line("Control"), got.line("Requested control"), row["control_id"])
	}
	if got.line("Control's state now") != "-|inconclusive" {
		t.Errorf("state %q; want the current state of the control it is stored on", got.line("Control's state now"))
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

// An override is a record, not a state: the page must not say the control
// will change.
func TestEffect3229_OverrideDoesNotPromiseAState(t *testing.T) {
	f := newFiling(t)
	admin := f.admin3229()
	f.exec(`INSERT INTO evidence_records (id, tenant_id, control_id, observed_at, provenance, result, hash, control_ref)
		VALUES ($1, $2, $3, now() - interval '1 hour', '{}', 'fail', 'h', $4)`,
		uuid.New(), f.tenant, f.controlID, f.controlID.String())
	f.exec(`INSERT INTO control_evaluations (id, tenant_id, control_id, eval_run_id, evaluated_at, result, freshness_status, trigger)
		VALUES ($1, $2, $3, $4, now() - interval '1 hour', 'fail', 'fresh', 'manual')`, uuid.New(), f.tenant, f.controlID, uuid.New())
	got := f.review(admin, f.mustFile("update_control_state", fmt.Sprintf(`{"control_id":%q,"state":"pass"}`, f.controlID)))
	for field, want := range map[string]string{
		"Control's state now": "-|fail",
		"Override recorded":   "-|pass",
		"State afterwards":    "-|The state is recalculated from the evidence this control's evaluation reads and may not change.",
		"State":               "",
	} {
		if got.line(field) != want {
			t.Errorf("%s: %q, want %q\n%s", field, got.line(field), want, got.shown())
		}
	}
}

// An earlier confirm that wrote the record and then failed: its time stays.
func TestEffect3229_ExistingRecordKeepsItsTime(t *testing.T) {
	f := newFiling(t)
	admin := f.admin3229()
	id := f.mustFile("update_control_state", fmt.Sprintf(`{"control_id":%q,"state":"fail"}`, f.controlID))
	if status, body := f.confirm(admin, id); status != http.StatusOK {
		t.Fatalf("confirm: %d %s", status, body)
	}
	observed := f.row("evidence_records", f.subject(id))["observed_at"]
	f.exec(`UPDATE mcp_write_proposals SET state = 'ai_proposed', human_approved = FALSE,
		human_approver = NULL, applied_at = NULL, applied_subject = NULL WHERE id = $1`, id)
	got := f.review(admin, id)
	if got.line("Observed at") != "-|"+observed {
		t.Errorf("observed %q, want the stored %q", got.line("Observed at"), observed)
	}
	if status, body := f.approve(admin, id, got); status != http.StatusOK {
		t.Errorf("approve: %d %s", status, body)
	}
}

// A stored text of "none" does not read as an empty value.
func TestEffect3229_TheWordNoneIsNotEmpty(t *testing.T) {
	f := newFiling(t)
	got := f.review(f.admin3229(), f.mustFile("update_risk_treatment",
		fmt.Sprintf(`{"risk_id":%q,"treatment":"avoid","treatment_owner":"none"}`, f.riskID)))
	if line := got.line("Owner note (free text, not linked to a user)"); line != `none|"none"` {
		t.Errorf("note %q", line)
	}
}
