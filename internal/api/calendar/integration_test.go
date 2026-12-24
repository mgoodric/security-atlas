//go:build integration

// Slice 094 — integration tests for the compliance calendar.
//
// Real Postgres + the assembled platform router so the tests exercise the
// full request path: tenancy middleware, RLS, the sqlc query layer.
//
// Run with:
//
//	go test -tags=integration -race ./internal/api/calendar/...
//
// Requires DATABASE_URL_APP (atlas_app role) and DATABASE_URL (admin role).
//
// Coverage maps to slice 094's AC-17 / AC-17a / AC-18 / AC-19:
//
//	ISC-94-1  RLS: tenant A's exception does NOT appear in tenant B's calendar
//	ISC-94-2  RLS: tenant A's control-cadence event does NOT appear in tenant B
//	ISC-94-3  cadence math: control with last_evaluated_at = now() - 88d &
//	          freshness_class=quarterly emits due-soon at last+120d
//	ISC-94-4  cadence math: control with last_evaluated_at NULL emits status=overdue
//	ISC-94-5  truncation: 501-event seed yields truncated=true + next_from
//	ISC-94-6  ICS feed: response validates as RFC 5545 (envelope + VEVENTs)
//	ISC-94-7  ICS auth: missing token -> 401; non-calendar-scope token -> 403

package calendar_test

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/mgoodric/security-atlas/internal/api"
	"github.com/mgoodric/security-atlas/internal/api/liveroletest"
	"github.com/mgoodric/security-atlas/internal/dbtest"
)

// ----- harness -----

// Slice 435 / 742: the appDSN/adminDSN/openPool pool/DSN boilerplate this file
// used to re-derive now lives in the shared internal/dbtest harness (NewAppPool
// = RLS-enforcing atlas_app default; NewMigratePool = privileged BYPASSRLS for
// seeding + freshTenant cleanup).

// freshTenant returns a new tenant id and registers a cleanup that
// removes every row this slice's tests can create under it.
func freshTenant(t *testing.T, admin *pgxpool.Pool) string {
	t.Helper()
	return dbtest.SeedTenant(t, admin,
		"control_evaluations",
		"exceptions",
		"controls",
		"policies",
		"vendors",
		"audit_periods",
	)
}

// seedFrameworkVersion seeds the minimum catalog rows for an audit_period FK.
func seedFrameworkVersion(t *testing.T, admin *pgxpool.Pool) uuid.UUID {
	t.Helper()
	ctx := context.Background()
	fwID := uuid.New()
	fvID := uuid.New()
	slug := "test-fw-" + uuid.NewString()[:8]
	if _, err := admin.Exec(ctx, `
		INSERT INTO frameworks (id, tenant_id, name, slug, issuer)
		VALUES ($1, NULL, $2, $3, 'test-issuer')
	`, fwID, "Test framework", slug); err != nil {
		t.Fatalf("seed framework: %v", err)
	}
	if _, err := admin.Exec(ctx, `
		INSERT INTO framework_versions (id, tenant_id, framework_id, version, status)
		VALUES ($1, NULL, $2, '1.0', 'current')
	`, fvID, fwID); err != nil {
		t.Fatalf("seed framework_version: %v", err)
	}
	t.Cleanup(func() {
		_, _ = admin.Exec(context.Background(), `DELETE FROM audit_periods WHERE framework_version_id = $1`, fvID)
		_, _ = admin.Exec(context.Background(), `DELETE FROM frameworks WHERE id = $1`, fwID)
	})
	return fvID
}

func seedAuditPeriod(t *testing.T, admin *pgxpool.Pool, tenant string, fvID uuid.UUID, end time.Time) {
	t.Helper()
	if _, err := admin.Exec(context.Background(), `
		INSERT INTO audit_periods (
			id, tenant_id, name, framework_version_id,
			period_start, period_end, status, created_by
		)
		VALUES ($1, $2, 'test audit', $3, $4, $5, 'open', 'tester')
	`, uuid.New(), tenant, fvID, end.Add(-90*24*time.Hour), end); err != nil {
		t.Fatalf("seed audit_period: %v", err)
	}
}

