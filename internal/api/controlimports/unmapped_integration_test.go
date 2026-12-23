//go:build integration

// #3215 — the controls not mapped yet: list them, suggest anchors, and
// settle each by picking an anchor or confirming nothing fits.
package controlimports_test

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	"gopkg.in/yaml.v3"

	"github.com/mgoodric/security-atlas/internal/api/authctx"
	"github.com/mgoodric/security-atlas/internal/api/credstore"
	apievidence "github.com/mgoodric/security-atlas/internal/api/evidence"
	"github.com/mgoodric/security-atlas/internal/authz"
	"github.com/mgoodric/security-atlas/internal/control"
	"github.com/mgoodric/security-atlas/internal/controlimport"
	"github.com/mgoodric/security-atlas/internal/dbtest"
	"github.com/mgoodric/security-atlas/internal/evidence/ingest"
	"github.com/mgoodric/security-atlas/internal/tenancy"
)

type unmappedList struct {
	Controls []controlimport.UnmappedControl `json:"controls"`
	Count    int                             `json:"count"`
}

type versionList struct {
	Versions []struct {
		ControlID     string     `json:"control_id"`
		Version       int32      `json:"version"`
		Current       bool       `json:"current"`
		AnchorFit     string     `json:"anchor_fit"`
		AnchorFitNote *string    `json:"anchor_fit_note"`
		SCFID         *string    `json:"scf_id"`
		SCFRelease    *string    `json:"scf_release"`
		UploadedBy    *string    `json:"uploaded_by"`
		UploadedAt    *time.Time `json:"uploaded_at"`
	} `json:"versions"`
}

func getJSON(t *testing.T, env testEnv, path string, dst any) {
	t.Helper()
	body := getBody(t, env, path)
	if err := json.Unmarshal([]byte(body), dst); err != nil {
		t.Fatalf("decode %s: %v; body=%s", path, err, body)
	}
}

func approveNotMapped(t *testing.T, env testEnv, b controlimport.Batch, orgID string) string {
	t.Helper()
	row := rowByOrgID(t, b, orgID)
	status, raw := doPost(t, env, env.bearer, decisionPath(b.ID, row.ID, "approve"), map[string]any{"not_mapped": true})
	if status != http.StatusOK {
		t.Fatalf("approve %s = %d; body=%s", orgID, status, raw)
	}
	return decodeDecision(t, raw).ControlID
}

