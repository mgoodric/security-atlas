//go:build integration

// #3220 — mapping an organisation's own requirements to SCF. The mappings are
// overlay edges; this covers them on an uploaded framework: coverage by the
// same rules as a bundled one, several anchors and retire, file import, tenant
// isolation, and what an SCF release change leaves behind.
package frameworkimports_test

import (
	"context"
	"encoding/json"
	"net/http"
	"net/url"
	"strings"
	"testing"

	"github.com/google/uuid"

	"github.com/mgoodric/security-atlas/internal/api/scfimport"
	"github.com/mgoodric/security-atlas/internal/scfrelease/scfreleasetest"
)

const overlayPath = "/v1/mapping-overlays"

func (e env) json(t *testing.T, path, bearer string, payload any) response {
	t.Helper()
	raw, err := json.Marshal(payload)
	if err != nil {
		t.Fatal(err)
	}
	return e.do(t, http.MethodPost, path, bearer, "application/json", strings.NewReader(string(raw)))
}

type requirement struct {
	id                 string
	mapped, needsRemap bool
}

// browse reads a version's requirements by code.
func (e env) browse(t *testing.T, versionID, bearer string) map[string]requirement {
	t.Helper()
	r := e.get(t, "/v1/frameworks/versions/"+versionID+"/requirements", bearer)
	if r.status != http.StatusOK {
		t.Fatalf("browse: %d %s", r.status, r.raw)
	}
	out := map[string]requirement{}
	for _, item := range r.body["requirements"].([]any) {
		m := item.(map[string]any)
		out[m["code"].(string)] = requirement{id: m["id"].(string), mapped: m["mapped"].(bool), needsRemap: m["needs_remap"].(bool)}
	}
	return out
}

func mapping(slug, code, release, anchor string) map[string]any {
	return map[string]any{
		"framework": slug, "requirement_code": code, "scf_release": release, "anchor_code": anchor,
		"relationship_type": "equal", "strength": 1, "rationale": "same intent", "source_ref": "house review",
	}
}

// privateFramework uploads sheet and returns its version id and slug. The
// overlay edges go before the tenant cleanup: an active one refuses its
// requirement's delete (#2240).
func (e env) privateFramework(t *testing.T, tn tenantEnv, name string) (versionID, slug string) {
	t.Helper()
	added := e.add(t, tn.admin, name, "1")
	if added.status != http.StatusCreated {
		t.Fatalf("add: %d %s", added.status, added.raw)
	}
	versionID = added.body["framework_version_id"].(string)
	t.Cleanup(func() {
		if _, err := e.migrate.Exec(context.Background(),
			`DELETE FROM fw_to_scf_overlay_edges WHERE tenant_id = $1`, tn.id); err != nil {
			t.Errorf("cleanup overlay edges: %v", err)
		}
	})
	r := e.get(t, "/v1/frameworks/versions/"+versionID+"/requirements", tn.admin)
	return versionID, r.body["framework"].(map[string]any)["slug"].(string)
}

// control seeds an evaluated control on release B's IAC-06, with a scope cell.
func (e env) control(t *testing.T, tenant string) {
	t.Helper()
	ctx := context.Background()
	id := uuid.New()
	exec := func(sql string, args ...any) {
		t.Helper()
		if _, err := e.migrate.Exec(ctx, sql, args...); err != nil {
			t.Fatalf("seed control: %v", err)
		}
	}
	exec(`INSERT INTO controls (
			id, tenant_id, bundle_id, version, scf_id, scf_anchor_id, title, description,
			control_family, implementation_type, owner_role, lifecycle_state, applicability_expr,
			evidence_queries, manual_evidence_schema, linked_policy_ids, freshness_class,
			bundle_manifest_yaml, bundle_manifest_hash, bundle_uploaded_at, bundle_uploaded_by)
		SELECT $1, $2, $3, 1, a.scf_id, a.id, 'MFA', '', 'iac', 'automated', 'security', 'active', '',
			'[]'::jsonb, NULL, ARRAY[]::TEXT[], NULL, '', '', now(), 'test'
		FROM scf_anchors a JOIN framework_versions fv ON fv.id = a.framework_version_id
		WHERE fv.version = $4 AND a.scf_id = 'IAC-06'`,
		id, tenant, "map-"+id.String(), scfreleasetest.ReleaseB)
	exec(`INSERT INTO control_evaluations (id, tenant_id, control_id, scope_cell_id, eval_run_id,
			evaluated_at, result, freshness_status, evidence_count_in_window, trigger)
		VALUES ($1, $2, $3, NULL, $4, now(), 'pass', 'fresh', 1, 'manual')`, uuid.New(), tenant, id, uuid.New())
	exec(`INSERT INTO scope_cells (id, tenant_id, label, dimensions, dimensions_hash)
		VALUES ($1, $2, 'all', '{"env":"prod"}'::jsonb, encode(digest('{"env":"prod"}', 'sha256'), 'hex'))`,
		uuid.New(), tenant)
}