func seedControlWithCadence(t *testing.T, admin *pgxpool.Pool, tenant string, freshnessClass string) uuid.UUID {
	t.Helper()
	ctrlID := uuid.New()
	if _, err := admin.Exec(context.Background(), `
		INSERT INTO controls (
			id, tenant_id, title, control_family, implementation_type,
			bundle_id, evidence_queries, applicability_expr, freshness_class,
			lifecycle_state
		)
		VALUES ($1, $2, 'test cadence control', 'AAA', 'manual_periodic',
		        $3, '[]'::jsonb, 'true', $4, 'active')
	`, ctrlID, tenant, "test-bundle-094-"+ctrlID.String(), freshnessClass); err != nil {
		t.Fatalf("seed control: %v", err)
	}
	return ctrlID
}

func seedException(t *testing.T, admin *pgxpool.Pool, tenant string, ctrlID uuid.UUID, expiresAt time.Time) {
	t.Helper()
	if _, err := admin.Exec(context.Background(), `
		INSERT INTO exceptions (
			id, tenant_id, control_id, scope_cell_predicate,
			justification, requested_by, requested_at, expires_at, activated_at, status
		)
		VALUES ($1, $2, $3, '{}'::jsonb,
		        'test exception', 'tester', now(), $4, now(), 'active')
	`, uuid.New(), tenant, ctrlID, expiresAt); err != nil {
		t.Fatalf("seed exception: %v", err)
	}
}

// seedControlWithSCF inserts a control with an explicit scf_id (the SCF
// anchor code) and a known title so slice 732's exception-label JOIN can
// be asserted. A blank scfID exercises the AC-2 no-SCF-code fallback path.
func seedControlWithSCF(t *testing.T, admin *pgxpool.Pool, tenant, scfID, title string) uuid.UUID {
	t.Helper()
	ctrlID := uuid.New()
	var scfArg any
	if scfID == "" {
		scfArg = nil
	} else {
		scfArg = scfID
	}
	if _, err := admin.Exec(context.Background(), `
		INSERT INTO controls (
			id, tenant_id, scf_id, title, control_family, implementation_type,
			bundle_id, evidence_queries, applicability_expr, freshness_class,
			lifecycle_state
		)
		VALUES ($1, $2, $3, $4, 'AAA', 'manual_periodic',
		        $5, '[]'::jsonb, 'true', 'quarterly', 'active')
	`, ctrlID, tenant, scfArg, title, "test-bundle-732-"+ctrlID.String()); err != nil {
		t.Fatalf("seed control with scf: %v", err)
	}
	return ctrlID
}

// seedVendor inserts a vendor with a last_review_date and review_cadence so
// the calendar's vendor-review branch (slice 675) projects a next-review
// event at last_review_date + cadence. Returns the vendor id.
func seedVendor(t *testing.T, admin *pgxpool.Pool, tenant string, name string, lastReview time.Time, cadence string) uuid.UUID {
	t.Helper()
	vendorID := uuid.New()
	if _, err := admin.Exec(context.Background(), `
		INSERT INTO vendors (
			id, tenant_id, name, criticality, review_cadence, last_review_date
		)
		VALUES ($1, $2, $3, 'high', $4, $5)
	`, vendorID, tenant, name, cadence, lastReview); err != nil {
		t.Fatalf("seed vendor: %v", err)
	}
	return vendorID
}

func seedEvaluation(t *testing.T, admin *pgxpool.Pool, tenant string, ctrlID uuid.UUID, evaluatedAt time.Time) {
	t.Helper()
	if _, err := admin.Exec(context.Background(), `
		INSERT INTO control_evaluations (
			id, tenant_id, control_id, eval_run_id, evaluated_at,
			result, freshness_status, evidence_count_in_window, trigger
		)
		VALUES ($1, $2, $3, $4, $5, 'pass', 'fresh', 1, 'manual')
	`, uuid.New(), tenant, ctrlID, uuid.New(), evaluatedAt); err != nil {
		t.Fatalf("seed control_evaluation: %v", err)
	}
}

