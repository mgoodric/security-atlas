//go:build integration

// Audit-note access over HTTP, through the production middleware chain: an
// auditor reads notes only in assigned periods, and only an auditor assigned
// to the period writes auditor_only notes there.
//
// Requires DATABASE_URL_APP (atlas_app, RLS) and DATABASE_URL (migrate role).
package api_test

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/mgoodric/security-atlas/internal/api"
	"github.com/mgoodric/security-atlas/internal/api/testjwt"
	"github.com/mgoodric/security-atlas/internal/audit/auditor"
	"github.com/mgoodric/security-atlas/internal/auth/apikeystore"
	"github.com/mgoodric/security-atlas/internal/authz"
	"github.com/mgoodric/security-atlas/internal/dbtest"
)

func TestAuditNotes_AccessByPeriodAndRole(t *testing.T) {
	admin := dbtest.NewMigratePool(t)
	app := dbtest.NewAppPool(t)
	tenant := dbtest.SeedTenant(t, admin, "user_roles")
	tid := uuid.MustParse(tenant)

	assigned := seedNotePeriod(t, admin, tenant)
	unassigned := seedNotePeriod(t, admin, tenant)

	auditorUser, engineerUser, bothUser := uuid.New(), uuid.New(), uuid.New()
	adminUser, adminAuditorUser := uuid.New(), uuid.New()
	store := auditor.NewStore(app)
	for _, u := range []uuid.UUID{auditorUser, bothUser, adminAuditorUser} {
		if err := store.Assign(dbtest.WithTenantCtx(t, tenant), u.String(), assigned, "test"); err != nil {
			t.Fatalf("assign auditor: %v", err)
		}
	}

	roles := noteSubjectRoles{}
	users := map[uuid.UUID][]authz.Role{
		auditorUser:  {authz.RoleAuditor},
		engineerUser: {authz.RoleGRCEngineer},
		bothUser:     {authz.RoleGRCEngineer, authz.RoleAuditor},
		adminUser:    {authz.RoleAdmin},

		adminAuditorUser: {authz.RoleAdmin, authz.RoleAuditor},
	}
	for u, rs := range users {
		roles["user:"+u.String()] = rs
	}
	const machine = "oauth_client:note-reader"
	roles[machine] = []authz.Role{authz.RoleAuditor}
	engine, err := authz.NewEngine(context.Background(), roles)
	if err != nil {
		t.Fatalf("authz.NewEngine: %v", err)
	}
	engine = engine.WithAttrsResolver(auditor.NewDBAttrsResolver(app))

	srv := api.New(api.Config{})
	srv.AttachDB(app)
	srv.AttachAuthz(engine, authz.NewAuditWriter(app))
	bearer := func(u uuid.UUID) string {
		claims := testjwt.OwnerFor(tid, nil)
		claims.Subject = "user:" + u.String()
		return srv.IssueTestJWT(t, claims)
	}
	machineClaims := testjwt.OwnerFor(tid, []string{"auditor"})
	machineClaims.Subject = machine
	machineTok := srv.IssueTestJWT(t, machineClaims)
	auditorTok, engineerTok, bothTok := bearer(auditorUser), bearer(engineerUser), bearer(bothUser)
	adminTok, adminAuditorTok := bearer(adminUser), bearer(adminAuditorUser)
	ts := httptest.NewServer(srv.HTTPHandlerForTests())
	t.Cleanup(ts.Close)

	call := func(t *testing.T, method, path, tok string, body any) (int, string) {
		t.Helper()
		var payload bytes.Buffer
		if body != nil {
			if err := json.NewEncoder(&payload).Encode(body); err != nil {
				t.Fatalf("encode: %v", err)
			}
		}
		req, err := http.NewRequestWithContext(context.Background(), method, ts.URL+path, &payload)
		if err != nil {
			t.Fatalf("new request: %v", err)
		}
		req.Header.Set("Authorization", "Bearer "+tok)
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatalf("%s %s: %v", method, path, err)
		}
		defer func() { _ = resp.Body.Close() }()
		var out bytes.Buffer
		_, _ = out.ReadFrom(resp.Body)
		return resp.StatusCode, out.String()
	}
	note := func(period uuid.UUID, visibility string) map[string]any {
		m := map[string]any{
			"audit_period_id": period.String(),
			"scope_type":      "period",
			"scope_id":        period.String(),
			"body":            "walkthrough scheduled",
		}
		if visibility != "" {
			m["visibility"] = visibility
		}
		return m
	}

	writes := []struct {
		name, tok  string
		period     uuid.UUID
		visibility string
		want       int
	}{
		{"engineer, default visibility", engineerTok, unassigned, "", http.StatusCreated},
		{"engineer, shared", engineerTok, assigned, "shared", http.StatusCreated},
		{"engineer, auditor_only", engineerTok, assigned, "auditor_only", http.StatusForbidden},
		{"auditor, auditor_only", auditorTok, assigned, "auditor_only", http.StatusCreated},
		{"engineer who is also auditor, auditor_only", bothTok, assigned, "auditor_only", http.StatusCreated},
		{"engineer who is also auditor, auditor_only, unassigned", bothTok, unassigned, "auditor_only", http.StatusForbidden},
		{"engineer who is also auditor, shared, unassigned", bothTok, unassigned, "shared", http.StatusCreated},
		{"admin, auditor_only", adminTok, assigned, "auditor_only", http.StatusForbidden},
		{"admin who is also auditor, auditor_only", adminAuditorTok, assigned, "auditor_only", http.StatusCreated},
		{"admin who is also auditor, auditor_only, unassigned", adminAuditorTok, unassigned, "auditor_only", http.StatusForbidden},
	}
	for _, tc := range writes {
		t.Run("write: "+tc.name, func(t *testing.T) {
			status, body := call(t, http.MethodPost, "/v1/audit-notes", tc.tok, note(tc.period, tc.visibility))
			if status != tc.want {
				t.Fatalf("status %d body=%s; want %d", status, body, tc.want)
			}
		})
	}

	thread := func(period uuid.UUID) string {
		return "/v1/audit-notes/thread?audit_period_id=" + period.String() +
			"&scope_type=period&scope_id=" + period.String()
	}
	list := func(period uuid.UUID) string {
		return "/v1/audit-notes?audit_period_id=" + period.String()
	}
	reads := []struct {
		name, tok, path string
		want            int
	}{
		{"auditor thread, assigned", auditorTok, thread(assigned), http.StatusOK},
		{"auditor thread, unassigned", auditorTok, thread(unassigned), http.StatusForbidden},
		{"auditor thread, two period ids", auditorTok, thread(unassigned) + "&audit_period_id=" + assigned.String(), http.StatusForbidden},
		{"auditor thread, no period", auditorTok, "/v1/audit-notes/thread?scope_type=period", http.StatusForbidden},
		{"auditor list, assigned", auditorTok, list(assigned), http.StatusOK},
		{"auditor list, unassigned", auditorTok, list(unassigned), http.StatusForbidden},
		{"auditor that is no user, thread", machineTok, thread(assigned), http.StatusForbidden},
		{"engineer thread, any period", engineerTok, thread(unassigned), http.StatusOK},
		{"engineer who is also auditor, thread, unassigned", bothTok, thread(unassigned), http.StatusOK},
	}
	for _, tc := range reads {
		t.Run("read: "+tc.name, func(t *testing.T) {
			status, body := call(t, http.MethodGet, tc.path, tc.tok, nil)
			if status != tc.want {
				t.Fatalf("status %d body=%s; want %d", status, body, tc.want)
			}
		})
	}

	// A reply whose parent cannot be used gets one answer, whatever the
	// reason.
	create := func(t *testing.T, tok string, body map[string]any) string {
		t.Helper()
		status, out := call(t, http.MethodPost, "/v1/audit-notes", tok, body)
		if status != http.StatusCreated {
			t.Fatalf("status %d body=%s; want 201", status, out)
		}
		var created struct {
			Note struct {
				ID string `json:"id"`
			} `json:"audit_note"`
		}
		if err := json.Unmarshal([]byte(out), &created); err != nil {
			t.Fatalf("decode: %v", err)
		}
		return created.Note.ID
	}
	otherScope := note(assigned, "shared")
	otherScope["scope_id"] = uuid.NewString()
	parents := []struct{ name, id string }{
		{"unknown id", uuid.NewString()},
		{"another period", create(t, engineerTok, note(unassigned, "shared"))},
		{"another scope", create(t, engineerTok, otherScope)},
		{"another author's private note", create(t, auditorTok, note(assigned, "auditor_only"))},
	}
	var first string
	for _, p := range parents {
		t.Run("reply: "+p.name, func(t *testing.T) {
			reply := note(assigned, "shared")
			reply["parent_note_id"] = p.id
			status, out := call(t, http.MethodPost, "/v1/audit-notes", engineerTok, reply)
			if status != http.StatusBadRequest {
				t.Fatalf("status %d body=%s; want 400", status, out)
			}
			if first == "" {
				first = out
			}
			if out != first {
				t.Fatalf("body=%s; want %s", out, first)
			}
		})
	}
}