func TestSettleUnmappedControls(t *testing.T) {
	admin := dbtest.NewMigratePool(t)
	app := dbtest.NewAppPool(t)
	cat := seedCatalog(t, admin)
	tenant := freshTenant(t, admin)
	other := freshTenant(t, admin)
	t.Cleanup(func() {
		for _, table := range []string{"evidence_audit_log", "evidence_records"} {
			_, _ = admin.Exec(context.Background(), `DELETE FROM `+table+` WHERE tenant_id = $1`, tenant)
		}
	})
	env := decisionServer(t, app, tenant)
	otherEnv := decisionServer(t, app, other)

	b := stageFixture(t, env.testEnv, cat.framework)
	mapID := approveNotMapped(t, env.testEnv, b, "ORG-AC-01")
	noneID := approveNotMapped(t, env.testEnv, b, "ORG-HR-01")

	push := fmt.Sprintf(`{"record": {"idempotency_key": "unmapped-3215", "evidence_kind": "manual.attestation.v1",
		"schema_version": "1.0.0", "control_id": %q, "scope": [{"key": "environment", "values": ["prod"]}],
		"observed_at": %q, "result": "pass", "payload": {"tool": "semgrep"},
		"source_attribution": {"actor_type": "service_account", "actor_id": "test"}}}`,
		mapID, time.Now().UTC().Add(-time.Minute).Format(time.RFC3339))
	req := httptest.NewRequest(http.MethodPost, "/v1/evidence:push", strings.NewReader(push))
	req = req.WithContext(authctx.WithCredential(context.Background(), credstore.Credential{ID: "key_3215", TenantID: tenant}))
	rr := httptest.NewRecorder()
	apievidence.NewHTTPHandler(ingest.New(app, anyPayload{}), 0).PushHTTP(rr, req)
	if rr.Code >= 300 {
		t.Fatalf("push evidence = %d %s", rr.Code, rr.Body.String())
	}

	// The list: organisation ID, title, tested-under criteria, count.
	var list unmappedList
	getJSON(t, env.testEnv, "/v1/controls/unmapped", &list)
	if list.Count != 2 || len(list.Controls) != 2 {
		t.Fatalf("list = %+v, want both controls", list)
	}
	first := list.Controls[0]
	if first.ID != mapID || first.OrgControlID != "ORG-AC-01" || first.Title != "MFA for workforce" ||
		len(first.TestedUnder) != 2 || first.TestedUnder[0].Code != "CC6.1" || first.TestedUnder[0].RequirementID == "" {
		t.Errorf("list[0] = %+v", first)
	}

	// Suggestions: the importer's candidates, with how many criteria each reaches.
	var sug controlimport.ControlSuggestions
	getJSON(t, env.testEnv, "/v1/controls/"+mapID+"/anchor-suggestions", &sug)
	imported := rowByOrgID(t, b, "ORG-AC-01").Candidates
	if sug.SCFRelease != cat.scfRelease || len(sug.Candidates) != len(imported) {
		t.Fatalf("suggestions = %+v, want the import's %d candidates", sug, len(imported))
	}
	for i, c := range sug.Candidates {
		if c.SCFID != imported[i].SCFID || c.Source != imported[i].Source || c.Fit() != imported[i].Fit() {
			t.Errorf("candidate %d = %s %s %q, import had %s %s %q", i, c.SCFID, c.Source, c.Fit(),
				imported[i].SCFID, imported[i].Source, imported[i].Fit())
		}
	}

	// Who may not choose: nobody without the role, no machine, no other tenant.
	mapPath, noFitPath := "/v1/controls/"+mapID+"/anchor", "/v1/controls/"+noneID+"/no-fit"
	mapBody := map[string]any{"scf_id": cat.anchors["mfa"], "scf_release": cat.scfRelease, "anchor_fit": "exact"}
	noFitBody := map[string]any{"note": "a lunch is not a security control"}
	refused := map[string]string{
		"viewer":        env.viewer,
		"auditor":       personBearer(t, admin, env.srv, tenant, authz.RoleAuditor),
		"control_owner": personBearer(t, admin, env.srv, tenant, authz.RoleControlOwner),
		"machine":       env.machine,
		"no user":       env.nouser,
	}
	for name, bearer := range refused {
		for path, body := range map[string]map[string]any{mapPath: mapBody, noFitPath: noFitBody} {
			if status, raw := doPost(t, env.testEnv, bearer, path, body); status != http.StatusForbidden {
				t.Errorf("%s POST %s = %d %s, want 403", name, path, status, raw)
			}
		}
	}
	for path, body := range map[string]map[string]any{mapPath: mapBody, noFitPath: noFitBody} {
		if status, raw := doPost(t, otherEnv.testEnv, otherEnv.bearer, path, body); status != http.StatusNotFound {
			t.Errorf("other tenant POST %s = %d %s, want 404", path, status, raw)
		}
	}
	for _, p := range []string{"/anchor-suggestions", "/versions"} {
		if status, raw := doGet(t, otherEnv.testEnv, "/v1/controls/"+mapID+p); status != http.StatusNotFound {
			t.Errorf("other tenant GET %s = %d %s, want 404", p, status, raw)
		}
	}

	// Bad input is refused and writes nothing.
	for _, tc := range []struct {
		path string
		body map[string]any
	}{
		{mapPath, map[string]any{"scf_id": cat.anchors["mfa"], "anchor_fit": "exact"}},
		{mapPath, map[string]any{"scf_id": "NOPE-99", "scf_release": cat.scfRelease, "anchor_fit": "exact"}},
		// No fit is assumed, and a partial one needs its note.
		{mapPath, map[string]any{"scf_id": cat.anchors["mfa"], "scf_release": cat.scfRelease}},
		{mapPath, map[string]any{"scf_id": cat.anchors["mfa"], "scf_release": cat.scfRelease, "anchor_fit": "none"}},
		{mapPath, map[string]any{"scf_id": cat.anchors["mfa"], "scf_release": cat.scfRelease, "anchor_fit": "partial"}},
		{mapPath, map[string]any{"scf_id": cat.anchors["mfa"], "scf_release": cat.scfRelease, "anchor_fit": "partial", "anchor_fit_note": "  "}},
		{noFitPath, map[string]any{"note": "   "}},
		{noFitPath, map[string]any{"note": strings.Repeat("x", 2001)}},
	} {
		if status, raw := doPost(t, env.testEnv, env.bearer, tc.path, tc.body); status != http.StatusBadRequest {
			t.Errorf("POST %s %v = %d %s, want 400", tc.path, tc.body, status, raw)
		}
	}

	// Pick an anchor.
	status, raw := doPost(t, env.testEnv, env.bearer, mapPath, mapBody)
	if status != http.StatusOK {
		t.Fatalf("map = %d %s", status, raw)
	}
	var mapped control.SettleResult
	if err := json.Unmarshal(raw, &mapped); err != nil {
		t.Fatalf("decode: %v", err)
	}
	if mapped.SupersededID.String() != mapID || mapped.Version != 2 || mapped.AnchorFit != "exact" ||
		mapped.SCFID != cat.anchors["mfa"] || mapped.SCFRelease != cat.scfRelease {
		t.Errorf("mapped = %+v", mapped)
	}
	// Confirm nothing fits.
	status, raw = doPost(t, env.testEnv, env.bearer, noFitPath, noFitBody)
	if status != http.StatusOK {
		t.Fatalf("no-fit = %d %s", status, raw)
	}
	var settled control.SettleResult
	if err := json.Unmarshal(raw, &settled); err != nil {
		t.Fatalf("decode: %v", err)
	}
	if settled.AnchorFit != "none" || settled.SCFID != "" || settled.Version != 2 {
		t.Errorf("no-fit = %+v", settled)
	}

	// Both left the list; a second choice on the old version is refused.
	if raw := getBody(t, env.testEnv, "/v1/controls/unmapped"); !strings.Contains(raw, `"controls":[]`) {
		t.Errorf("list after = %s, want an empty array", raw)
	}
	if status, raw = doPost(t, env.testEnv, env.bearer, mapPath, mapBody); status != http.StatusConflict {
		t.Errorf("second choice = %d %s, want 409", status, raw)
	}
	if status, raw = doPost(t, env.testEnv, env.bearer, "/v1/controls/"+settled.ControlID.String()+"/no-fit", noFitBody); status != http.StatusConflict {
		t.Errorf("no-fit twice = %d %s, want 409", status, raw)
	}

	// New framework coverage on the new version.
	cov := getBody(t, env.testEnv, "/v1/controls/"+mapped.ControlID.String()+"/coverage")
	if !strings.Contains(cov, `"CC6.1"`) || !strings.Contains(cov, `"anchor":{`) {
		t.Errorf("coverage = %s, want CC6.1 reached", cov)
	}

	// Version history: the change, who and when; the evidence is reachable.
	var versions versionList
	getJSON(t, env.testEnv, "/v1/controls/"+mapped.ControlID.String()+"/versions", &versions)
	if len(versions.Versions) != 2 {
		t.Fatalf("versions = %+v", versions)
	}
	now, before := versions.Versions[0], versions.Versions[1]
	if !now.Current || now.Version != 2 || now.SCFID == nil || *now.SCFID != cat.anchors["mfa"] ||
		now.SCFRelease == nil || *now.SCFRelease != cat.scfRelease ||
		now.UploadedBy == nil || *now.UploadedBy != env.user.String() || now.UploadedAt == nil {
		t.Errorf("current version = %+v", now)
	}
	if before.Current || before.ControlID != mapID || before.AnchorFit != control.AnchorFitNotMapped {
		t.Errorf("previous version = %+v", before)
	}
	if ev := getBody(t, env.testEnv, "/v1/evidence?control_id="+before.ControlID); !strings.Contains(ev, `"result":"pass"`) {
		t.Errorf("evidence of the previous version = %s", ev)
	}
	getJSON(t, env.testEnv, "/v1/controls/"+settled.ControlID.String()+"/versions", &versions)
	if v := versions.Versions[0]; v.AnchorFit != "none" || v.AnchorFitNote == nil ||
		*v.AnchorFitNote != noFitBody["note"] || v.SCFID != nil {
		t.Errorf("no-fit version = %+v", v)
	}

	// The downloaded bundle says what was chosen and re-uploads as a no-op.
	ctx, err := tenancy.WithTenant(context.Background(), tenant)
	if err != nil {
		t.Fatalf("tenant context: %v", err)
	}
	store := control.NewStore(app)
	for id, want := range map[uuid.UUID]control.Manifest{
		mapped.ControlID:  {SCFAnchorID: cat.anchors["mfa"], SCFRelease: cat.scfRelease, AnchorFit: "exact"},
		settled.ControlID: {AnchorFit: "none", AnchorFitNote: "a lunch is not a security control"},
	} {
		_, yamlBytes, err := store.BundleManifest(ctx, id)
		if err != nil {
			t.Fatalf("bundle: %v", err)
		}
		bundle, err := control.FinalizeBundleForHTTP(yamlBytes)
		if err != nil {
			t.Fatalf("downloaded bundle: %v\n%s", err, yamlBytes)
		}
		m := bundle.Manifest
		if m.SCFAnchorID != want.SCFAnchorID || m.SCFRelease != want.SCFRelease ||
			m.AnchorFit != want.AnchorFit || m.AnchorFitNote != want.AnchorFitNote || len(m.ExternalRefs) == 0 {
			t.Errorf("manifest = %s", yamlBytes)
		}
		res, err := store.Upload(ctx, bundle, env.user.String())
		if err != nil || res.ControlID != id || res.Version != 2 {
			t.Errorf("re-upload = %+v, %v; want a no-op", res, err)
		}
	}

	// A later prose edit does not take over who made the mapping.
	_, yamlBytes, err := store.BundleManifest(ctx, mapped.ControlID)
	if err != nil {
		t.Fatalf("bundle: %v", err)
	}
	var doc map[string]any
	if err := yaml.Unmarshal(yamlBytes, &doc); err != nil {
		t.Fatalf("parse bundle: %v", err)
	}
	doc["description"] = "reworded"
	reworded, err := yaml.Marshal(doc)
	if err != nil {
		t.Fatalf("write bundle: %v", err)
	}
	edited, err := control.FinalizeBundleForHTTP(reworded)
	if err != nil {
		t.Fatalf("edit bundle: %v", err)
	}
	if res, err := store.Upload(ctx, edited, "someone-else"); err != nil || !res.UpdatedInPlace {
		t.Fatalf("in-place edit = %+v, %v", res, err)
	}
	getJSON(t, env.testEnv, "/v1/controls/"+mapped.ControlID.String()+"/versions", &versions)
	if v := versions.Versions[0]; v.UploadedBy == nil || *v.UploadedBy != env.user.String() {
		t.Errorf("uploader after in-place edit = %+v, want %s", v.UploadedBy, env.user)
	}

	// A hand-written control with no tested-under criteria: the page reads
	// arrays, never null.
	lunch, err := control.FinalizeBundleForHTTP([]byte(`bundle_schema_version: "1"
bundle_id: ac-07-3215
title: "Annual ethics lunch"
anchor_fit: not_mapped_yet
implementation_type: manual_attested
`))
	if err != nil {
		t.Fatalf("bundle without criteria: %v", err)
	}
	res, err := store.Upload(ctx, lunch, env.user.String())
	if err != nil {
		t.Fatalf("upload: %v", err)
	}
	if raw := getBody(t, env.testEnv, "/v1/controls/unmapped"); !strings.Contains(raw, `"tested_under":[]`) {
		t.Errorf("list = %s, want an empty tested_under array", raw)
	}
	raw2 := getBody(t, env.testEnv, "/v1/controls/"+res.ControlID.String()+"/anchor-suggestions")
	if !strings.Contains(raw2, `"tested_under":[]`) || strings.Contains(raw2, `"candidates":null`) ||
		strings.Contains(raw2, `"reaches":null`) {
		t.Errorf("suggestions = %s, want arrays", raw2)
	}
}