type testEnv struct {
	server *httptest.Server
	bearer string
	// calendarToken is a credstore-issued opaque bearer used by
	// `GET /v1/calendar.ics?token=...`. The calendar.ics handler
	// authenticates via `h.creds.Authenticate` (slice 091); slice
	// 197 left that path on credstore intentionally because calendar
	// clients (Google / Apple / Outlook) cannot exchange JWTs. The
	// scope-mismatch integration test asserts a wrong-scope credstore
	// token returns 403.
	calendarToken string
	tenant        string
	srv           *api.Server
}

func testServer(t *testing.T, app *pgxpool.Pool, tenant string) testEnv {
	t.Helper()
	srv := api.New(api.Config{})
	srv.AttachDB(app)
	liveroletest.Attach(t, srv, app)
	// #3016: a seeded grc_engineer with a live grant, on the real engine,
	// for the Authorization-header gated routes (/v1/calendar,
	// /v1/calendar/subscription). The engine filters each source by the
	// caller's reads (#2130, #2232), and these tests list every source, so
	// the caller reads them all. This harness used a control_owner claim
	// with no engine, which saw risks, vendors and exceptions that a live
	// control_owner does not (access_integration_test.go).
	bearer := liveroletest.Bearer(t, srv, tenant, "grc_engineer")
	// Slice 091 path: a separate credstore opaque bearer drives the
	// `?token=` URL parameter on /v1/calendar.ics. The owner credential
	// has no calendar scope — the scope-mismatch test relies on that.
	_, calendarToken, err := srv.IssueBootstrapOwnerCredential(tenant, []string{"control_owner"})
	if err != nil {
		t.Fatalf("IssueBootstrapOwnerCredential (calendar token): %v", err)
	}
	h := srv.HTTPHandlerForTests()
	if h == nil {
		t.Fatal("HTTPHandlerForTests returned nil — DB pool not attached")
	}
	ts := httptest.NewServer(h)
	t.Cleanup(ts.Close)
	return testEnv{server: ts, bearer: bearer, calendarToken: calendarToken, tenant: tenant, srv: srv}
}

func get(t *testing.T, env testEnv, path string) (*http.Response, []byte) {
	t.Helper()
	req, err := http.NewRequest(http.MethodGet, env.server.URL+path, nil)
	if err != nil {
		t.Fatalf("new request: %v", err)
	}
	req.Header.Set("Authorization", "Bearer "+env.bearer)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("GET %s: %v", path, err)
	}
	body := make([]byte, 0, 8192)
	buf := make([]byte, 4096)
	for {
		n, err := resp.Body.Read(buf)
		if n > 0 {
			body = append(body, buf[:n]...)
		}
		if err != nil {
			break
		}
	}
	_ = resp.Body.Close()
	return resp, body
}

func decodeJSON(t *testing.T, body []byte) map[string]any {
	t.Helper()
	var m map[string]any
	if err := json.Unmarshal(body, &m); err != nil {
		t.Fatalf("decode JSON: %v (body=%q)", err, string(body))
	}
	return m
}

// ----- ISC-94-1 + 94-2: RLS isolation across tenants -----

func TestCalendar_RLSIsolatesExceptionsAcrossTenants(t *testing.T) {
	admin := dbtest.NewMigratePool(t)
	app := dbtest.NewAppPool(t)

	tenantA := freshTenant(t, admin)
	tenantB := freshTenant(t, admin)

	// Tenant A has one control + one exception expiring in 10 days.
	now := time.Now().UTC()
	ctrlA := seedControlWithCadence(t, admin, tenantA, "quarterly")
	seedException(t, admin, tenantA, ctrlA, now.Add(10*24*time.Hour))

	// Tenant B has no events.
	envB := testServer(t, app, tenantB)
	resp, body := get(t, envB, "/v1/calendar?types=exception")
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("calendar GET: status=%d body=%s", resp.StatusCode, string(body))
	}
	got := decodeJSON(t, body)
	events := got["events"].([]any)
	if len(events) != 0 {
		t.Errorf("tenant B sees %d exceptions; expected 0 (cross-tenant leak)", len(events))
	}

	// Tenant A sees its own.
	envA := testServer(t, app, tenantA)
	respA, bodyA := get(t, envA, "/v1/calendar?types=exception")
	if respA.StatusCode != http.StatusOK {
		t.Fatalf("calendar GET (A): status=%d body=%s", respA.StatusCode, string(bodyA))
	}
	gotA := decodeJSON(t, bodyA)
	eventsA := gotA["events"].([]any)
	if len(eventsA) != 1 {
		t.Errorf("tenant A sees %d exceptions; expected 1", len(eventsA))
	}
}