// activate gives a version an activated scope, which coverage strength needs.
func (e env) activate(t *testing.T, tenant string, versionID any) {
	t.Helper()
	ctx := context.Background()
	id := uuid.New()
	if _, err := e.migrate.Exec(ctx, `
		INSERT INTO framework_scopes (id, tenant_id, framework_version_id, name, predicate, predicate_hash, state)
		VALUES ($1, $2, $3, 'all', '{"op":"true"}'::jsonb, 'h0', 'draft')`, id, tenant, versionID); err != nil {
		t.Fatalf("seed framework scope: %v", err)
	}
	if _, err := e.migrate.Exec(ctx,
		`UPDATE framework_scopes SET state = 'activated', effective_from = now() WHERE id = $1`, id); err != nil {
		t.Fatalf("activate framework scope: %v", err)
	}
	t.Cleanup(func() {
		_, _ = e.migrate.Exec(context.Background(), `DELETE FROM framework_scopes WHERE id = $1`, id)
	})
}

func (e env) coverage(t *testing.T, requirementID, bearer string) map[string]any {
	t.Helper()
	r := e.get(t, "/v1/requirements/"+requirementID+"/coverage", bearer)
	if r.status != http.StatusOK {
		t.Fatalf("coverage: %d %s", r.status, r.raw)
	}
	return r.body
}

