//go:build integration

// #3374 — the audited-under report and its CSV over uploaded frameworks: the
// caller's own only, in the current version, with unresolved references
// listed in the CSV.

package frameworkimports_test

import (
	"context"
	"encoding/csv"
	"encoding/json"
	"net/http"
	"slices"
	"strings"
	"testing"

	"github.com/google/uuid"

	"github.com/mgoodric/security-atlas/internal/scfrelease/scfreleasetest"
)

// uploadSheet previews and confirms csvText as name at version, and returns
// the new version's id and the framework's slug.
func (e env) uploadSheet(t *testing.T, tn tenantEnv, name, version, csvText string) (versionID, slug string) {
	t.Helper()
	fields := map[string]string{"name": name, "version": version}
	p := e.upload(t, previewPath, tn.admin, "r.csv", []byte(csvText), fields)
	if p.status != http.StatusOK {
		t.Fatalf("preview: %d %s", p.status, p.raw)
	}
	fields["preview_sha256"], _ = p.body["preview_sha256"].(string)
	added := e.upload(t, confirmPath, tn.admin, "r.csv", []byte(csvText), fields)
	if added.status != http.StatusCreated {
		t.Fatalf("add: %d %s", added.status, added.raw)
	}
	versionID = added.body["framework_version_id"].(string)
	r := e.get(t, "/v1/frameworks/versions/"+versionID+"/requirements", tn.admin)
	return versionID, r.body["framework"].(map[string]any)["slug"].(string)
}

// setTestedUnder replaces the tenant's control's references with one
// tested_under reference per (system, id) pair.
func (e env) setTestedUnder(t *testing.T, tenant string, pairs ...[2]string) {
	t.Helper()
	refs := make([]map[string]string, len(pairs))
	for i, p := range pairs {
		refs[i] = map[string]string{"system": p[0], "kind": "tested_under", "id": p[1]}
	}
	raw, err := json.Marshal(refs)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := e.migrate.Exec(context.Background(),
		`UPDATE controls SET external_refs = $2::jsonb WHERE tenant_id = $1`, tenant, string(raw)); err != nil {
		t.Fatalf("set refs: %v", err)
	}
}

type auditedReport struct {
	Rows []struct {
		Framework        string `json:"framework"`
		FrameworkVersion string `json:"framework_version"`
		RequirementID    string `json:"requirement_id"`
		RequirementCode  string `json:"requirement_code"`
		RequirementTitle string `json:"requirement_title"`
	} `json:"rows"`
	Unresolved []struct {
		System string `json:"system"`
		Code   string `json:"code"`
	} `json:"unresolved_references"`
}

func (e env) audited(t *testing.T, bearer, query string) auditedReport {
	t.Helper()
	res := e.get(t, "/v1/mapping-overlays/audited-under"+query, bearer)
	if res.status != http.StatusOK {
		t.Fatalf("audited-under: %d %s", res.status, res.raw)
	}
	var out auditedReport
	if err := json.Unmarshal([]byte(res.raw), &out); err != nil {
		t.Fatal(err)
	}
	return out
}

// auditedCSV returns the export's records keyed by column, and its raw text.
// The reader refuses a record whose width differs from the header's.
func (e env) auditedCSV(t *testing.T, bearer, query string) ([]map[string]string, string) {
	t.Helper()
	res := e.get(t, "/v1/mapping-overlays/audited-under/export"+query, bearer)
	if res.status != http.StatusOK {
		t.Fatalf("export: %d %s", res.status, res.raw)
	}
	recs, err := csv.NewReader(strings.NewReader(res.raw)).ReadAll()
	if err != nil {
		t.Fatalf("parse export: %v\n%s", err, res.raw)
	}
	if last := recs[0][len(recs[0])-1]; last != "row_type" {
		t.Fatalf("last column = %q; want row_type", last)
	}
	out := make([]map[string]string, 0, len(recs)-1)
	for _, rec := range recs[1:] {
		m := map[string]string{}
		for i, h := range recs[0] {
			m[h] = rec[i]
		}
		out = append(out, m)
	}
	return out, res.raw
}