// TestCalendar_ExceptionTitleUsesSCFCodeNotUUID is the slice 732 AC-5
// acceptance test: an exception on a control with a known SCF code renders
// "Exception on <scf_code> — <control name>" and NEVER the raw control
// UUID. The label is built in the calendar SQL JOIN (single source of
// truth); the handler passes it through verbatim.
func TestCalendar_ExceptionTitleUsesSCFCodeNotUUID(t *testing.T) {
	admin := dbtest.NewMigratePool(t)
	app := dbtest.NewAppPool(t)

	tenant := freshTenant(t, admin)
	now := time.Now().UTC()

	ctrl := seedControlWithSCF(t, admin, tenant, "MON-04", "Access Control Policy")
	seedException(t, admin, tenant, ctrl, now.Add(10*24*time.Hour))

	env := testServer(t, app, tenant)
	resp, body := get(t, env, "/v1/calendar?types=exception")
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("calendar GET: status=%d body=%s", resp.StatusCode, string(body))
	}
	got := decodeJSON(t, body)
	events := got["events"].([]any)
	if len(events) != 1 {
		t.Fatalf("expected 1 exception event, got %d: %s", len(events), string(body))
	}
	title := events[0].(map[string]any)["title"].(string)

	const wantTitle = "Exception on MON-04 — Access Control Policy"
	if title != wantTitle {
		t.Errorf("exception title = %q; want %q", title, wantTitle)
	}
	if strings.Contains(title, ctrl.String()) {
		t.Errorf("exception title leaked the raw control UUID: %q", title)
	}
}

// TestCalendar_ExceptionTitleFallsBackWhenNoSCFCode is the slice 732 AC-2
// edge case: a control with NO SCF code falls back to "Exception on
// <control name>" — it must still never print a bare UUID.
func TestCalendar_ExceptionTitleFallsBackWhenNoSCFCode(t *testing.T) {
	admin := dbtest.NewMigratePool(t)
	app := dbtest.NewAppPool(t)

	tenant := freshTenant(t, admin)
	now := time.Now().UTC()

	ctrl := seedControlWithSCF(t, admin, tenant, "", "Custom unmapped control")
	seedException(t, admin, tenant, ctrl, now.Add(10*24*time.Hour))

	env := testServer(t, app, tenant)
	resp, body := get(t, env, "/v1/calendar?types=exception")
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("calendar GET: status=%d body=%s", resp.StatusCode, string(body))
	}
	got := decodeJSON(t, body)
	events := got["events"].([]any)
	if len(events) != 1 {
		t.Fatalf("expected 1 exception event, got %d: %s", len(events), string(body))
	}
	title := events[0].(map[string]any)["title"].(string)

	const wantTitle = "Exception on Custom unmapped control"
	if title != wantTitle {
		t.Errorf("fallback exception title = %q; want %q", title, wantTitle)
	}
	if strings.Contains(title, ctrl.String()) {
		t.Errorf("fallback exception title leaked the raw control UUID: %q", title)
	}
}

