//go:build integration

// #3219 — "add your own framework": real Postgres with RLS plus the assembled
// platform router with authz attached, two tenants, the app role.
//
// Requires DATABASE_URL_APP (atlas_app role) and DATABASE_URL (migrate role).
package frameworkimports_test

import (
	"archive/zip"
	"bytes"
	"context"
	"encoding/json"
	"io"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/mgoodric/security-atlas/internal/api"
	"github.com/mgoodric/security-atlas/internal/api/testjwt"
	"github.com/mgoodric/security-atlas/internal/authz"
	"github.com/mgoodric/security-atlas/internal/dbtest"
	"github.com/mgoodric/security-atlas/internal/tenancy"
)

type env struct {
	url          string
	srv          *api.Server
	app, migrate *pgxpool.Pool
}

type tenantEnv struct {
	id                          string
	admin, grc, viewer, auditor string
}

func newEnv(t *testing.T) env {
	t.Helper()
	app := dbtest.NewAppPool(t)
	srv := api.New(api.Config{})
	srv.AttachDB(app)
	engine, err := authz.NewEngine(context.Background(), authz.NewDBRolesResolver(app))
	if err != nil {
		t.Fatalf("authz.NewEngine: %v", err)
	}
	srv.AttachAuthz(engine, authz.NewAuditWriter(app))
	// The handler verifies test tokens only if one was issued before it is
	// built.
	srv.IssueTestJWT(t, testjwt.OwnerFor(uuid.New(), nil))
	ts := httptest.NewServer(srv.HTTPHandlerForTests())
	t.Cleanup(ts.Close)
	return env{url: ts.URL, srv: srv, app: app, migrate: dbtest.NewMigratePool(t)}
}

func (e env) tenant(t *testing.T) tenantEnv {
	t.Helper()
	id := dbtest.SeedTenant(t, e.migrate)
	t.Cleanup(func() {
		if _, err := e.migrate.Exec(context.Background(), `DELETE FROM frameworks WHERE tenant_id = $1`, id); err != nil {
			t.Errorf("cleanup frameworks: %v", err)
		}
	})
	person := func(role authz.Role) string {
		uid := uuid.New()
		if _, err := e.migrate.Exec(context.Background(), `
			INSERT INTO users (id, tenant_id, email, display_name, status)
			VALUES ($1, $2, $3, $4, 'active')`, uid, id, uid.String()+"@frameworkimports.test", string(role)); err != nil {
			t.Fatalf("seed user: %v", err)
		}
		if _, err := e.migrate.Exec(context.Background(),
			`INSERT INTO user_roles (tenant_id, user_id, role, granted_by) VALUES ($1, $2, $3, 'test')`,
			id, uid.String(), string(role)); err != nil {
			t.Fatalf("grant %s: %v", role, err)
		}
		claims := testjwt.OwnerFor(uuid.MustParse(id), []string{string(role)})
		claims.Subject = "user:" + uid.String()
		claims.WebSignIn = true
		return e.srv.IssueTestJWT(t, claims)
	}
	return tenantEnv{
		id: id, admin: person(authz.RoleAdmin), grc: person(authz.RoleGRCEngineer),
		viewer: person(authz.RoleViewer), auditor: person(authz.RoleAuditor),
	}
}

// bundled seeds a catalog framework under a unique slug and name.
func (e env) bundled(t *testing.T) (slug, name string, versionID uuid.UUID) {
	t.Helper()
	tag := strings.ReplaceAll(uuid.NewString(), "-", "")[:10]
	slug, name = "bundled_"+tag, "Bundled "+tag+" (long form)"
	fwID, verID := uuid.New(), uuid.New()
	ctx := context.Background()
	if _, err := e.migrate.Exec(ctx, `INSERT INTO frameworks (id, name, slug, issuer) VALUES ($1, $2, $3, 'x')`, fwID, name, slug); err != nil {
		t.Fatalf("seed framework: %v", err)
	}
	t.Cleanup(func() { _, _ = e.migrate.Exec(context.Background(), `DELETE FROM frameworks WHERE id = $1`, fwID) })
	if _, err := e.migrate.Exec(ctx, `INSERT INTO framework_versions (id, framework_id, version) VALUES ($1, $2, '1')`, verID, fwID); err != nil {
		t.Fatalf("seed version: %v", err)
	}
	return slug, name, verID
}

