//go:build integration

// #3214 — approving a staged import row as not mapped yet: a real control
// with no SCF anchor and no framework credit, chosen explicitly by a person.
package controlimports_test

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/mgoodric/security-atlas/internal/api/authctx"
	"github.com/mgoodric/security-atlas/internal/api/credstore"
	apievidence "github.com/mgoodric/security-atlas/internal/api/evidence"
	"github.com/mgoodric/security-atlas/internal/control"
	"github.com/mgoodric/security-atlas/internal/controlimport"
	"github.com/mgoodric/security-atlas/internal/dbtest"
	"github.com/mgoodric/security-atlas/internal/evidence/ingest"
	"github.com/mgoodric/security-atlas/internal/tenancy"
)

type anyPayload struct{}

func (anyPayload) ValidatePayload(context.Context, string, string, string, []byte) error { return nil }
func (anyPayload) IsRegistered(string, string) bool                                      { return true }

func getBody(t *testing.T, env testEnv, path string) string {
	t.Helper()
	status, raw := doGet(t, env, path)
	if status != http.StatusOK {
		t.Fatalf("GET %s = %d; body=%s", path, status, raw)
	}
	return string(raw)
}

func TestApproveNotMappedYet(t *testing.T) {
	admin := dbtest.NewMigratePool(t)
	app := dbtest.NewAppPool(t)
	cat := seedCatalog(t, admin)
	tenant := freshTenant(t, admin)
	other := freshTenant(t, admin)
	t.Cleanup(func() {
		for _, table := range []string{"risk_control_links", "risk_audit_log", "risks", "control_evaluations", "evidence_audit_log", "evidence_records"} {
			for _, id := range []string{tenant, other} {
				_, _ = admin.Exec(context.Background(), `DELETE FROM `+table+` WHERE tenant_id = $1`, id)
			}
		}
	})
	env := decisionServer(t, app, tenant)

	b := stageFixture(t, env.testEnv, cat.framework)
	row := rowByOrgID(t, b, "ORG-AC-01")
	approve := decisionPath(b.ID, row.ID, "approve")

	// Neither choice, or more than one, is refused; so is a machine.
	for _, body := range []map[string]any{
		{},
		{"not_mapped": false},
		{"not_mapped": true, "candidate_rank": 1},
		{"not_mapped": true, "candidate_rank": -1, "scf_id": cat.anchors["mfa"]},
		{"not_mapped": true, "scf_id": cat.anchors["mfa"]},
	} {
		status, raw := doPost(t, env.testEnv, env.bearer, approve, body)
		if status != http.StatusBadRequest || !strings.Contains(string(raw), "exactly one of") {
			t.Errorf("approve %v = %d %s, want 400", body, status, raw)
		}
	}
	for name, bearer := range map[string]string{"machine token": env.machine, "credential naming no user": env.nouser} {
		status, raw := doPost(t, env.testEnv, bearer, approve, map[string]any{"not_mapped": true})
		if status != http.StatusForbidden {
			t.Errorf("%s = %d %s, want 403", name, status, raw)
		}
	}

	// No SCF release is needed: there is nothing to bind.
	if _, err := admin.Exec(context.Background(),
		`UPDATE control_import_batches SET scf_release = NULL, scf_framework_version_id = NULL WHERE id = $1`, b.ID); err != nil {
		t.Fatalf("clear batch release: %v", err)
	}
	status, raw := doPost(t, env.testEnv, env.bearer, approve, map[string]any{"not_mapped": true})
	if status != http.StatusOK {
		t.Fatalf("approve not mapped = %d; body=%s", status, raw)
	}
	d := decodeDecision(t, raw)
	if d.Status != controlimport.RowStatusApproved || !d.NotMapped || d.SCFID != "" || d.SCFAnchorID != "" ||
		d.SCFRelease != "" || d.AIAssisted || d.DecidedBy != env.user.String() || d.BundleID != "org-ac-01" {
		t.Fatalf("decision = %+v", d)
	}
	if len(d.ExternalRefs) != 3 || d.ExternalRefs[0].ID != "ORG-AC-01" || d.ExternalRefs[1].ID != "CC6.1" {
		t.Errorf("external_refs = %+v, want the organisation ID and both tested criteria", d.ExternalRefs)
	}
	rows := getBody(t, env.testEnv, "/v1/controls/imports/"+b.ID+"/rows?status=approved")
	if !strings.Contains(rows, `"not_mapped":true`) || strings.Contains(rows, "approved_scf_id") {
		t.Errorf("approved rows = %s", rows)
	}

	// Audit log: the choice is recorded with the person who made it.
	q := url.Values{}
	q.Set("from", time.Now().UTC().Add(-time.Hour).Format(time.RFC3339))
	q.Set("to", time.Now().UTC().Add(time.Hour).Format(time.RFC3339))
	q.Set("kind", "control_import")
	var log struct {
		Entries []struct {
			Action      string         `json:"action"`
			ActorID     string         `json:"actor_id"`
			PayloadJSON map[string]any `json:"payload_json"`
		} `json:"entries"`
	}
	if err := json.Unmarshal([]byte(getBody(t, env.testEnv, "/v1/admin/audit-log/unified?"+q.Encode())), &log); err != nil {
		t.Fatalf("decode audit log: %v", err)
	}
	if len(log.Entries) != 1 || log.Entries[0].Action != "approve" || log.Entries[0].ActorID != env.user.String() ||
		log.Entries[0].PayloadJSON["not_mapped"] != true || log.Entries[0].PayloadJSON["scf_anchor_id"] != nil {
		t.Errorf("audit entries = %+v", log.Entries)
	}

	// Takes evidence, is evaluated, is linked to a risk.
	push := fmt.Sprintf(`{"record": {"idempotency_key": "not-mapped-3214", "evidence_kind": "manual.attestation.v1",
		"schema_version": "1.0.0", "control_id": %q, "scope": [{"key": "environment", "values": ["prod"]}],
		"observed_at": %q, "result": "pass", "payload": {"tool": "semgrep"},
		"source_attribution": {"actor_type": "service_account", "actor_id": "test"}}}`,
		d.ControlID, time.Now().UTC().Add(-time.Minute).Format(time.RFC3339))
	req := httptest.NewRequest(http.MethodPost, "/v1/evidence:push", strings.NewReader(push))
	req = req.WithContext(authctx.WithCredential(context.Background(), credstore.Credential{ID: "key_3214", TenantID: tenant}))
	rr := httptest.NewRecorder()
	apievidence.NewHTTPHandler(ingest.New(app, anyPayload{}), 0).PushHTTP(rr, req)
	if rr.Code >= 300 {
		t.Fatalf("push evidence = %d %s", rr.Code, rr.Body.String())
	}
	var linked int
	if err := admin.QueryRow(context.Background(),
		`SELECT count(*) FROM evidence_records WHERE tenant_id = $1 AND control_id = $2`,
		tenant, d.ControlID).Scan(&linked); err != nil || linked != 1 {
		t.Fatalf("evidence linked to the control = %d, %v; want 1", linked, err)
	}
	status, raw = doPost(t, env.testEnv, env.bearer, "/v1/controls/"+d.ControlID+"/evaluate", map[string]any{})
	if status != http.StatusOK {
		t.Fatalf("evaluate = %d %s", status, raw)
	}
	if state := getBody(t, env.testEnv, "/v1/controls/"+d.ControlID+"/state"); !strings.Contains(state, `"pass"`) {
		t.Errorf("state = %s, want pass from the pushed evidence", state)
	}
	status, raw = doPost(t, env.testEnv, env.bearer, "/v1/risks", map[string]any{
		"title": "not mapped risk", "category": "operational",
		"inherent_score": map[string]int{"likelihood": 3, "impact": 4},
	})
	if status != http.StatusCreated {
		t.Fatalf("create risk = %d %s", status, raw)
	}
	var risk struct {
		ID   string `json:"id"`
		Risk struct {
			ID string `json:"id"`
		} `json:"risk"`
	}
	if err := json.Unmarshal(raw, &risk); err != nil {
		t.Fatalf("decode risk: %v", err)
	}
	riskID := risk.ID + risk.Risk.ID
	status, raw = doPost(t, env.testEnv, env.bearer, "/v1/risks/"+riskID+"/controls", map[string]any{"control_id": d.ControlID})
	if status != http.StatusOK || !strings.Contains(string(raw), d.ControlID) {
		t.Fatalf("link risk = %d %s", status, raw)
	}

	// No framework credit, and the state is reported as itself.
	var cov struct {
		Anchored     bool              `json:"anchored"`
		Requirements []json.RawMessage `json:"requirements"`
		Control      struct {
			AnchorFit string `json:"anchor_fit"`
		} `json:"control"`
	}
	if err := json.Unmarshal([]byte(getBody(t, env.testEnv, "/v1/controls/"+d.ControlID+"/coverage")), &cov); err != nil {
		t.Fatalf("decode coverage: %v", err)
	}
	if cov.Anchored || len(cov.Requirements) != 0 || cov.Control.AnchorFit != control.AnchorFitNotMapped {
		t.Errorf("coverage = %+v, want unanchored, no requirements, not_mapped_yet", cov)
	}
	for fit, want := range map[string]bool{control.AnchorFitNotMapped: true, "none": false, "exact": false} {
		body := getBody(t, env.testEnv, "/v1/controls?include=state&anchor_fit="+fit)
		if strings.Contains(body, d.ControlID) != want {
			t.Errorf("?anchor_fit=%s lists the control = %v, want %v", fit, !want, want)
		}
	}
	if csv := getBody(t, env.testEnv, "/v1/controls/export?format=csv"); !strings.Contains(csv, control.AnchorFitNotMapped) {
		t.Errorf("controls export lacks the state: %s", csv)
	}

	// The exported bundle declares the state with no note, and uploading it
	// into another organisation keeps it.
	_, archive := doGet(t, env.testEnv, "/v1/controls/imports/"+b.ID+"/export")
	files, _ := readExport(t, archive)
	bundle, err := control.FinalizeBundleForHTTP(files["org-ac-01"])
	if err != nil {
		t.Fatalf("exported bundle: %v\n%s", err, files["org-ac-01"])
	}
	m := bundle.Manifest
	if m.AnchorFit != control.AnchorFitNotMapped || m.SCFAnchorID != "" || m.AnchorFitNote != "" || len(m.ExternalRefs) != 3 {
		t.Errorf("exported manifest = %+v", m)
	}
	ctx, err := tenancy.WithTenant(context.Background(), other)
	if err != nil {
		t.Fatalf("tenant context: %v", err)
	}
	res, err := control.NewStore(app).Upload(ctx, bundle, env.user.String())
	if err != nil {
		t.Fatalf("upload into another organisation: %v", err)
	}
	var fit string
	var anchored bool
	if err := admin.QueryRow(context.Background(),
		`SELECT anchor_fit, scf_anchor_id IS NOT NULL FROM controls WHERE id = $1 AND tenant_id = $2`,
		res.ControlID, other).Scan(&fit, &anchored); err != nil {
		t.Fatalf("read uploaded control: %v", err)
	}
	if fit != control.AnchorFitNotMapped || anchored {
		t.Errorf("uploaded control fit=%q anchored=%v", fit, anchored)
	}
}