func TestCalendar_RLSIsolatesControlCadenceAcrossTenants(t *testing.T) {
	admin := dbtest.NewMigratePool(t)
	app := dbtest.NewAppPool(t)

	tenantA := freshTenant(t, admin)
	tenantB := freshTenant(t, admin)

	// Tenant A: control with cadence and a recent evaluation that puts
	// next_due_at firmly inside the default 90-day window.
	now := time.Now().UTC()
	ctrlA := seedControlWithCadence(t, admin, tenantA, "quarterly")     // 120d cadence
	seedEvaluation(t, admin, tenantA, ctrlA, now.Add(-30*24*time.Hour)) // due in 90d

	envB := testServer(t, app, tenantB)
	resp, body := get(t, envB, "/v1/calendar?types=control")
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("calendar GET: status=%d body=%s", resp.StatusCode, string(body))
	}
	got := decodeJSON(t, body)
	events := got["events"].([]any)
	if len(events) != 0 {
		t.Errorf("tenant B sees %d control events; expected 0 (cross-tenant leak)", len(events))
	}
}

// ----- ISC-94-3 + 94-4: cadence math -----

func TestCalendar_ControlCadenceMathDueSoon(t *testing.T) {
	admin := dbtest.NewMigratePool(t)
	app := dbtest.NewAppPool(t)

	tenant := freshTenant(t, admin)
	now := time.Now().UTC()

	ctrl := seedControlWithCadence(t, admin, tenant, "quarterly") // 120d cadence
	// last_evaluated_at = 110 days ago -> next_due_at = 10 days from now -> due-soon
	seedEvaluation(t, admin, tenant, ctrl, now.Add(-110*24*time.Hour))

	env := testServer(t, app, tenant)
	resp, body := get(t, env, "/v1/calendar?types=control")
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("calendar GET: status=%d body=%s", resp.StatusCode, string(body))
	}
	got := decodeJSON(t, body)
	events := got["events"].([]any)
	if len(events) == 0 {
		t.Fatalf("expected at least one control event, got 0; body=%s", string(body))
	}
	first := events[0].(map[string]any)
	if first["status"] != "due-soon" {
		t.Errorf("status=%v want=due-soon", first["status"])
	}
	if first["type"] != "control" {
		t.Errorf("type=%v want=control", first["type"])
	}
	if first["cadence"] != "quarterly" {
		t.Errorf("cadence=%v want=quarterly", first["cadence"])
	}
}

func TestCalendar_ControlCadenceMathOverdueWhenNeverEvaluated(t *testing.T) {
	admin := dbtest.NewMigratePool(t)
	app := dbtest.NewAppPool(t)

	tenant := freshTenant(t, admin)
	// Control with cadence but NO evaluations -> status=overdue at now().
	seedControlWithCadence(t, admin, tenant, "quarterly")

	env := testServer(t, app, tenant)
	resp, body := get(t, env, "/v1/calendar?types=control")
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("calendar GET: status=%d body=%s", resp.StatusCode, string(body))
	}
	got := decodeJSON(t, body)
	events := got["events"].([]any)
	if len(events) == 0 {
		t.Fatalf("expected an overdue control event for never-evaluated control; got 0; body=%s", string(body))
	}
	first := events[0].(map[string]any)
	if first["status"] != "overdue" {
		t.Errorf("status=%v want=overdue (never-evaluated control)", first["status"])
	}
}

// ----- Slice 675: calendar agenda sources vendor reviews (AC-1 / AC-5) -----

// TestCalendar_SurfacesVendorReviews is the slice-675 regression guard: a
// vendor with a last_review_date + cadence whose next review falls in the
// default window appears in the agenda with type=vendor. Before slice 675
// the calendar's UNION had no vendor branch, so this returned 0 events.
func TestCalendar_SurfacesVendorReviews(t *testing.T) {
	admin := dbtest.NewMigratePool(t)
	app := dbtest.NewAppPool(t)

	tenant := freshTenant(t, admin)
	now := time.Now().UTC()

	// last_review_date 30 days ago + quarterly cadence => next review in ~62
	// days, inside the default 90-day forward window.
	seedVendor(t, admin, tenant, "Acme Cloud", now.Add(-30*24*time.Hour), "quarterly")

	env := testServer(t, app, tenant)
	resp, body := get(t, env, "/v1/calendar?types=vendor")
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("calendar GET: status=%d body=%s", resp.StatusCode, string(body))
	}
	got := decodeJSON(t, body)
	events := got["events"].([]any)
	if len(events) != 1 {
		t.Fatalf("expected 1 vendor-review event, got %d; body=%s", len(events), string(body))
	}
	first := events[0].(map[string]any)
	if first["type"] != "vendor" {
		t.Errorf("type=%v want=vendor", first["type"])
	}
	if !strings.Contains(first["title"].(string), "Acme Cloud") {
		t.Errorf("title=%v want to contain vendor name", first["title"])
	}
	if first["related_entity_kind"] != "vendor" {
		t.Errorf("related_entity_kind=%v want=vendor", first["related_entity_kind"])
	}
}