// Two people settling one control: one wins, the other is told.
func TestSettleUnmappedControlRace(t *testing.T) {
	admin := dbtest.NewMigratePool(t)
	app := dbtest.NewAppPool(t)
	cat := seedCatalog(t, admin)
	tenant := freshTenant(t, admin)
	env := decisionServer(t, app, tenant)
	b := stageFixture(t, env.testEnv, cat.framework)
	id := approveNotMapped(t, env.testEnv, b, "ORG-AC-01")

	posts := []struct {
		path string
		body map[string]any
	}{
		{"/v1/controls/" + id + "/anchor", map[string]any{"scf_id": cat.anchors["mfa"], "scf_release": cat.scfRelease, "anchor_fit": "exact"}},
		{"/v1/controls/" + id + "/no-fit", map[string]any{"note": "no fit"}},
	}
	statuses := make([]int, len(posts))
	var wg sync.WaitGroup
	for i, p := range posts {
		wg.Add(1)
		go func() {
			defer wg.Done()
			statuses[i], _ = doPost(t, env.testEnv, env.bearer, p.path, p.body)
		}()
	}
	wg.Wait()
	if statuses[0]+statuses[1] != http.StatusOK+http.StatusConflict {
		t.Errorf("statuses = %v, want one 200 and one 409", statuses)
	}
	var n int
	if err := admin.QueryRow(context.Background(),
		`SELECT count(*) FROM controls WHERE tenant_id = $1`, tenant).Scan(&n); err != nil || n != 2 {
		t.Errorf("control rows = %d, %v; want the original and one revision", n, err)
	}
}