// summary is "row_type framework version code title", sorted.
func summary(recs []map[string]string) []string {
	out := make([]string, len(recs))
	for i, r := range recs {
		out[i] = strings.Join([]string{r["row_type"], r["framework"], r["framework_version"], r["requirement_code"], r["requirement_title"]}, "|")
	}
	slices.Sort(out)
	return out
}

func TestOwnFramework_AuditedUnderKeepsTenantsApart(t *testing.T) {
	e := newEnv(t)
	scfreleasetest.LoadAB(t, e.migrate)
	a, b := e.tenant(t), e.tenant(t)
	e.control(t, a.id)
	e.control(t, b.id)

	// The same name, slug and codes in both, told apart by their titles.
	name := "Shared Rules " + uuid.NewString()[:8]
	aVersion, slug := e.uploadSheet(t, a, name, "1", "Requirement ID,Name\nA.1,Alpha one\n")
	bVersion, bSlug := e.uploadSheet(t, b, name, "1", "Requirement ID,Name\nA.1,Bravo one\n")
	if slug != bSlug {
		t.Fatalf("slugs differ: %q, %q; the test needs one slug", slug, bSlug)
	}
	// Only B has this one, and A's control names it.
	_, onlyB := e.uploadSheet(t, b, "Bravo Only "+uuid.NewString()[:8], "1", "Requirement ID,Name\nZ.1,Bravo secret\n")
	e.setTestedUnder(t, a.id, [2]string{slug, "A.1"}, [2]string{onlyB, "Z.1"})
	e.setTestedUnder(t, b.id, [2]string{slug, "A.1"}, [2]string{onlyB, "Z.1"})

	aReq := e.browse(t, aVersion, a.admin)["A.1"].id
	bReq := e.browse(t, bVersion, b.admin)["A.1"].id

	got := e.audited(t, a.admin, "")
	if len(got.Rows) != 1 || got.Rows[0].RequirementID != aReq || got.Rows[0].RequirementTitle != "Alpha one" {
		t.Errorf("A's rows = %+v; want its own A.1 only", got.Rows)
	}
	if len(got.Unresolved) != 1 || got.Unresolved[0].System != onlyB || got.Unresolved[0].Code != "Z.1" {
		t.Errorf("A's unresolved = %+v; want the reference to B's framework", got.Unresolved)
	}
	recs, raw := e.auditedCSV(t, a.admin, "")
	want := []string{"gap|" + slug + "|1|A.1|Alpha one", "unresolved|" + onlyB + "||Z.1|"}
	if s := summary(recs); !slices.Equal(s, want) {
		t.Errorf("A's CSV = %v; want %v", s, want)
	}
	if strings.Contains(raw, "Bravo secret") || strings.Contains(raw, "Bravo one") {
		t.Errorf("A's CSV carries B's titles: %s", raw)
	}

	other := e.audited(t, b.admin, "")
	if len(other.Rows) != 2 || len(other.Unresolved) != 0 {
		t.Fatalf("B's report = %+v; want both its own criteria", other)
	}
	for _, r := range other.Rows {
		if r.RequirementID == aReq {
			t.Errorf("B reads A's requirement: %+v", r)
		}
	}
	if other.Rows[1].RequirementID != bReq && other.Rows[0].RequirementID != bReq {
		t.Errorf("B's rows = %+v; want its own A.1 %s", other.Rows, bReq)
	}
}