// TestCalendar_AgendaSourcesAllDashboardTypes is the AC-5 acceptance test: a
// tenant with an audit period + a vendor review + an exception shows ALL
// three in the agenda (the demo-audit bug was: exceptions only).
func TestCalendar_AgendaSourcesAllDashboardTypes(t *testing.T) {
	admin := dbtest.NewMigratePool(t)
	app := dbtest.NewAppPool(t)

	tenant := freshTenant(t, admin)
	fvID := seedFrameworkVersion(t, admin)
	now := time.Now().UTC()

	// One of each: audit period closing in 30d, vendor review due in ~62d,
	// exception expiring in 10d. All inside the default 90-day window.
	seedAuditPeriod(t, admin, tenant, fvID, now.Add(30*24*time.Hour))
	seedVendor(t, admin, tenant, "Globex SaaS", now.Add(-30*24*time.Hour), "quarterly")
	ctrl := seedControlWithCadence(t, admin, tenant, "annual")
	seedException(t, admin, tenant, ctrl, now.Add(10*24*time.Hour))

	env := testServer(t, app, tenant)
	// No types filter => all sources.
	resp, body := get(t, env, "/v1/calendar?types=audit,vendor,exception")
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("calendar GET: status=%d body=%s", resp.StatusCode, string(body))
	}
	got := decodeJSON(t, body)
	events := got["events"].([]any)

	seen := map[string]bool{}
	for _, e := range events {
		ev := e.(map[string]any)
		seen[ev["type"].(string)] = true
	}
	for _, want := range []string{"audit", "vendor", "exception"} {
		if !seen[want] {
			t.Errorf("agenda missing event type %q; types seen=%v body=%s", want, seen, string(body))
		}
	}
}

// TestCalendar_DefaultWindowIncludesToday asserts #3326: with no `from`, as
// the agenda asks, an item stored as 00:00 UTC today is listed.
func TestCalendar_DefaultWindowIncludesToday(t *testing.T) {
	admin := dbtest.NewMigratePool(t)
	app := dbtest.NewAppPool(t)
	tenant := freshTenant(t, admin)
	fvID := seedFrameworkVersion(t, admin)
	y, m, d := time.Now().UTC().Date()
	seedAuditPeriod(t, admin, tenant, fvID, time.Date(y, m, d, 0, 0, 0, 0, time.UTC))

	env := testServer(t, app, tenant)
	resp, body := get(t, env, "/v1/calendar?types=audit")
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("status=%d body=%s", resp.StatusCode, body)
	}
	if events, _ := decodeJSON(t, body)["events"].([]any); len(events) != 1 {
		t.Fatalf("events=%d want 1: %s", len(events), body)
	}
}

// ----- ISC-94-5: truncation flag fires at the 500-event threshold -----