type response struct {
	status int
	body   map[string]any
	raw    string
}

func (e env) do(t *testing.T, method, path, bearer, contentType string, body io.Reader) response {
	t.Helper()
	req, err := http.NewRequest(method, e.url+path, body)
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Authorization", "Bearer "+bearer)
	if contentType != "" {
		req.Header.Set("Content-Type", contentType)
	}
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = res.Body.Close() }()
	raw, _ := io.ReadAll(res.Body)
	out := response{status: res.StatusCode, raw: string(raw)}
	_ = json.Unmarshal(raw, &out.body)
	return out
}

func (e env) get(t *testing.T, path, bearer string) response {
	t.Helper()
	return e.do(t, http.MethodGet, path, bearer, "", nil)
}

func (e env) upload(t *testing.T, path, bearer, filename string, data []byte, fields map[string]string) response {
	t.Helper()
	var buf bytes.Buffer
	mw := multipart.NewWriter(&buf)
	fw, err := mw.CreateFormFile("file", filename)
	if err != nil {
		t.Fatal(err)
	}
	_, _ = fw.Write(data)
	for k, v := range fields {
		_ = mw.WriteField(k, v)
	}
	_ = mw.Close()
	return e.do(t, http.MethodPost, path, bearer, mw.FormDataContentType(), &buf)
}

const (
	previewPath = "/v1/frameworks/imports/preview"
	confirmPath = "/v1/frameworks/imports"
)

var sheet = []byte("Requirement ID,Name,Description\nA.1,First,one\nA.2,Second,\n,No code,x\nA.1,Again,dup\n")

// add previews and confirms sheet.
func (e env) add(t *testing.T, bearer, name, version string) response {
	t.Helper()
	fields := map[string]string{"name": name, "version": version}
	p := e.upload(t, previewPath, bearer, "r.csv", sheet, fields)
	if p.status != http.StatusOK {
		return p
	}
	fields["preview_sha256"], _ = p.body["preview_sha256"].(string)
	return e.upload(t, confirmPath, bearer, "r.csv", sheet, fields)
}

func (e env) count(t *testing.T, tenant, table string) int {
	t.Helper()
	var n int
	if err := e.migrate.QueryRow(context.Background(), `SELECT count(*) FROM `+table+` WHERE tenant_id = $1`, tenant).Scan(&n); err != nil {
		t.Fatalf("count %s: %v", table, err)
	}
	return n
}

