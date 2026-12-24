//go:build integration

// #3349 — carrying mappings to a corrected version of an uploaded framework,
// and loading a mapping export back as it is.
package frameworkimports_test

import (
	"context"
	"net/http"
	"slices"
	"strings"
	"testing"

	"github.com/mgoodric/security-atlas/internal/scfrelease/scfreleasetest"
)

const carryPath = overlayPath + "/carry-over"

// addSheet previews and confirms a sheet of "code,title" lines.
func (e env) addSheet(t *testing.T, tn tenantEnv, name, version, rows string) string {
	t.Helper()
	data := []byte("Code,Title\n" + rows)
	fields := map[string]string{"name": name, "version": version}
	p := e.upload(t, previewPath, tn.admin, "r.csv", data, fields)
	if p.status != http.StatusOK {
		t.Fatalf("preview: %d %s", p.status, p.raw)
	}
	fields["preview_sha256"] = p.body["preview_sha256"].(string)
	added := e.upload(t, confirmPath, tn.admin, "r.csv", data, fields)
	if added.status != http.StatusCreated {
		t.Fatalf("add: %d %s", added.status, added.raw)
	}
	return added.body["framework_version_id"].(string)
}

func (e env) load(t *testing.T, bearer, csv string) response {
	t.Helper()
	return e.do(t, http.MethodPost, overlayPath+"/import", bearer, "text/csv", strings.NewReader(csv))
}

func (e env) export(t *testing.T, bearer string) string {
	t.Helper()
	r := e.get(t, overlayPath+"/export", bearer)
	if r.status != http.StatusOK {
		t.Fatalf("export: %d %s", r.status, r.raw)
	}
	return r.raw
}

func (e env) plan(t *testing.T, to, bearer string) map[string]any {
	t.Helper()
	r := e.get(t, carryPath+"?to="+to, bearer)
	if r.status != http.StatusOK {
		t.Fatalf("plan: %d %s", r.status, r.raw)
	}
	p, _ := r.body["carry_over"].(map[string]any)
	return p
}

func ids(items any) []string {
	out := []string{}
	for _, m := range items.([]any) {
		out = append(out, m.(map[string]any)["id"].(string))
	}
	return out
}

func carryBody(p map[string]any, mappingIDs []string) map[string]any {
	return map[string]any{"from": p["from"], "to": p["to"], "digest": p["digest"], "mapping_ids": mappingIDs}
}