func TestCalendar_TruncationFiresAt500Events(t *testing.T) {
	admin := dbtest.NewMigratePool(t)
	app := dbtest.NewAppPool(t)

	tenant := freshTenant(t, admin)
	now := time.Now().UTC()

	// Seed 501 controls with cadence that ALL fall in the default 90-day
	// window. Use freshness_class=monthly (90d cadence) and
	// last_evaluated_at = 1 to 501 hours ago so each falls at a unique
	// time on the calendar.
	for i := 0; i < 501; i++ {
		ctrl := seedControlWithCadence(t, admin, tenant, "monthly")
		// last_evaluated_at i hours ago -> due_at = 90d - i hours from now
		seedEvaluation(t, admin, tenant, ctrl, now.Add(-time.Duration(i+1)*time.Hour))
	}

	env := testServer(t, app, tenant)
	// Generous window to capture all 501.
	resp, body := get(t, env, "/v1/calendar?from="+now.Add(24*time.Hour).Format("2006-01-02")+"&to="+now.Add(120*24*time.Hour).Format("2006-01-02"))
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("calendar GET: status=%d body=%s", resp.StatusCode, string(body))
	}
	got := decodeJSON(t, body)
	events := got["events"].([]any)
	if len(events) != 500 {
		t.Errorf("events length=%d want=500 (truncated)", len(events))
	}
	if got["truncated"] != true {
		t.Errorf("truncated=%v want=true", got["truncated"])
	}
	if _, ok := got["next_from"]; !ok {
		t.Error("expected next_from cursor in truncated response")
	}
}

// ----- ISC-94-6: ICS feed validates as RFC 5545 -----

func TestCalendarICS_FeedShapeValidates(t *testing.T) {
	admin := dbtest.NewMigratePool(t)
	app := dbtest.NewAppPool(t)

	tenant := freshTenant(t, admin)
	fvID := seedFrameworkVersion(t, admin)
	now := time.Now().UTC()
	seedAuditPeriod(t, admin, tenant, fvID, now.Add(30*24*time.Hour))

	env := testServer(t, app, tenant)

	// First mint a calendar token via POST /v1/calendar/subscription.
	subReq, _ := http.NewRequest(http.MethodPost, env.server.URL+"/v1/calendar/subscription", nil)
	subReq.Header.Set("Authorization", "Bearer "+env.bearer)
	subResp, err := http.DefaultClient.Do(subReq)
	if err != nil {
		t.Fatalf("subscribe POST: %v", err)
	}
	if subResp.StatusCode != http.StatusCreated {
		t.Fatalf("subscribe POST status=%d", subResp.StatusCode)
	}
	var subBody map[string]any
	_ = json.NewDecoder(subResp.Body).Decode(&subBody)
	_ = subResp.Body.Close()

	urlStr, ok := subBody["url"].(string)
	if !ok || urlStr == "" {
		t.Fatalf("subscribe response missing url; got=%+v", subBody)
	}
	// Extract just the token.
	if !strings.Contains(urlStr, "?token=") {
		t.Fatalf("unexpected url shape: %q", urlStr)
	}
	token := urlStr[strings.Index(urlStr, "?token=")+len("?token="):]

	icsURL := fmt.Sprintf("%s/v1/calendar.ics?token=%s", env.server.URL, token)
	icsResp, err := http.Get(icsURL)
	if err != nil {
		t.Fatalf("ICS GET: %v", err)
	}
	if icsResp.StatusCode != http.StatusOK {
		t.Fatalf("ICS status=%d", icsResp.StatusCode)
	}
	if ct := icsResp.Header.Get("Content-Type"); !strings.HasPrefix(ct, "text/calendar") {
		t.Errorf("Content-Type=%q want text/calendar", ct)
	}
	if cc := icsResp.Header.Get("Cache-Control"); !strings.Contains(cc, "private") || !strings.Contains(cc, "max-age=300") {
		t.Errorf("Cache-Control=%q want private+max-age=300", cc)
	}

	body := make([]byte, 0, 8192)
	buf := make([]byte, 4096)
	for {
		n, err := icsResp.Body.Read(buf)
		if n > 0 {
			body = append(body, buf[:n]...)
		}
		if err != nil {
			break
		}
	}
	_ = icsResp.Body.Close()

	bodyStr := string(body)
	// Minimal RFC 5545 envelope checks.
	for _, want := range []string{
		"BEGIN:VCALENDAR\r\n",
		"VERSION:2.0\r\n",
		"PRODID:",
		"BEGIN:VEVENT\r\n",
		"UID:audit-",
		"DTSTART;VALUE=DATE:",
		"DTSTAMP:",
		"END:VEVENT\r\n",
		"END:VCALENDAR\r\n",
	} {
		if !strings.Contains(bodyStr, want) {
			t.Errorf("ICS feed missing required token %q in body:\n%s", want, bodyStr)
		}
	}
	// No blank lines mid-feed (would break parsers).
	if strings.Contains(bodyStr, "\r\n\r\n") {
		t.Errorf("ICS feed contains blank line:\n%s", bodyStr)
	}
}