func TestOwnFramework_AuditedUnderResolvesTheCurrentVersion(t *testing.T) {
	e := newEnv(t)
	scfreleasetest.LoadAB(t, e.migrate)
	a := e.tenant(t)
	e.control(t, a.id)

	name := "Versioned Rules " + uuid.NewString()[:8]
	v1, slug := e.uploadSheet(t, a, name, "1", "Requirement ID,Name\nA.1,One\nA.3,Three\n")
	t.Cleanup(func() {
		if _, err := e.migrate.Exec(context.Background(),
			`DELETE FROM fw_to_scf_overlay_edges WHERE tenant_id = $1`, a.id); err != nil {
			t.Errorf("cleanup overlay edges: %v", err)
		}
	})
	e.setTestedUnder(t, a.id, [2]string{slug, "A.1"}, [2]string{slug, "A.3"})
	if r := e.json(t, overlayPath, a.grc, mapping(slug, "A.1", scfreleasetest.ReleaseB, "IAC-06")); r.status != http.StatusCreated {
		t.Fatalf("map: %d %s", r.status, r.raw)
	}
	before := e.audited(t, a.admin, "?framework="+slug)
	if len(before.Rows) != 1 || before.Rows[0].RequirementCode != "A.3" || before.Rows[0].FrameworkVersion != "1" || len(before.Unresolved) != 0 {
		t.Fatalf("on version 1 = %+v; want the A.3 gap only", before)
	}

	// Version 2 drops A.3, and the mapping stays on version 1.
	v2, _ := e.uploadSheet(t, a, name, "2", "Requirement ID,Name\nA.1,One again\n")
	old, cur := e.browse(t, v1, a.admin)["A.1"].id, e.browse(t, v2, a.admin)["A.1"].id
	after := e.audited(t, a.admin, "?framework="+slug)
	if len(after.Rows) != 1 || after.Rows[0].FrameworkVersion != "2" || after.Rows[0].RequirementID != cur || cur == old {
		t.Errorf("on version 2 rows = %+v; want version 2's A.1 %s", after.Rows, cur)
	}
	if len(after.Unresolved) != 1 || after.Unresolved[0].Code != "A.3" {
		t.Errorf("on version 2 unresolved = %+v; want A.3", after.Unresolved)
	}
	recs, _ := e.auditedCSV(t, a.admin, "?framework="+slug)
	want := []string{"gap|" + slug + "|2|A.1|One again", "unresolved|" + slug + "||A.3|"}
	if s := summary(recs); !slices.Equal(s, want) {
		t.Errorf("CSV = %v; want %v", s, want)
	}
}

// With no gap at all the CSV still lists the unresolved references, filtered
// like the report, with uploaded and organisation-entered text neutralised.
func TestOwnFramework_AuditedUnderCSVListsUnresolvedAndNeutralises(t *testing.T) {
	e := newEnv(t)
	scfreleasetest.LoadAB(t, e.migrate)
	a := e.tenant(t)
	e.control(t, a.id)
	_, slug := e.uploadSheet(t, a, "Formula Rules "+uuid.NewString()[:8], "1", "Requirement ID,Name\nA.1,=1+1\n")

	e.setTestedUnder(t, a.id, [2]string{"=cmd|x", "+A.9"})
	recs, _ := e.auditedCSV(t, a.admin, "")
	if len(recs) != 1 || recs[0]["row_type"] != "unresolved" {
		t.Fatalf("CSV = %v; want the unresolved reference alone", recs)
	}
	for _, col := range []string{"framework", "requirement_code"} {
		if v := recs[0][col]; v == "" || strings.ContainsRune("=+-@", rune(v[0])) {
			t.Errorf("%s cell %q is not neutralised", col, v)
		}
	}
	if recs, _ := e.auditedCSV(t, a.admin, "?framework="+slug); len(recs) != 0 {
		t.Errorf("filtered CSV = %v; want no rows", recs)
	}

	e.setTestedUnder(t, a.id, [2]string{slug, "A.1"})
	recs, _ = e.auditedCSV(t, a.admin, "")
	if len(recs) != 1 || recs[0]["row_type"] != "gap" || !strings.HasSuffix(recs[0]["requirement_title"], "1+1") || strings.HasPrefix(recs[0]["requirement_title"], "=") {
		t.Errorf("CSV = %v; want the A.1 gap with its title neutralised", recs)
	}
}