// API keys reach the notes routes through token exchange. A key bound to an
// assigned auditor acts as that auditor; a key bound to no user has no
// assignments.
func TestAuditNotes_APIKeyAccess(t *testing.T) {
	e := newEnv3223(t)
	engine, err := authz.NewEngine(context.Background(), authz.NewDBRolesResolver(e.app))
	if err != nil {
		t.Fatalf("authz.NewEngine: %v", err)
	}
	// The shared env resolves roles only; add assignments, and rebuild the
	// router, which reads the engine when it is built.
	e.srv.AttachAuthz(engine.WithAttrsResolver(auditor.NewDBAttrsResolver(e.app)), authz.NewAuditWriter(e.app))
	ts := httptest.NewServer(e.srv.HTTPHandlerForTests())
	t.Cleanup(ts.Close)
	e.url = ts.URL

	assigned := seedNotePeriod(t, e.admin, e.tenant)
	unassigned := seedNotePeriod(t, e.admin, e.tenant)
	user, session := e.person(t, e.tenant, "auditor")
	if err := auditor.NewStore(e.app).Assign(dbtest.WithTenantCtx(t, e.tenant), user.String(), assigned, "test"); err != nil {
		t.Fatalf("assign auditor: %v", err)
	}
	_, engineer := e.person(t, e.tenant, "grc_engineer")

	_, boundKey := e.issue(t, session, `{"ttl_seconds":3600,"label":"bound","roles":["auditor"]}`)
	_, unboundKey := e.storeKey(t, e.tenant, apikeystore.IssueInput{OwnerRoles: []string{"auditor"}, TTL: time.Hour})
	bound := e.token(t, boundKey)

	post := func(t *testing.T, tok string, period uuid.UUID, visibility string) (int, map[string]any) {
		t.Helper()
		return e.call(t, http.MethodPost, "/v1/audit-notes", tok, "application/json",
			`{"audit_period_id":"`+period.String()+`","scope_type":"period","scope_id":"`+period.String()+
				`","body":"walkthrough scheduled","visibility":"`+visibility+`"}`)
	}
	thread := func(period uuid.UUID) string {
		return "/v1/audit-notes/thread?audit_period_id=" + period.String() +
			"&scope_type=period&scope_id=" + period.String()
	}
	if status, out := post(t, engineer, assigned, "shared"); status != http.StatusCreated {
		t.Fatalf("seed note: %d %v", status, out)
	}

	out := e.want(t, http.StatusOK, "bound key, assigned", http.MethodGet, thread(assigned), bound)
	if out["count"] != float64(1) {
		t.Errorf("bound key thread = %v; want 1 note", out)
	}
	e.want(t, http.StatusOK, "bound key list, assigned", http.MethodGet, "/v1/audit-notes?audit_period_id="+assigned.String(), bound)
	e.want(t, http.StatusForbidden, "bound key, unassigned", http.MethodGet, thread(unassigned), bound)
	if status, out := post(t, bound, assigned, "auditor_only"); status != http.StatusCreated {
		t.Errorf("bound key auditor_only = %d %v; want 201", status, out)
	}
	e.refused(t, "unbound key", unboundKey)
	e.want(t, http.StatusUnauthorized, "unbound raw key", http.MethodGet, thread(assigned), unboundKey)
}