// ----- ISC-94-7: ICS auth rejects missing token + non-calendar-scope tokens -----

func TestCalendarICS_RejectsMissingToken(t *testing.T) {
	admin := dbtest.NewMigratePool(t)
	app := dbtest.NewAppPool(t)
	tenant := freshTenant(t, admin)

	env := testServer(t, app, tenant)
	resp, err := http.Get(env.server.URL + "/v1/calendar.ics")
	if err != nil {
		t.Fatalf("ICS GET: %v", err)
	}
	if resp.StatusCode != http.StatusUnauthorized {
		t.Errorf("status=%d want=401 (no token)", resp.StatusCode)
	}
}

func TestCalendarICS_RejectsNonCalendarScopeToken(t *testing.T) {
	admin := dbtest.NewMigratePool(t)
	app := dbtest.NewAppPool(t)
	tenant := freshTenant(t, admin)

	env := testServer(t, app, tenant)
	// env.calendarToken is an owner credstore bearer — NOT scoped for
	// calendar. (Slice 197: the JWT-bearer env.bearer cannot be used
	// here because /v1/calendar.ics authenticates via credstore lookup.)
	resp, err := http.Get(env.server.URL + "/v1/calendar.ics?token=" + env.calendarToken)
	if err != nil {
		t.Fatalf("ICS GET: %v", err)
	}
	if resp.StatusCode != http.StatusForbidden {
		t.Errorf("status=%d want=403 (token wrong scope)", resp.StatusCode)
	}
}

// #3016: the harness runs the real engine. calendar.rego admits every
// role, so the engine's refusal is for a person who holds none (every
// grant revoked): its own "forbidden" body, which no handler returns.
func TestCalendar_UngrantedPersonRefusedByAuthz(t *testing.T) {
	admin := dbtest.NewMigratePool(t)
	app := dbtest.NewAppPool(t)
	tenant := freshTenant(t, admin)

	env := testServer(t, app, tenant)
	env.bearer = liveroletest.Bearer(t, env.srv, tenant)
	resp, body := get(t, env, "/v1/calendar")
	if resp.StatusCode != http.StatusForbidden || !strings.Contains(string(body), `"error":"forbidden"`) {
		t.Fatalf("ungranted GET /v1/calendar: status %d body=%s; want 403 forbidden", resp.StatusCode, body)
	}
}

// #3344: exception and control-review titles lead with the own ID; a
// control without one reads as before.
func TestCalendar_TitlesNameControlByOwnID(t *testing.T) {
	admin := dbtest.NewMigratePool(t)
	app := dbtest.NewAppPool(t)
	tenant := freshTenant(t, admin)
	own := seedControlWithSCF(t, admin, tenant, "MON-04", "Own control")
	seedControlWithSCF(t, admin, tenant, "MON-05", "Plain control")
	if _, err := admin.Exec(context.Background(), `UPDATE controls SET external_refs = $2::jsonb WHERE id = $1`,
		own, `[{"system":"organisation","kind":"reference","id":"ACME-21"}]`); err != nil {
		t.Fatalf("set own ID: %v", err)
	}
	seedException(t, admin, tenant, own, time.Now().UTC().Add(10*24*time.Hour))

	env := testServer(t, app, tenant)
	resp, body := get(t, env, "/v1/calendar?types=exception,control")
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("calendar GET: status=%d body=%s", resp.StatusCode, string(body))
	}
	var titles []string
	for _, e := range decodeJSON(t, body)["events"].([]any) {
		titles = append(titles, e.(map[string]any)["title"].(string))
	}
	for _, want := range []string{
		"Exception on ACME-21 — Own control",
		"Control review: ACME-21 — Own control",
		"Control review: Plain control",
	} {
		if !slices.Contains(titles, want) {
			t.Errorf("title %q missing from %q", want, titles)
		}
	}
}