func TestFrameworkImport_PreviewConfirmBrowseAndIsolation(t *testing.T) {
	e := newEnv(t)
	a, b := e.tenant(t), e.tenant(t)
	fields := map[string]string{"name": "House Rules", "version": "2026"}

	p := e.upload(t, previewPath, a.grc, "r.csv", sheet, fields)
	if p.status != http.StatusOK {
		t.Fatalf("preview: %d %s", p.status, p.raw)
	}
	if p.body["accepted"] != float64(2) || p.body["rejected"] != float64(2) || len(p.body["rows"].([]any)) != 4 {
		t.Fatalf("preview counts: %s", p.raw)
	}
	for _, table := range []string{"frameworks", "framework_versions", "framework_requirements", "framework_import_audit_log"} {
		if n := e.count(t, a.id, table); n != 0 {
			t.Fatalf("preview saved %d row(s) in %s", n, table)
		}
	}

	unpreviewed := e.upload(t, confirmPath, a.grc, "r.csv", sheet, fields)
	if unpreviewed.status != http.StatusConflict || e.count(t, a.id, "frameworks") != 0 {
		t.Fatalf("confirm without the previewed hash: %d %s", unpreviewed.status, unpreviewed.raw)
	}

	// Confirm must send the name, version and columns that were previewed.
	digest, _ := p.body["preview_sha256"].(string)
	for field, value := range map[string]string{"name": "Other Rules", "version": "2027", "column_map": "description="} {
		changed := map[string]string{"name": "House Rules", "version": "2026", "preview_sha256": digest}
		changed[field] = value
		res := e.upload(t, confirmPath, a.grc, "r.csv", sheet, changed)
		if res.status != http.StatusConflict || e.count(t, a.id, "frameworks") != 0 {
			t.Fatalf("confirm with another %s: %d %s", field, res.status, res.raw)
		}
	}

	added := e.add(t, a.grc, "House Rules", "2026")
	if added.status != http.StatusCreated || added.body["requirements"] != float64(2) || added.body["slug"] != "org-house-rules" {
		t.Fatalf("confirm: %d %s", added.status, added.raw)
	}
	versionID := added.body["framework_version_id"].(string)
	browse := "/v1/frameworks/versions/" + versionID + "/requirements"

	got := e.get(t, browse, a.viewer)
	if got.status != http.StatusOK {
		t.Fatalf("browse: %d %s", got.status, got.raw)
	}
	reqs := got.body["requirements"].([]any)
	if len(reqs) != 2 {
		t.Fatalf("browse: %s", got.raw)
	}
	for _, r := range reqs {
		if r.(map[string]any)["mapped"] != false {
			t.Fatalf("a requirement with no mapping reads as mapped: %s", got.raw)
		}
	}
	reqID := reqs[0].(map[string]any)["id"].(string)

	for _, path := range []string{"/v1/requirements/" + reqID + "/coverage", "/v1/requirements/" + reqID + "/anchors"} {
		if res := e.get(t, path, a.admin); res.status != http.StatusOK {
			t.Fatalf("owner GET %s: %d %s", path, res.status, res.raw)
		}
		if res := e.get(t, path, b.admin); res.status != http.StatusNotFound {
			t.Fatalf("other tenant GET %s: %d %s", path, res.status, res.raw)
		}
	}
	if res := e.get(t, browse, b.admin); res.status != http.StatusNotFound {
		t.Fatalf("other tenant browse: %d %s", res.status, res.raw)
	}
	list := "/v1/frameworks?include=versions"
	if res := e.get(t, list, a.viewer); !strings.Contains(res.raw, versionID) {
		t.Fatalf("owner list lacks the framework: %s", res.raw)
	}
	for _, path := range []string{list, "/v1/frameworks"} {
		if res := e.get(t, path, b.admin); strings.Contains(res.raw, "org-house-rules") || strings.Contains(res.raw, versionID) {
			t.Fatalf("other tenant GET %s shows the framework: %s", path, res.raw)
		}
	}

	now := time.Now().UTC()
	auditPath := "/v1/admin/audit-log/unified?kind=framework_import&from=" + now.Add(-time.Hour).Format(time.RFC3339) +
		"&to=" + now.Add(time.Hour).Format(time.RFC3339)
	// An unmapped framework does not break the dashboard's posture read.
	if res := e.get(t, "/v1/frameworks/posture", a.admin); res.status != http.StatusOK {
		t.Fatalf("posture: %d %s", res.status, res.raw)
	}
	log := e.get(t, auditPath, a.admin)
	if log.status != http.StatusOK || !strings.Contains(log.raw, "add_framework") || !strings.Contains(log.raw, versionID) {
		t.Fatalf("audit log: %d %s", log.status, log.raw)
	}
	if res := e.get(t, auditPath, b.admin); strings.Contains(res.raw, versionID) {
		t.Fatalf("other tenant reads the audit row: %s", res.raw)
	}
}

