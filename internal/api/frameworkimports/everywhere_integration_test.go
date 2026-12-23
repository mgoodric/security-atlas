//go:build integration

// #3221 — an organisation's own framework wherever a framework is chosen.
// Two tenants add a framework with the same name; every surface shows each
// only its own.
package frameworkimports_test

import (
	"context"
	"encoding/json"
	"net/http"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/mgoodric/security-atlas/internal/db/dbx"
	"github.com/mgoodric/security-atlas/internal/dbtest"
	"github.com/mgoodric/security-atlas/internal/frameworkscope"
	"github.com/mgoodric/security-atlas/internal/scfrelease/scfreleasetest"
	"github.com/mgoodric/security-atlas/internal/tenancy"

	"github.com/jackc/pgx/v5/pgtype"
)

// rowFor finds, anywhere in a decoded response, the object describing the
// framework version.
func rowFor(v any, versionID string) map[string]any {
	switch x := v.(type) {
	case map[string]any:
		if x["framework_version_id"] == versionID {
			return x
		}
		for _, child := range x {
			if r := rowFor(child, versionID); r != nil {
				return r
			}
		}
	case []any:
		for _, child := range x {
			if r := rowFor(child, versionID); r != nil {
				return r
			}
		}
	}
	return nil
}

func (e env) controlID(t *testing.T, tenant string) string {
	t.Helper()
	var id string
	if err := e.migrate.QueryRow(context.Background(),
		`SELECT id::text FROM controls WHERE tenant_id = $1`, tenant).Scan(&id); err != nil {
		t.Fatalf("read control: %v", err)
	}
	return id
}