// activeOn lists a tenant's active mappings on one version as
// "code anchor relationship strength rationale source".
func (e env) activeOn(t *testing.T, tenant, versionID string) []string {
	t.Helper()
	rows, err := e.migrate.Query(context.Background(), `
		SELECT concat_ws('|', r.code, a.scf_id, o.relationship_type::text, o.strength, o.rationale, o.source_ref)
		  FROM fw_to_scf_overlay_edges o
		  JOIN framework_requirements r ON r.id = o.framework_requirement_id
		  JOIN scf_anchors a ON a.id = o.scf_anchor_id
		 WHERE o.tenant_id = $1 AND r.framework_version_id = $2 AND o.status = 'active'
		 ORDER BY 1`, tenant, versionID)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	out := []string{}
	for rows.Next() {
		var s string
		if err := rows.Scan(&s); err != nil {
			t.Fatal(err)
		}
		out = append(out, s)
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	return out
}

func TestCarryOver_OnlyWhatWasShownAndChosen(t *testing.T) {
	e := newEnv(t)
	scfreleasetest.LoadAB(t, e.migrate)
	a, b := e.tenant(t), e.tenant(t)
	// Both organisations get the same framework slug, versions and codes.
	_, slug := e.privateFramework(t, a, "Carry Rules")
	e.privateFramework(t, b, "Carry Rules")
	v1 := e.addSheet(t, a, "Carry Rules", "2", "A.1,Same\nA.2,Old text\nA.3,Dropped\n")
	bv1 := e.addSheet(t, b, "Carry Rules", "2", "A.1,Same\nA.2,Old text\nA.3,Dropped\n")

	// One mapping by hand, two loaded from a file.
	byHand := mapping(slug, "A.1", scfreleasetest.ReleaseB, "IAC-06")
	byHand["strength"], byHand["rationale"] = 0.6, "=made by hand"
	if r := e.json(t, overlayPath, a.grc, byHand); r.status != http.StatusCreated {
		t.Fatalf("map: %d %s", r.status, r.raw)
	}
	header := "framework,framework_version,requirement_code,scf_release,anchor_code,relationship_type,strength,rationale,source_ref\n"
	if r := e.load(t, a.grc, header+
		slug+",2,A.2,"+scfreleasetest.ReleaseB+",CRY-03,subset_of,0.5,from a file,sheet 1\n"+
		slug+",2,A.3,"+scfreleasetest.ReleaseB+",IAC-06,equal,1,also from a file,sheet 2\n"); r.status != http.StatusCreated {
		t.Fatalf("load: %d %s", r.status, r.raw)
	}
	if r := e.json(t, overlayPath, b.grc, mapping(slug, "A.1", scfreleasetest.ReleaseB, "CRY-03")); r.status != http.StatusCreated {
		t.Fatalf("map as B: %d %s", r.status, r.raw)
	}

	v2 := e.addSheet(t, a, "Carry Rules", "3", "A.1,Same\nA.2,New text\nA.4,Added\n")
	if got := e.activeOn(t, a.id, v2); len(got) != 0 {
		t.Fatalf("the upload itself carried: %v", got)
	}

	p := e.plan(t, v2, a.grc)
	if p["from"] != v1 || p["to"] != v2 {
		t.Fatalf("plan versions: %v", p)
	}
	unchanged := ids(p["unchanged"])
	changed := p["changed"].([]any)
	gone := p["gone"].([]any)
	if len(unchanged) != 1 || len(changed) != 1 || len(gone) != 1 || len(ids(p["already_mapped"])) != 0 {
		t.Fatalf("plan buckets: %v", p)
	}
	ch, gn := changed[0].(map[string]any), gone[0].(map[string]any)
	if ch["code"] != "A.2" || ch["title"] != "Old text" || ch["new_title"] != "New text" || len(ids(ch["mappings"])) != 1 {
		t.Fatalf("changed: %v", ch)
	}
	if gn["code"] != "A.3" || len(ids(gn["mappings"])) != 1 {
		t.Fatalf("gone: %v", gn)
	}
	chosen := append(slices.Clone(unchanged), ids(ch["mappings"])...)

	// Another organisation: nothing of A's, and A's ids are not found.
	if r := e.get(t, carryPath+"?to="+v2, b.admin); r.status != http.StatusNotFound {
		t.Fatalf("B reads A's version: %d %s", r.status, r.raw)
	}
	if r := e.get(t, carryPath+"?to="+bv1+"&from="+v1, b.admin); r.status != http.StatusNotFound {
		t.Fatalf("B reads from A's version: %d %s", r.status, r.raw)
	}
	if r := e.json(t, carryPath, b.admin, carryBody(p, chosen)); r.status != http.StatusNotFound {
		t.Fatalf("B carries A's mappings: %d %s", r.status, r.raw)
	}
	bv2 := e.addSheet(t, b, "Carry Rules", "3", "A.1,Same\nA.2,Old text\n")
	bp := e.plan(t, bv2, b.admin)
	if len(ids(bp["unchanged"])) != 1 || len(bp["changed"].([]any)) != 0 || slices.Contains(chosen, ids(bp["unchanged"])[0]) {
		t.Fatalf("B's plan: %v", bp)
	}
	if r := e.json(t, carryPath, b.admin, carryBody(bp, chosen)); r.status != http.StatusBadRequest {
		t.Fatalf("B names A's mapping ids: %d %s", r.status, r.raw)
	}

	// Refusals that write nothing.
	if r := e.get(t, carryPath+"?to="+v2, a.viewer); r.status != http.StatusForbidden {
		t.Fatalf("viewer plans: %d %s", r.status, r.raw)
	}
	if r := e.json(t, carryPath, a.viewer, carryBody(p, chosen)); r.status != http.StatusForbidden {
		t.Fatalf("viewer carries: %d %s", r.status, r.raw)
	}
	if r := e.get(t, carryPath+"?to="+v1, a.admin); r.status != http.StatusConflict {
		t.Fatalf("onto a superseded version: %d %s", r.status, r.raw)
	}
	gonely := append(slices.Clone(chosen), ids(gn["mappings"])...)
	if r := e.json(t, carryPath, a.admin, carryBody(p, gonely)); r.status != http.StatusBadRequest {
		t.Fatalf("carry a gone requirement: %d %s", r.status, r.raw)
	}
	// A mapping retired after the plan: the plan is stale.
	retired := ids(gn["mappings"])[0]
	if r := e.json(t, overlayPath+"/"+retired+"/retire", a.admin, map[string]any{"reason": "gone"}); r.status != http.StatusOK {
		t.Fatalf("retire: %d %s", r.status, r.raw)
	}
	if r := e.json(t, carryPath, a.admin, carryBody(p, chosen)); r.status != http.StatusConflict || r.body["code"] != "carry_over_changed" {
		t.Fatalf("stale plan: %d %s", r.status, r.raw)
	}
	if got := e.activeOn(t, a.id, v2); len(got) != 0 {
		t.Fatalf("a refusal wrote: %v", got)
	}

	before := e.activeOn(t, a.id, v1)
	p = e.plan(t, v2, a.grc)
	r := e.json(t, carryPath, a.grc, carryBody(p, chosen))
	if r.status != http.StatusCreated || len(r.body["created"].([]any)) != 2 {
		t.Fatalf("carry: %d %s", r.status, r.raw)
	}
	want := []string{
		"A.1|IAC-06|equal|0.6|=made by hand|house review",
		"A.2|CRY-03|subset_of|0.5|from a file|sheet 1",
	}
	if got := e.activeOn(t, a.id, v2); !slices.Equal(got, want) {
		t.Fatalf("carried:\n got %v\nwant %v", got, want)
	}
	if got := e.activeOn(t, a.id, v1); !slices.Equal(got, before) {
		t.Fatalf("the earlier version changed: %v, was %v", got, before)
	}
	for _, id := range ids(r.body["created"]) {
		var from, actor string
		// The same record a catalog version's carry writes (#1803 D4).
		if err := e.migrate.QueryRow(context.Background(), `
			SELECT after->>'carried_from_edge_id', actor FROM fw_to_scf_overlay_edge_audit_log
			 WHERE tenant_id = $1 AND overlay_edge_id = $2 AND action = 'carry_over'`, a.id, id).Scan(&from, &actor); err != nil {
			t.Fatalf("audit row of %s: %v", id, err)
		}
		if !slices.Contains(chosen, from) || actor == "" {
			t.Errorf("audit row of %s: carried_from %q actor %q", id, from, actor)
		}
	}

	// Again: nothing left to add.
	p = e.plan(t, v2, a.grc)
	if len(ids(p["unchanged"])) != 0 || len(ids(p["already_mapped"])) != 2 {
		t.Fatalf("after carrying: %v", p)
	}
	if r := e.json(t, carryPath, a.grc, carryBody(p, chosen)); r.status != http.StatusBadRequest {
		t.Fatalf("carry twice: %d %s", r.status, r.raw)
	}
	// The carried mappings hold the new version, like any other (#3327).
	rm := e.do(t, http.MethodPost, "/v1/frameworks/versions/"+v2+"/removal", a.admin, "", nil)
	if rm.status != http.StatusOK || !strings.Contains(rm.raw, `"custom_mappings"`) {
		t.Fatalf("removal: %d %s", rm.status, rm.raw)
	}
	// A further version takes the newest one that has mappings, names the
	// others that have some, and lets the caller take from one of those.
	v3 := e.addSheet(t, a, "Carry Rules", "4", "A.1,Same\n")
	p = e.plan(t, v3, a.grc)
	if p["from"] != v2 || !slices.Equal(ids(p["sources"]), []string{v2, v1}) {
		t.Fatalf("source of v3: %v", p)
	}
	r = e.get(t, carryPath+"?to="+v3+"&from="+v1, a.grc)
	if r.status != http.StatusOK || r.body["carry_over"].(map[string]any)["from"] != v1 {
		t.Fatalf("chosen source: %d %s", r.status, r.raw)
	}
}

func TestMappingExport_LoadsAgainAsItIs(t *testing.T) {
	e := newEnv(t)
	scfreleasetest.LoadAB(t, e.migrate)
	a := e.tenant(t)
	versionID, slug := e.privateFramework(t, a, "Export Rules")

	kept := mapping(slug, "A.1", scfreleasetest.ReleaseB, "IAC-06")
	kept["rationale"] = "=starts like a formula"
	again := mapping(slug, "A.2", scfreleasetest.ReleaseB, "CRY-03")
	again["rationale"] = "- starts like a list\nsecond line"
	old := mapping(slug, "A.2", scfreleasetest.ReleaseB, "IAC-06")
	edge := map[string]string{}
	for name, m := range map[string]map[string]any{"kept": kept, "again": again, "old": old} {
		r := e.json(t, overlayPath, a.grc, m)
		if r.status != http.StatusCreated {
			t.Fatalf("map %s: %d %s", name, r.status, r.raw)
		}
		edge[name] = r.body["overlay_edge"].(map[string]any)["id"].(string)
	}
	retire := func(name string) {
		if r := e.json(t, overlayPath+"/"+edge[name]+"/retire", a.admin, map[string]any{"reason": "r"}); r.status != http.StatusOK {
			t.Fatalf("retire %s: %d %s", name, r.status, r.raw)
		}
	}
	retire("old")
	want := e.activeOn(t, a.id, versionID)
	file := e.export(t, a.grc)

	// As it is, with everything still there: nothing to add, and no failure.
	r := e.load(t, a.grc, file)
	if r.status != http.StatusOK || r.body["written"] != true || len(r.body["created"].([]any)) != 0 ||
		len(r.body["skipped"].([]any)) != 3 {
		t.Fatalf("reload: %d %s", r.status, r.raw)
	}
	// After a retirement, the same file brings that mapping back, exactly as
	// it was, and does not bring back the row it says is retired.
	retire("kept")
	r = e.load(t, a.grc, file)
	if r.status != http.StatusCreated || len(r.body["created"].([]any)) != 1 || len(r.body["skipped"].([]any)) != 2 {
		t.Fatalf("reload after retire: %d %s", r.status, r.raw)
	}
	if got := e.activeOn(t, a.id, versionID); !slices.Equal(got, want) {
		t.Fatalf("after reload:\n got %v\nwant %v", got, want)
	}
	// A text that itself begins with a quote still matches what is held.
	quoted := mapping(slug, "A.1", scfreleasetest.ReleaseB, "CRY-03")
	quoted["rationale"] = "'=quoted by the author"
	if r := e.json(t, overlayPath, a.grc, quoted); r.status != http.StatusCreated {
		t.Fatalf("map quoted: %d %s", r.status, r.raw)
	}
	file = e.export(t, a.grc)
	if r = e.load(t, a.grc, file); r.status != http.StatusOK {
		t.Fatalf("reload with a quoted text: %d %s", r.status, r.raw)
	}
	// A held pair the catalog also joins is still already held.
	if _, err := e.migrate.Exec(context.Background(), `
		INSERT INTO fw_to_scf_edges (id, framework_requirement_id, scf_anchor_id, relationship_type, strength, source_attribution)
		SELECT gen_random_uuid(), o.framework_requirement_id, o.scf_anchor_id, 'equal', 1.0, 'scf_official'
		  FROM fw_to_scf_overlay_edges o WHERE o.tenant_id = $1 AND o.status = 'active' AND o.rationale = $2`,
		a.id, "'=quoted by the author"); err != nil {
		t.Fatalf("seed catalog edge: %v", err)
	}
	t.Cleanup(func() {
		_, _ = e.migrate.Exec(context.Background(), `DELETE FROM fw_to_scf_edges WHERE framework_requirement_id IN
			(SELECT id FROM framework_requirements WHERE tenant_id = $1)`, a.id)
	})
	if r = e.load(t, a.grc, file); r.status != http.StatusOK {
		t.Fatalf("reload beside a catalog edge: %d %s", r.status, r.raw)
	}
	// A row that differs from what is held is still refused.
	changed := strings.ReplaceAll(file, "same intent", "another intent")
	changed = strings.Replace(changed, "starts like a list", "starts differently", 1)
	if r = e.load(t, a.grc, changed); r.status != http.StatusUnprocessableEntity {
		t.Fatalf("changed row: %d %s", r.status, r.raw)
	}
	// A tenant column and an unknown column are still refused.
	for _, column := range []string{"tenant_id", "colour"} {
		if r = e.load(t, a.grc, strings.Replace(file, "retired_at", column, 1)); r.status != http.StatusBadRequest {
			t.Fatalf("column %s: %d %s", column, r.status, r.raw)
		}
	}
}