func TestFrameworkImport_ACorrectionIsANewVersion(t *testing.T) {
	e := newEnv(t)
	a, b := e.tenant(t), e.tenant(t)
	first := e.add(t, a.admin, "House Rules", "1")
	if first.status != http.StatusCreated {
		t.Fatalf("first: %d %s", first.status, first.raw)
	}
	if again := e.add(t, a.admin, "House rules", "1"); again.status != http.StatusConflict {
		t.Fatalf("same version again: %d %s", again.status, again.raw)
	}
	second := e.add(t, a.admin, "House Rules", "2")
	if second.status != http.StatusCreated || second.body["framework_id"] != first.body["framework_id"] {
		t.Fatalf("second version: %d %s", second.status, second.raw)
	}
	// The other tenant's upload of the same name is its own framework.
	other := e.add(t, b.admin, "House Rules", "3")
	if other.status != http.StatusCreated || other.body["framework_id"] == first.body["framework_id"] {
		t.Fatalf("other tenant: %d %s", other.status, other.raw)
	}
	var current, legacy, latest string
	if err := e.migrate.QueryRow(context.Background(), `
		SELECT max(v.version) FILTER (WHERE v.status = 'current'),
		       max(v.version) FILTER (WHERE v.status = 'legacy'),
		       max(v.version) FILTER (WHERE v.id = f.latest_version_id)
		  FROM frameworks f JOIN framework_versions v ON v.framework_id = f.id
		 WHERE f.tenant_id = $1`, a.id).Scan(&current, &legacy, &latest); err != nil {
		t.Fatal(err)
	}
	if current != "2" || legacy != "1" || latest != "2" {
		t.Fatalf("current=%s legacy=%s latest=%s", current, legacy, latest)
	}
	// A bundled framework that later takes the name does not stop corrections.
	fwID := uuid.New()
	if _, err := e.migrate.Exec(context.Background(),
		`INSERT INTO frameworks (id, name, slug, issuer) VALUES ($1, 'Late Arrival', $2, 'x')`,
		fwID, "late_"+fwID.String()); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _, _ = e.migrate.Exec(context.Background(), `DELETE FROM frameworks WHERE id = $1`, fwID) })
	if _, err := e.migrate.Exec(context.Background(),
		`UPDATE frameworks SET name = 'House Rules' WHERE id = $1`, fwID); err != nil {
		t.Fatal(err)
	}
	if third := e.add(t, a.admin, "House Rules", "3"); third.status != http.StatusCreated {
		t.Fatalf("correction after a bundled namesake: %d %s", third.status, third.raw)
	}
	if n := e.count(t, a.id, "framework_requirements"); n != 6 {
		t.Fatalf("version 1's requirements must be untouched: %d rows", n)
	}
}

func TestFrameworkImport_ConcurrentUploadsOfOneVersion(t *testing.T) {
	e := newEnv(t)
	a := e.tenant(t)
	var wg sync.WaitGroup
	statuses := make([]int, 4)
	for i := range statuses {
		wg.Add(1)
		go func() {
			defer wg.Done()
			statuses[i] = e.add(t, a.admin, "Race", "1").status
		}()
	}
	wg.Wait()
	created := 0
	for _, s := range statuses {
		switch s {
		case http.StatusCreated:
			created++
		case http.StatusConflict:
		default:
			t.Fatalf("statuses %v", statuses)
		}
	}
	if created != 1 || e.count(t, a.id, "framework_requirements") != 2 {
		t.Fatalf("statuses %v", statuses)
	}
}