func TestOwnFramework_UsableWhereverAFrameworkIsChosen(t *testing.T) {
	e := newEnv(t)
	scfreleasetest.LoadAB(t, e.migrate)

	type org struct {
		tenantEnv
		versionID, slug, controlID string
		requirements               map[string]requirement
	}
	orgs := make([]*org, 2)
	for i := range orgs {
		o := &org{tenantEnv: e.tenant(t)}
		e.control(t, o.id)
		o.versionID, o.slug = e.privateFramework(t, o.tenantEnv, "House Rules")
		o.controlID = e.controlID(t, o.id)
		o.requirements = e.browse(t, o.versionID, o.admin)
		if _, err := e.migrate.Exec(context.Background(), `UPDATE controls SET external_refs = $2::jsonb WHERE tenant_id = $1`,
			o.id, `[{"system":"org-house-rules","kind":"tested_under","id":"A.2"},
			        {"system":"org-house-rules","kind":"tested_under","id":"Z.9"}]`); err != nil {
			t.Fatalf("seed tested-under refs: %v", err)
		}
		orgs[i] = o
	}
	a, b := orgs[0], orgs[1]
	// Board reporting is a module, off by default.
	for _, o := range orgs {
		if _, err := e.migrate.Exec(context.Background(), `
			INSERT INTO feature_flags (tenant_id, flag_key, enabled, category)
			VALUES ($1, 'board.reporting', true, 'board')
			ON CONFLICT (tenant_id, flag_key) DO UPDATE SET enabled = true`, o.id); err != nil {
			t.Fatalf("enable board reporting: %v", err)
		}
		t.Cleanup(func() {
			_, _ = e.migrate.Exec(context.Background(), `DELETE FROM feature_flags WHERE tenant_id = $1`, o.id)
		})
	}
	if a.slug != b.slug {
		t.Fatalf("slugs differ: %q %q", a.slug, b.slug)
	}

	// Framework scope. A excludes nothing yet B's must stay invisible to it.
	scopes := frameworkscope.NewStore(e.app)
	for _, o := range orgs {
		ctx := dbtest.WithTenantCtx(t, o.id)
		sc, err := scopes.Create(ctx, frameworkscope.CreateRequest{
			FrameworkVersionID: uuid.MustParse(o.versionID), Name: "all",
			Predicate: []byte(`{"op":"true"}`), Actor: "tester",
		})
		if err != nil {
			t.Fatalf("create scope: %v", err)
		}
		if _, err := scopes.Submit(ctx, sc.ID, "tester", "tester"); err != nil {
			t.Fatalf("submit: %v", err)
		}
		if _, err := scopes.Approve(ctx, frameworkscope.ApproveRequest{ID: sc.ID, ApproverUserID: uuid.NewString(), Actor: "approver"}); err != nil {
			t.Fatalf("approve: %v", err)
		}
		if _, err := scopes.Activate(ctx, sc.ID, "tester", time.Now().UTC().Add(-time.Hour)); err != nil {
			t.Fatalf("activate: %v", err)
		}
		t.Cleanup(func() {
			_, _ = e.migrate.Exec(context.Background(), `DELETE FROM framework_scopes WHERE id = $1`, sc.ID)
		})
	}

	posture := func(o *org) float64 {
		t.Helper()
		res := e.get(t, "/v1/frameworks/posture", o.admin)
		row := rowFor(res.body, o.versionID)
		if res.status != http.StatusOK || row == nil {
			t.Fatalf("posture: %d %s", res.status, res.raw)
		}
		pct, ok := row["coverage_pct"].(float64)
		if !ok {
			t.Fatalf("no coverage figure: %v", row)
		}
		return pct
	}

	// Nothing mapped: every requirement counts as not covered.
	if got := posture(a); got != 0 {
		t.Fatalf("unmapped coverage = %v, want 0", got)
	}

	// A maps one of its two requirements to the anchor its control sits on.
	if r := e.json(t, overlayPath, a.grc, mapping(a.slug, "A.1", scfreleasetest.ReleaseB, "IAC-06")); r.status != http.StatusCreated {
		t.Fatalf("map: %d %s", r.status, r.raw)
	}
	if got := posture(a); got != 50 {
		t.Fatalf("coverage with 1 of 2 mapped = %v, want 50", got)
	}
	if got := posture(b); got != 0 {
		t.Fatalf("B coverage = %v, want 0", got)
	}

	// Controls filter and Frameworks column.
	for _, c := range []struct {
		o    *org
		want int
	}{{a, 1}, {b, 0}} {
		res := e.get(t, "/v1/controls?include=state&framework="+c.o.slug, c.o.admin)
		rows, _ := res.body["controls"].([]any)
		if res.status != http.StatusOK || len(rows) != c.want || res.body["total"] != float64(c.want) {
			t.Fatalf("controls filtered, want %d: %d %s", c.want, res.status, res.raw)
		}
		catalog := e.get(t, "/v1/anchors?include=state&has_control=true", c.o.admin)
		if catalog.status != http.StatusOK || strings.Contains(catalog.raw, "ORG-HOUSE-RULES") != (c.want == 1) {
			t.Fatalf("catalog view: %d %s", catalog.status, catalog.raw)
		}
	}

	now := time.Now().UTC()
	for _, o := range orgs {
		// Audit period.
		body := map[string]any{
			"name": "period " + o.id, "framework_version_id": o.versionID,
			"period_start": now.AddDate(0, -3, 0).Format(time.RFC3339), "period_end": now.Format(time.RFC3339),
		}
		if r := e.json(t, "/v1/audit-periods", o.admin, body); r.status != http.StatusCreated {
			t.Fatalf("create period: %d %s", r.status, r.raw)
		}
		t.Cleanup(func() {
			_, _ = e.migrate.Exec(context.Background(), `DELETE FROM audit_periods WHERE tenant_id = $1`, o.id)
		})

		// Control import: tested-under codes resolve to the caller's own.
		sheet := []byte("Control ID,Title,Description,Tested Under\nORG-1,One,Does one thing.,A.1; A.2\n")
		imported := e.upload(t, "/v1/controls/imports", o.admin, "c.csv", sheet, map[string]string{"framework": o.slug})
		if imported.status != http.StatusCreated {
			t.Fatalf("control import: %d %s", imported.status, imported.raw)
		}
		for code, req := range o.requirements {
			if !strings.Contains(imported.raw, req.id) {
				t.Fatalf("import did not resolve %s to %s: %s", code, req.id, imported.raw)
			}
		}
		t.Cleanup(func() {
			_, _ = e.migrate.Exec(context.Background(), `DELETE FROM control_import_batches WHERE tenant_id = $1`, o.id)
		})
	}

	for _, pair := range [][2]*org{{a, b}, {b, a}} {
		o, other := pair[0], pair[1]

		list := e.get(t, "/v1/frameworks?include=versions", o.viewer)
		if !strings.Contains(list.raw, o.versionID) || strings.Contains(list.raw, other.versionID) {
			t.Fatalf("framework list: %s", list.raw)
		}

		periods := e.get(t, "/v1/audit-periods", o.admin)
		row := rowFor(periods.body, o.versionID)
		if row == nil || row["framework_slug"] != o.slug || rowFor(periods.body, other.versionID) != nil {
			t.Fatalf("audit periods: %s", periods.raw)
		}

		// "Audited under": A.2 is a gap, the unknown code is unresolved.
		report := e.get(t, "/v1/mapping-overlays/audited-under?framework="+o.slug, o.admin)
		if report.status != http.StatusOK ||
			!strings.Contains(report.raw, o.requirements["A.2"].id) || strings.Contains(report.raw, other.requirements["A.2"].id) ||
			!strings.Contains(report.raw, `"Z.9"`) || strings.Contains(report.raw, `"code":"A.2"`) ||
			!strings.Contains(report.raw, o.controlID) || strings.Contains(report.raw, other.controlID) {
			t.Fatalf("audited under: %d %s", report.status, report.raw)
		}

		pack := e.json(t, "/v1/board-packs", o.admin, map[string]string{"period_end": now.Format(time.DateOnly)})
		if pack.status != http.StatusCreated || rowFor(pack.body, o.versionID) == nil || rowFor(pack.body, other.versionID) != nil {
			t.Fatalf("board pack: %d %s", pack.status, pack.raw)
		}
		t.Cleanup(func() {
			_, _ = e.migrate.Exec(context.Background(), `DELETE FROM board_packs WHERE tenant_id = $1`, o.id)
		})
	}
}