func TestPrivateMapping_CoversLikeABundledRequirement(t *testing.T) {
	e := newEnv(t)
	scfreleasetest.LoadAB(t, e.migrate)
	a, b := e.tenant(t), e.tenant(t)
	e.control(t, a.id)
	versionID, slug := e.privateFramework(t, a, "House Rules")
	e.activate(t, a.id, versionID)

	// A bundled requirement mapped to the same anchor, as the comparison.
	_, _, bundledVersion := e.bundled(t)
	reqID := uuid.New()
	ctx := context.Background()
	if _, err := e.migrate.Exec(ctx, `INSERT INTO framework_requirements (id, framework_version_id, code, title)
		VALUES ($1, $2, 'B.1', 'Bundled')`, reqID, bundledVersion); err != nil {
		t.Fatal(err)
	}
	if _, err := e.migrate.Exec(ctx, `
		INSERT INTO fw_to_scf_edges (id, framework_requirement_id, scf_anchor_id, relationship_type, strength, source_attribution)
		SELECT $1, $2, a.id, 'equal', 1.0, 'scf_official'
		FROM scf_anchors a JOIN framework_versions fv ON fv.id = a.framework_version_id
		WHERE fv.version = $3 AND a.scf_id = 'IAC-06'`, uuid.New(), reqID, scfreleasetest.ReleaseB); err != nil {
		t.Fatal(err)
	}
	e.activate(t, a.id, bundledVersion)

	before := e.browse(t, versionID, a.admin)
	if before["A.1"].mapped || before["A.1"].needsRemap {
		t.Fatalf("before mapping: %+v", before["A.1"])
	}
	id := before["A.1"].id

	made := e.json(t, overlayPath, a.grc, mapping(slug, "A.1", scfreleasetest.ReleaseB, "IAC-06"))
	if made.status != http.StatusCreated {
		t.Fatalf("map: %d %s", made.status, made.raw)
	}
	first := made.body["overlay_edge"].(map[string]any)["id"].(string)

	after := e.browse(t, versionID, a.admin)
	if !after["A.1"].mapped || after["A.2"].mapped {
		t.Fatalf("after mapping: %+v", after)
	}
	own, bundled := e.coverage(t, id, a.admin), e.coverage(t, reqID.String(), a.admin)
	if own["coverage_strength"] != bundled["coverage_strength"] || own["confidence_band"] != bundled["confidence_band"] {
		t.Fatalf("own %v/%v; bundled %v/%v", own["coverage_strength"], own["confidence_band"], bundled["coverage_strength"], bundled["confidence_band"])
	}
	if own["coverage_strength"].(float64) <= 0 || len(own["controls"].([]any)) != 1 {
		t.Fatalf("own coverage: %v", own)
	}
	if fw := own["framework"].(map[string]any); fw["slug"] != slug || fw["organisation_owned"] != true {
		t.Fatalf("framework: %v", fw)
	}
	if fw := bundled["framework"].(map[string]any); fw["organisation_owned"] != false {
		t.Fatalf("bundled framework: %v", fw)
	}
	// Mapped but not covered is not "Not mapped".
	if r := e.json(t, overlayPath, a.grc, mapping(slug, "A.2", scfreleasetest.ReleaseB, "CRY-03")); r.status != http.StatusCreated {
		t.Fatalf("map A.2: %d %s", r.status, r.raw)
	}
	uncovered := e.coverage(t, before["A.2"].id, a.admin)
	if !e.browse(t, versionID, a.admin)["A.2"].mapped || uncovered["coverage_strength"].(float64) != 0 || len(uncovered["anchors"].([]any)) != 1 {
		t.Fatalf("mapped, not covered: %v", uncovered)
	}

	// Several anchors, then retire.
	second := e.json(t, overlayPath, a.grc, mapping(slug, "A.1", scfreleasetest.ReleaseB, "CRY-03"))
	if second.status != http.StatusCreated {
		t.Fatalf("second anchor: %d %s", second.status, second.raw)
	}
	if n := len(e.coverage(t, id, a.admin)["anchors"].([]any)); n != 2 {
		t.Fatalf("anchors: %d", n)
	}
	for _, edge := range []string{first, second.body["overlay_edge"].(map[string]any)["id"].(string)} {
		if r := e.json(t, overlayPath+"/"+edge+"/retire", a.grc, map[string]string{"reason": "wrong"}); r.status != http.StatusOK {
			t.Fatalf("retire: %d %s", r.status, r.raw)
		}
	}
	if r := e.browse(t, versionID, a.admin)["A.1"]; r.mapped || r.needsRemap {
		t.Fatalf("after retire: %+v", r)
	}
	if n := e.count(t, a.id, "fw_to_scf_overlay_edge_audit_log"); n != 5 {
		t.Fatalf("audit rows: %d", n)
	}
	// Tenant B has none of it.
	if n := e.count(t, b.id, "fw_to_scf_overlay_edges"); n != 0 {
		t.Fatalf("tenant B edges: %d", n)
	}
}

func TestPrivateMapping_ImportAndTenantIsolation(t *testing.T) {
	e := newEnv(t)
	scfreleasetest.LoadAB(t, e.migrate)
	a, b := e.tenant(t), e.tenant(t)
	versionID, slug := e.privateFramework(t, a, "House Rules")

	file := []byte("framework,requirement_code,scf_release,anchor_code,relationship_type,strength,rationale,source_ref\n" +
		slug + ",A.1," + scfreleasetest.ReleaseB + ",IAC-06,equal,1,r,s\n" +
		slug + ",A.2," + scfreleasetest.ReleaseB + ",CRY-03,subset_of,0.5,r,s\n")

	// B names A's slug and gets nothing, by every route.
	if r := e.json(t, overlayPath, b.admin, mapping(slug, "A.1", scfreleasetest.ReleaseB, "IAC-06")); r.status != http.StatusUnprocessableEntity {
		t.Fatalf("B create: %d %s", r.status, r.raw)
	}
	if r := e.do(t, http.MethodPost, overlayPath+"/import", b.admin, "text/csv", strings.NewReader(string(file))); r.status != http.StatusUnprocessableEntity || r.body["written"] != false {
		t.Fatalf("B import: %d %s", r.status, r.raw)
	}

	imported := e.do(t, http.MethodPost, overlayPath+"/import", a.grc, "text/csv", strings.NewReader(string(file)))
	if imported.status != http.StatusCreated || len(imported.body["created"].([]any)) != 2 {
		t.Fatalf("A import: %d %s", imported.status, imported.raw)
	}
	edge := imported.body["created"].([]any)[0].(map[string]any)["overlay_edge"].(map[string]any)["id"].(string)
	got := e.browse(t, versionID, a.admin)
	if !got["A.1"].mapped || !got["A.2"].mapped {
		t.Fatalf("A after import: %+v", got)
	}

	if r := e.get(t, overlayPath+"?framework="+slug, b.admin); r.body["count"] != float64(0) {
		t.Fatalf("B list: %s", r.raw)
	}
	if r := e.json(t, overlayPath+"/"+edge+"/retire", b.admin, map[string]string{"reason": "x"}); r.status != http.StatusNotFound {
		t.Fatalf("B retire: %d %s", r.status, r.raw)
	}
	if r := e.get(t, "/v1/requirements/"+got["A.1"].id+"/coverage", b.admin); r.status != http.StatusNotFound {
		t.Fatalf("B coverage: %d %s", r.status, r.raw)
	}
}

