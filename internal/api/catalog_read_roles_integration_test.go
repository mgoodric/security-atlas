//go:build integration

// The catalog routes (anchors, frameworks, requirements, schemas, scopes,
// themes) also return the organisation's own rows, so reading them needs a
// role in the current tenant.
//
// Requires DATABASE_URL_APP (atlas_app, RLS) and DATABASE_URL (migrate role).
package api_test

import (
	"bytes"
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/mgoodric/security-atlas/internal/api"
	"github.com/mgoodric/security-atlas/internal/api/scfseed"
	"github.com/mgoodric/security-atlas/internal/api/schemaregistry"
	"github.com/mgoodric/security-atlas/internal/api/testjwt"
	"github.com/mgoodric/security-atlas/internal/authz"
	"github.com/mgoodric/security-atlas/internal/dbtest"
)

func TestCatalogReadsNeedTenantRole(t *testing.T) {
	ctx := context.Background()
	admin := dbtest.NewMigratePool(t)
	app := dbtest.NewAppPool(t)
	if err := scfseed.EnsureFullCatalog(ctx, admin); err != nil {
		t.Fatalf("scfseed.EnsureFullCatalog: %v", err)
	}
	tenant := dbtest.SeedTenant(t, admin,
		"control_evaluations", "controls", "risks", "org_themes", "scope_cells", "scope_dimensions",
		"evidence_kind_schemas", "framework_requirements", "framework_versions", "frameworks")
	tid := uuid.MustParse(tenant)

	engine, err := authz.NewEngine(ctx, authz.NewDBRolesResolver(app))
	if err != nil {
		t.Fatalf("authz.NewEngine: %v", err)
	}
	srv := api.New(api.Config{SchemaRegistry: schemaregistry.NewService(app)})
	srv.AttachDB(app)
	srv.AttachAuthz(engine, authz.NewAuditWriter(app))

	bearer := func(roles ...string) string {
		u := seedPeriodUser(t, admin, tenant, "active", roles...)
		c := testjwt.OwnerFor(tid, roles)
		c.Subject = "user:" + u.String()
		return srv.IssueTestJWT(t, c)
	}
	adminB, viewer, roleless := bearer("admin"), bearer("viewer"), bearer()

	ts := httptest.NewServer(srv.HTTPHandlerForTests())
	t.Cleanup(ts.Close)

	call := func(token, method, path, body string) (int, string) {
		t.Helper()
		req, err := http.NewRequest(method, ts.URL+path, bytes.NewBufferString(body))
		if err != nil {
			t.Fatalf("new request: %v", err)
		}
		req.Header.Set("Authorization", "Bearer "+token)
		req.Header.Set("Content-Type", "application/json")
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatalf("%s %s: %v", method, path, err)
		}
		defer func() { _ = resp.Body.Close() }()
		b, err := io.ReadAll(resp.Body)
		if err != nil {
			t.Fatalf("read %s: %v", path, err)
		}
		return resp.StatusCode, string(b)
	}
	exec := func(sql string, args ...any) {
		t.Helper()
		if _, err := admin.Exec(ctx, sql, args...); err != nil {
			t.Fatalf("seed: %v", err)
		}
	}
	create := func(path, body string) {
		t.Helper()
		if code, got := call(adminB, http.MethodPost, path, body); code != http.StatusCreated {
			t.Fatalf("POST %s: %d %s", path, code, got)
		}
	}

	mark := "own" + strings.ReplaceAll(uuid.NewString(), "-", "")[:12]
	exec(`INSERT INTO scope_dimensions (id, tenant_id, name, value_type, allowed_values, is_required, is_builtin)
		VALUES ($1, $2, $3, 'string', '["prod"]'::jsonb, FALSE, FALSE)`, uuid.New(), tenant, "dim-"+mark)
	create("/v1/scopes/cells", `{"label":"cell-`+mark+`","dimensions":{"dim-`+mark+`":"prod"}}`)
	create("/v1/themes", `{"name":"theme-`+mark+`","description":"d"}`)
	create("/v1/schemas", `{"kind":"`+mark+`.kind.v1","semver":"1.0.0","owner":"o","schema":{"$schema":"https://json-schema.org/draft/2020-12/schema","type":"object","additionalProperties":false}}`)

	var anchor string
	if err := admin.QueryRow(ctx, `SELECT a.id::text FROM scf_anchors a
		JOIN framework_versions fv ON fv.id = a.framework_version_id
		JOIN frameworks f ON f.id = fv.framework_id
		WHERE f.slug = 'scf' AND f.tenant_id IS NULL AND fv.status = 'current' AND a.scf_id = 'IAC-37'`).Scan(&anchor); err != nil {
		t.Fatalf("anchor: %v", err)
	}
	control := uuid.New()
	exec(`INSERT INTO controls (id, tenant_id, title, control_family, implementation_type,
		bundle_id, scf_anchor_id, evidence_queries, applicability_expr)
		VALUES ($1, $2, $3, 'AAA', 'automated', $4, $5, '[]'::jsonb, 'true')`,
		control, tenant, "control-"+mark, "bundle-"+mark, anchor)
	exec(`INSERT INTO control_evaluations (id, tenant_id, control_id, scope_cell_id, eval_run_id,
		evaluated_at, result, freshness_status, evidence_count_in_window, last_observed_at, freshness_class, trigger)
		VALUES ($1, $2, $3, NULL, $4, now(), 'fail', 'fresh', 1, $5, 'daily', 'manual')`,
		uuid.New(), tenant, control, uuid.New(), time.Now())

	framework, version, requirement := uuid.New(), uuid.New(), uuid.New()
	exec(`INSERT INTO frameworks (id, tenant_id, name, slug, issuer) VALUES ($1, $2, $3, $4, 'own')`,
		framework, tenant, "framework-"+mark, "fw-"+mark)
	exec(`INSERT INTO framework_versions (id, tenant_id, framework_id, version, status, requirement_count)
		VALUES ($1, $2, $3, '1.0', 'current', 1)`, version, tenant, framework)
	exec(`INSERT INTO framework_requirements (id, tenant_id, framework_version_id, code, title, body)
		VALUES ($1, $2, $3, 'R-1', $4, '')`, requirement, tenant, version, "requirement-"+mark)

	// Each path with a value only this tenant's rows put in the body.
	reads := []struct{ path, want string }{
		{"/v1/scopes/dimensions", "dim-" + mark},
		{"/v1/anchors?include=state&has_control=true", control.String()},
		{"/v1/scopes/cells", "cell-" + mark},
		{"/v1/themes", "theme-" + mark},
		{"/v1/schemas?limit=500", mark + ".kind.v1"},
		{"/v1/schemas/" + mark + ".kind.v1/1.0.0", mark + ".kind.v1"},
		{"/v1/frameworks?include=versions", "framework-" + mark},
		{"/v1/frameworks/versions/" + version.String() + "/requirements", "requirement-" + mark},
		{"/v1/requirements/" + requirement.String() + "/anchors", "requirement-" + mark},
		{"/v1/requirements/" + requirement.String() + "/coverage", "requirement-" + mark},
	}
	// Reads in the same group that carry catalog rows only, or whose
	// tenant rows this test does not seed.
	rest := []string{
		"/v1/anchors",
		"/v1/anchors/export",
		"/v1/anchors/IAC-37",
		"/v1/anchors/IAC-37/requirements",
		"/v1/frameworks",
		"/v1/frameworks/scf/versions",
	}

	for _, r := range reads {
		if code, body := call(viewer, http.MethodGet, r.path, ""); code != http.StatusOK || !strings.Contains(body, r.want) {
			t.Errorf("viewer GET %s: %d, contains %q = %v", r.path, code, r.want, strings.Contains(body, r.want))
		}
		if code, body := call(roleless, http.MethodGet, r.path, ""); code != http.StatusForbidden {
			t.Errorf("no role GET %s: %d, contains %q = %v; want 403", r.path, code, r.want, strings.Contains(body, r.want))
		}
	}
	// The requirements listing also reports the organisation's own mapping
	// state (mapped, needs_remap) on each row.
	listing := "/v1/frameworks/versions/" + version.String() + "/requirements"
	if _, body := call(viewer, http.MethodGet, listing, ""); !strings.Contains(body, `"needs_remap"`) {
		t.Errorf("viewer GET %s: no needs_remap in %s", listing, body)
	}
	if _, body := call(roleless, http.MethodGet, listing, ""); strings.Contains(body, `"needs_remap"`) {
		t.Errorf("no role GET %s: body carries needs_remap", listing)
	}
	for _, p := range rest {
		if code, _ := call(viewer, http.MethodGet, p, ""); code != http.StatusOK {
			t.Errorf("viewer GET %s: %d; want 200", p, code)
		}
		if code, _ := call(roleless, http.MethodGet, p, ""); code != http.StatusForbidden {
			t.Errorf("no role GET %s: %d; want 403", p, code)
		}
	}
	for _, p := range []string{"/v1/me", "/v1/me/tenants"} {
		if code, _ := call(roleless, http.MethodGet, p, ""); code != http.StatusOK {
			t.Errorf("no role GET %s: %d; want 200", p, code)
		}
	}
}