// The OSCAL SSP names a framework only on an excluded requirement; that read
// carries an own framework's exclusions like a bundled one's.
func TestOwnFramework_OSCALExclusionRead(t *testing.T) {
	e := newEnv(t)
	a, b := e.tenant(t), e.tenant(t)
	versionID, _ := e.privateFramework(t, a, "House Rules")
	reqs := e.browse(t, versionID, a.admin)

	store := frameworkscope.NewStore(e.app)
	ctx := dbtest.WithTenantCtx(t, a.id)
	sc, err := store.Create(ctx, frameworkscope.CreateRequest{
		FrameworkVersionID: uuid.MustParse(versionID), Name: "all",
		Predicate: []byte(`{"op":"true"}`), Actor: "tester",
	})
	if err != nil {
		t.Fatalf("create scope: %v", err)
	}
	t.Cleanup(func() {
		_, _ = e.migrate.Exec(context.Background(), `DELETE FROM framework_scopes WHERE id = $1`, sc.ID)
	})
	if _, _, _, err := store.SetDecision(ctx, frameworkscope.SetDecisionRequest{
		ScopeID: sc.ID, RequirementID: uuid.MustParse(reqs["A.2"].id),
		Decision: frameworkscope.DecisionExcluded, Justification: "not used", Actor: "tester",
	}); err != nil {
		t.Fatalf("exclude: %v", err)
	}
	if _, err := store.Submit(ctx, sc.ID, "tester", "tester"); err != nil {
		t.Fatalf("submit: %v", err)
	}
	if _, err := store.Approve(ctx, frameworkscope.ApproveRequest{ID: sc.ID, ApproverUserID: uuid.NewString(), Actor: "approver"}); err != nil {
		t.Fatalf("approve: %v", err)
	}
	if _, err := store.Activate(ctx, sc.ID, "tester", time.Now().UTC().Add(-time.Hour)); err != nil {
		t.Fatalf("activate: %v", err)
	}

	read := func(tenant string) []dbx.ListExcludedRequirementsAsOfForExportRow {
		t.Helper()
		tctx := dbtest.WithTenantCtx(t, tenant)
		tx, err := e.app.Begin(tctx)
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = tx.Rollback(tctx) }()
		if err := tenancy.ApplyTenant(tctx, tx); err != nil {
			t.Fatal(err)
		}
		rows, err := dbx.New(tx).ListExcludedRequirementsAsOfForExport(tctx, dbx.ListExcludedRequirementsAsOfForExportParams{
			TenantID:           pgtype.UUID{Bytes: uuid.MustParse(tenant), Valid: true},
			FrameworkVersionID: pgtype.UUID{Bytes: uuid.MustParse(versionID), Valid: true},
			FrozenAt:           pgtype.Timestamptz{Time: time.Now().UTC().Add(time.Minute), Valid: true},
		})
		if err != nil {
			t.Fatalf("read exclusions: %v", err)
		}
		return rows
	}
	got := read(a.id)
	if raw, _ := json.Marshal(got); len(got) != 1 || got[0].FrameworkSlug != "org-house-rules" || got[0].RequirementCode != "A.2" {
		t.Fatalf("A exclusions: %s", raw)
	}
	if other := read(b.id); len(other) != 0 {
		t.Fatalf("B reads %d of A's exclusions", len(other))
	}
}