func TestPrivateMapping_SCFReleaseChange(t *testing.T) {
	e := newEnv(t)
	scfreleasetest.LoadAB(t, e.migrate)
	a := e.tenant(t)
	versionID, slug := e.privateFramework(t, a, "House Rules")

	// Both mappings sit on the older release: IAC-06 keeps its code and title
	// in the current one, GOV-01 is retitled.
	for code, anchor := range map[string]string{"A.1": "IAC-06", "A.2": "GOV-01"} {
		if r := e.json(t, overlayPath, a.grc, mapping(slug, code, scfreleasetest.ReleaseA, anchor)); r.status != http.StatusCreated {
			t.Fatalf("map %s: %d %s", code, r.status, r.raw)
		}
	}
	before := e.browse(t, versionID, a.admin)
	for _, code := range []string{"A.1", "A.2"} {
		if before[code].mapped || !before[code].needsRemap {
			t.Fatalf("%s before carry: %+v", code, before[code])
		}
	}

	report, err := scfimport.QueueOverlayRemapProposals(context.Background(), e.migrate)
	if err != nil || len(report.Failed) != 0 {
		t.Fatalf("queue: %v %+v", err, report.Failed)
	}

	after := e.browse(t, versionID, a.admin)
	if !after["A.1"].mapped || after["A.1"].needsRemap {
		t.Fatalf("carried: %+v", after["A.1"])
	}
	if after["A.2"].mapped || !after["A.2"].needsRemap {
		t.Fatalf("not carried: %+v", after["A.2"])
	}
	var carried int
	if err := e.migrate.QueryRow(context.Background(), `
		SELECT count(*) FROM fw_to_scf_overlay_edge_audit_log WHERE tenant_id = $1 AND actor LIKE 'system%'`, a.id).Scan(&carried); err != nil {
		t.Fatal(err)
	}
	if carried == 0 {
		t.Fatal("the carry wrote no audit row")
	}
}

// A long or non-ASCII name makes a long or non-ASCII slug. Its mappings are
// still listed and retired, and one left behind is still flagged.
func TestPrivateMapping_LongAndNonASCIINames(t *testing.T) {
	e := newEnv(t)
	scfreleasetest.LoadAB(t, e.migrate)
	for label, name := range map[string]string{
		"200 characters": strings.Repeat("a", 200),
		"non-ASCII":      "Exigences de sécurité",
	} {
		t.Run(label, func(t *testing.T) {
			a := e.tenant(t)
			versionID, slug := e.privateFramework(t, a, name)
			if r := e.json(t, overlayPath, a.grc, mapping(slug, "A.2", scfreleasetest.ReleaseA, "GOV-01")); r.status != http.StatusCreated {
				t.Fatalf("map: %d %s", r.status, r.raw)
			}
			if got := e.browse(t, versionID, a.admin)["A.2"]; !got.needsRemap {
				t.Fatalf("not flagged: %+v", got)
			}
			q := url.Values{"framework": {slug}, "requirement": {"A.2"}, "status": {"active"}}
			list := e.get(t, overlayPath+"?"+q.Encode(), a.admin)
			edges, _ := list.body["overlay_edges"].([]any)
			if list.status != http.StatusOK || len(edges) != 1 {
				t.Fatalf("list: %d %s", list.status, list.raw)
			}
			id := edges[0].(map[string]any)["id"].(string)
			if r := e.json(t, overlayPath+"/"+id+"/retire", a.grc, map[string]any{"reason": "gone"}); r.status != http.StatusOK {
				t.Fatalf("retire: %d %s", r.status, r.raw)
			}
			if got := e.browse(t, versionID, a.admin)["A.2"]; got.needsRemap {
				t.Fatalf("still flagged after retire: %+v", got)
			}
		})
	}
}