// Bulk approve-clear never chooses not mapped yet: a row with no candidates
// stays pending.
func TestApproveClearNeverChoosesNotMapped(t *testing.T) {
	admin := dbtest.NewMigratePool(t)
	app := dbtest.NewAppPool(t)
	cat := seedCatalog(t, admin)
	tenant := freshTenant(t, admin)
	env := decisionServer(t, app, tenant)

	b := stageFixture(t, env.testEnv, cat.framework)
	row := rowByOrgID(t, b, "ORG-HR-01")
	if _, err := admin.Exec(context.Background(),
		`DELETE FROM control_import_candidates WHERE row_id = $1`, row.ID); err != nil {
		t.Fatalf("drop candidates: %v", err)
	}
	// Even an answer for the candidate-less row approves nothing.
	status, raw := doPost(t, env.testEnv, env.bearer, "/v1/controls/imports/"+b.ID+"/approve-clear",
		map[string]any{"answers": []controlimport.ClearAnswer{{RowID: row.ID, SCFID: cat.anchors["mfa"], AnchorFit: "exact"}}})
	if status != http.StatusOK {
		t.Fatalf("approve-clear = %d %s", status, raw)
	}
	var n, pending int
	if err := admin.QueryRow(context.Background(), `
		SELECT (SELECT count(*) FROM controls WHERE tenant_id = $1 AND anchor_fit = 'not_mapped_yet'),
		       (SELECT count(*) FROM control_import_rows WHERE id = $2 AND status = 'pending')`,
		tenant, row.ID).Scan(&n, &pending); err != nil {
		t.Fatalf("read: %v", err)
	}
	if n != 0 || pending != 1 {
		t.Errorf("not-mapped controls = %d, candidate-less row pending = %d; want 0 and 1", n, pending)
	}
}