// Pinning slug:version on the anchor and control coverage reads finds an own
// framework, with a version that has a space; another tenant finds nothing.
func TestOwnFramework_PinnedVersionAndSupersededVersion(t *testing.T) {
	e := newEnv(t)
	scfreleasetest.LoadAB(t, e.migrate)
	a, b := e.tenant(t), e.tenant(t)
	e.control(t, a.id)
	controlID := e.controlID(t, a.id)
	versionID, slug := e.privateFramework(t, a, "House Rules")
	reqID := e.browse(t, versionID, a.admin)["A.1"].id
	if r := e.json(t, overlayPath, a.grc, mapping(slug, "A.1", scfreleasetest.ReleaseB, "IAC-06")); r.status != http.StatusCreated {
		t.Fatalf("map: %d %s", r.status, r.raw)
	}
	var anchorID string
	if err := e.migrate.QueryRow(context.Background(),
		`SELECT scf_anchor_id::text FROM controls WHERE id = $1`, controlID).Scan(&anchorID); err != nil {
		t.Fatal(err)
	}

	listed := func() bool {
		t.Helper()
		res := e.get(t, "/v1/controls?include=state&framework="+slug, a.admin)
		if res.status != http.StatusOK {
			t.Fatalf("controls: %d %s", res.status, res.raw)
		}
		return res.body["total"] == float64(1)
	}
	if !listed() {
		t.Fatal("current version not listed")
	}

	second := e.add(t, a.admin, "House Rules", "2 draft")
	if second.status != http.StatusCreated {
		t.Fatalf("second version: %d %s", second.status, second.raw)
	}
	// The mapping stays on the superseded version, so nothing is listed.
	if listed() {
		t.Fatal("superseded version still listed")
	}

	paths := []string{"/v1/anchors/" + anchorID + "/requirements", "/v1/controls/" + controlID + "/coverage"}
	for _, path := range paths {
		pinned := e.get(t, path+"?framework_version="+slug+":1", a.admin)
		if pinned.status != http.StatusOK || !strings.Contains(pinned.raw, reqID) {
			t.Fatalf("pinned %s: %d %s", path, pinned.status, pinned.raw)
		}
		spaced := e.get(t, path+"?framework_version="+url.QueryEscape(slug+":2 draft"), a.admin)
		if spaced.status != http.StatusOK || strings.Contains(spaced.raw, reqID) {
			t.Fatalf("pinned to the unmapped version %s: %d %s", path, spaced.status, spaced.raw)
		}
	}
	other := e.get(t, paths[0]+"?framework_version="+slug+":1", b.admin)
	if other.status != http.StatusOK || strings.Contains(other.raw, reqID) {
		t.Fatalf("other tenant pinned: %d %s", other.status, other.raw)
	}
}

// A bundled framework with the same slug loses to the organisation's own in
// the "audited under" report.
func TestOwnFramework_WinsASharedSlug(t *testing.T) {
	e := newEnv(t)
	scfreleasetest.LoadAB(t, e.migrate)
	a := e.tenant(t)
	e.control(t, a.id)
	versionID, slug := e.privateFramework(t, a, "House Rules "+uuid.NewString()[:8])
	own := e.browse(t, versionID, a.admin)["A.2"].id

	ctx := context.Background()
	fwID, verID, reqID := uuid.New(), uuid.New(), uuid.New()
	for _, stmt := range []struct {
		sql  string
		args []any
	}{
		{`INSERT INTO frameworks (id, name, slug, issuer) VALUES ($1, $2, $2, 'x')`, []any{fwID, slug}},
		{`INSERT INTO framework_versions (id, framework_id, version) VALUES ($1, $2, '1')`, []any{verID, fwID}},
		{`INSERT INTO framework_requirements (id, framework_version_id, code, title) VALUES ($1, $2, 'A.2', 'Bundled')`, []any{reqID, verID}},
		{`UPDATE controls SET external_refs = jsonb_build_array(jsonb_build_object('system', $2::text, 'kind', 'tested_under', 'id', 'A.2')) WHERE tenant_id = $1`, []any{a.id, slug}},
	} {
		if _, err := e.migrate.Exec(ctx, stmt.sql, stmt.args...); err != nil {
			t.Fatalf("seed: %v", err)
		}
	}
	t.Cleanup(func() { _, _ = e.migrate.Exec(context.Background(), `DELETE FROM frameworks WHERE id = $1`, fwID) })

	report := e.get(t, "/v1/mapping-overlays/audited-under?framework="+slug, a.admin)
	if report.status != http.StatusOK || !strings.Contains(report.raw, own) || strings.Contains(report.raw, reqID.String()) {
		t.Fatalf("audited under: %d %s", report.status, report.raw)
	}
}

// A version is pinned by URL, so one holding a control character is refused.
func TestOwnFramework_VersionRefusesControlCharacters(t *testing.T) {
	e := newEnv(t)
	a := e.tenant(t)
	for _, version := range []string{"1\t2", "1\n2", "1\u00852"} {
		if res := e.add(t, a.admin, "House Rules", version); res.status != http.StatusBadRequest && res.status != http.StatusUnprocessableEntity {
			t.Fatalf("version %q: %d %s", version, res.status, res.raw)
		}
	}
	if n := e.count(t, a.id, "framework_versions"); n != 0 {
		t.Fatalf("stored %d version(s)", n)
	}
}