func TestFrameworkImport_Refusals(t *testing.T) {
	e := newEnv(t)
	a := e.tenant(t)
	slug, name, _ := e.bundled(t)
	short, _, _ := strings.Cut(name, " (")

	for _, clash := range []string{slug, name, strings.ToUpper(short), strings.ReplaceAll(slug, "_", " ")} {
		if res := e.add(t, a.admin, clash, "9"); res.status != http.StatusConflict {
			t.Errorf("name %q: %d %s", clash, res.status, res.raw)
		}
	}
	for _, bearer := range []string{a.viewer, a.auditor} {
		for _, path := range []string{previewPath, confirmPath} {
			res := e.upload(t, path, bearer, "r.csv", sheet, map[string]string{"name": "X", "version": "1"})
			if res.status != http.StatusForbidden {
				t.Errorf("%s: %d %s", path, res.status, res.raw)
			}
		}
	}
	var bomb bytes.Buffer
	zw := zip.NewWriter(&bomb)
	w, err := zw.Create("xl/worksheets/sheet1.xml")
	if err != nil {
		t.Fatal(err)
	}
	chunk := make([]byte, 1<<20)
	for range 80 {
		_, _ = w.Write(chunk)
	}
	_ = zw.Close()
	big := append([]byte("code,title\n"), bytes.Repeat([]byte("a"), 6<<20)...)
	for _, c := range []struct {
		file string
		data []byte
		want string
	}{
		{"bomb.xlsx", bomb.Bytes(), "unpacks to more than"},
		{"big.csv", big, "MiB limit"},
		{"rows.csv", []byte("code,title\n" + strings.Repeat("a,b\n", 5000)), "row limit"},
	} {
		res := e.upload(t, previewPath, a.admin, c.file, c.data, map[string]string{"name": "X", "version": "1"})
		if res.status < 400 || res.status >= 500 || !strings.Contains(res.raw, c.want) {
			t.Errorf("%s: %d %s", c.file, res.status, res.raw)
		}
	}
	if n := e.count(t, a.id, "frameworks"); n != 0 {
		t.Fatalf("a refused upload saved %d framework(s)", n)
	}
}

// The new INSERT grant must not reach the catalog or another tenant, and there
// is still no way to edit or delete a requirement.
func TestFrameworkImport_AppRoleRequirementBounds(t *testing.T) {
	e := newEnv(t)
	a, b := e.tenant(t), e.tenant(t)
	_, _, bundledVersion := e.bundled(t)
	added := e.add(t, a.admin, "House Rules", "1")
	if added.status != http.StatusCreated {
		t.Fatalf("add: %d %s", added.status, added.raw)
	}
	aVersion := added.body["framework_version_id"].(string)

	exec := func(tenant, sql string, args ...any) error {
		ctx, err := tenancy.WithTenant(context.Background(), tenant)
		if err != nil {
			t.Fatal(err)
		}
		tx, err := e.app.Begin(ctx)
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = tx.Rollback(ctx) }()
		if err := tenancy.ApplyTenant(ctx, tx); err != nil {
			t.Fatal(err)
		}
		_, err = tx.Exec(ctx, sql, args...)
		return err
	}
	const insert = `INSERT INTO framework_requirements (id, tenant_id, framework_version_id, code, title)
		VALUES (gen_random_uuid(), $1, $2, 'Z.9', 'z')`
	for name, c := range map[string]struct {
		tenant any
		ver    any
	}{
		"catalog row":                  {nil, bundledVersion},
		"own row in a catalog version": {b.id, bundledVersion},
		"own row in another's version": {b.id, aVersion},
		"another tenant's row":         {a.id, aVersion},
	} {
		if err := exec(b.id, insert, c.tenant, c.ver); err == nil {
			t.Errorf("%s: insert succeeded", name)
		}
	}
	for _, stmt := range []string{
		`UPDATE framework_requirements SET title = 'x' WHERE framework_version_id = $1`,
		`DELETE FROM framework_requirements WHERE framework_version_id = $1`,
	} {
		if err := exec(a.id, stmt, aVersion); err == nil || !strings.Contains(err.Error(), "permission denied") {
			t.Errorf("%s: %v", stmt, err)
		}
	}
	if err := exec(a.id, `DELETE FROM framework_import_audit_log`); err == nil {
		t.Error("the audit log must be append-only")
	}
}
