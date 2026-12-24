//go:build integration

package api_test

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/mgoodric/security-atlas/internal/api/adminauditlog"
	"github.com/mgoodric/security-atlas/internal/api/adminauditperiods"
	"github.com/mgoodric/security-atlas/internal/api/adminvendors"
	"github.com/mgoodric/security-atlas/internal/api/anchors"
	"github.com/mgoodric/security-atlas/internal/api/audit"
	"github.com/mgoodric/security-atlas/internal/api/authctx"
	"github.com/mgoodric/security-atlas/internal/api/controls"
	"github.com/mgoodric/security-atlas/internal/api/credstore"
	"github.com/mgoodric/security-atlas/internal/api/dashboardexport"
	"github.com/mgoodric/security-atlas/internal/api/evidence"
	"github.com/mgoodric/security-atlas/internal/api/exceptions"
	"github.com/mgoodric/security-atlas/internal/api/policies"
	"github.com/mgoodric/security-atlas/internal/api/risks"
	"github.com/mgoodric/security-atlas/internal/authz"
	"github.com/mgoodric/security-atlas/internal/tenancy"
)

// failingReads makes matching statements fail, by pointing the connection at
// an empty schema just before they run. Every other statement, the activity
// log insert included, sees the normal schema.
type failingReads struct{ match string }

func (f failingReads) TraceQueryStart(ctx context.Context, c *pgx.Conn, d pgx.TraceQueryStartData) context.Context {
	stmt := "RESET search_path"
	if strings.Contains(d.SQL, f.match) && !strings.Contains(d.SQL, "InsertMeAuditLog") {
		stmt = "SET search_path TO nowhere"
	}
	// Errors are expected inside an aborted transaction.
	_, _ = c.PgConn().Exec(ctx, stmt).ReadAll()
	return ctx
}

func (failingReads) TraceQueryEnd(context.Context, *pgx.Conn, pgx.TraceQueryEndData) {}

type failingWriter struct{ *httptest.ResponseRecorder }

func (failingWriter) Write([]byte) (int, error) { return 0, errors.New("sample writer detail") }

// readingSource is a dashboard source whose one read can be made to fail.
type readingSource struct{ pool *pgxpool.Pool }

func (s readingSource) Snapshot(ctx context.Context, _ dashboardexport.UpcomingTypes) (dashboardexport.Snapshot, error) {
	_, err := s.pool.Exec(ctx, "SELECT 1 FROM controls LIMIT 0")
	return dashboardexport.Snapshot{}, err
}

type failingRoles struct{}

func (failingRoles) RolesFor(context.Context, string, string) ([]authz.Role, error) {
	return nil, errors.New("sample resolver detail")
}

func exportHandlers(pool *pgxpool.Pool) map[string]http.HandlerFunc {
	return map[string]http.HandlerFunc{
		"activity log":     adminauditlog.New(pool).ExportUnified,
		"audit periods":    adminauditperiods.New(pool).ExportAuditPeriods,
		"dashboard":        dashboardexport.NewHandler(pool, readingSource{pool}).ExportDashboard,
		"vendors":          adminvendors.New(pool).ExportVendors,
		"anchors":          anchors.NewExportHandler(pool).ExportAnchors,
		"samples":          audit.NewSamplesExportHandler(pool).ExportSamples,
		"controls":         controls.NewExportHandler(pool).ExportControls,
		"controls history": controls.NewHistoryExportHandler(pool).ExportControlsHistory,
		"evidence":         evidence.NewExportHandler(pool).ExportEvidence,
		"exceptions":       exceptions.NewExportHandler(pool).ExportExceptions,
		"policies":         policies.NewExportHandler(pool).ExportPolicies,
		"risks":            risks.NewExportHandler(pool).ExportRisks,
	}
}

func exportPool(t *testing.T, tracer pgx.QueryTracer) *pgxpool.Pool {
	t.Helper()
	dsn := os.Getenv("DATABASE_URL_APP")
	if dsn == "" {
		t.Skip("DATABASE_URL_APP unset")
	}
	cfg, err := pgxpool.ParseConfig(dsn)
	if err != nil {
		t.Fatalf("parse dsn: %v", err)
	}
	cfg.ConnConfig.Tracer = tracer
	pool, err := pgxpool.NewWithConfig(t.Context(), cfg)
	if err != nil {
		t.Fatalf("pool: %v", err)
	}
	t.Cleanup(pool.Close)
	return pool
}

// runExport calls h and returns the log it wrote and the one activity-log row
// it stored.
func runExport(t *testing.T, h http.HandlerFunc, w http.ResponseWriter, admin bool) (logs, result, reason string) {
	t.Helper()
	tenant := uuid.New()
	ctx, err := tenancy.WithTenant(t.Context(), tenant.String())
	if err != nil {
		t.Fatalf("tenant context: %v", err)
	}
	ctx = authctx.WithCredential(ctx, credstore.Credential{
		ID: "test", UserID: uuid.NewString(), TenantID: tenant.String(), IsAdmin: admin,
	})

	var buf bytes.Buffer
	prev := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(&buf, nil)))
	defer slog.SetDefault(prev)
	h(w, httptest.NewRequest(http.MethodGet, "/export?format=csv&from=2030-01-01T00:00:00Z&to=2030-01-02T00:00:00Z", nil).WithContext(ctx))

	tx, err := exportPool(t, nil).Begin(ctx)
	if err != nil {
		t.Fatalf("begin: %v", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	if err := tenancy.ApplyTenant(ctx, tx); err != nil {
		t.Fatalf("apply tenant: %v", err)
	}
	rows, err := tx.Query(ctx, `SELECT after->>'result', after->>'reason' FROM me_audit_log WHERE tenant_id = $1`, tenant)
	if err != nil {
		t.Fatalf("read activity log: %v", err)
	}
	defer rows.Close()
	n := 0
	for ; rows.Next(); n++ {
		if err := rows.Scan(&result, &reason); err != nil {
			t.Fatalf("scan: %v", err)
		}
	}
	if n != 1 {
		t.Fatalf("activity log rows = %d (%v), want 1; log:\n%s", n, rows.Err(), buf.String())
	}
	return buf.String(), result, reason
}

// assertFixedReason checks that the row holds the fixed text and that the
// cause is on exactly one log line, under the request ID the row names.
func assertFixedReason(t *testing.T, logs, reason, cause string) {
	t.Helper()
	id, ok := strings.CutPrefix(reason, "internal error (request_id ")
	id, closed := strings.CutSuffix(id, ")")
	if _, err := uuid.Parse(id); !ok || !closed || err != nil {
		t.Fatalf("reason = %q, want the fixed text with a request ID", reason)
	}
	var lines []string
	for line := range strings.Lines(logs) {
		if strings.Contains(line, cause) {
			lines = append(lines, line)
		}
	}
	if len(lines) != 1 || !strings.Contains(lines[0], id) {
		t.Errorf("want one log line with %q and request ID %s, got:\n%s", cause, id, logs)
	}
}

func TestExportReadFailureStoresFixedReason(t *testing.T) {
	type failure struct {
		export, match, result string
		admin                 bool
	}
	cases := map[string]failure{
		"anchors, second read":     {"anchors", "ListAllFwToScfEdgesForExport", "error:query", true},
		"activity log, role check": {"activity log", "HasUnifiedAuditLogRole", "error:role_probe", false},
		"vendors, owner names":     {"vendors", "ListTenantUserNames", "error:db", true},
	}
	for name := range exportHandlers(nil) {
		cases[name] = failure{name, "FROM ", "error:query", true}
	}
	for name, result := range map[string]string{
		"activity log": "error:tx", "audit periods": "error:db",
		"dashboard": "error:snapshot", "vendors": "error:db",
	} {
		cases[name] = failure{name, "FROM ", result, true}
	}

	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			h := exportHandlers(exportPool(t, failingReads{tc.match}))[tc.export]
			rec := httptest.NewRecorder()
			logs, result, reason := runExport(t, h, rec, tc.admin)

			if rec.Code != http.StatusInternalServerError || result != tc.result {
				t.Fatalf("status = %d, result = %q, want 500 %q", rec.Code, result, tc.result)
			}
			assertFixedReason(t, logs, reason, "does not exist")
			var body map[string]string
			if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
				t.Fatalf("body: %v", err)
			}
			if !strings.Contains(reason, body["request_id"]) {
				t.Errorf("reason = %q, body request_id = %q", reason, body["request_id"])
			}
		})
	}
}

func TestExportWriteFailureStoresFixedReason(t *testing.T) {
	for name, h := range exportHandlers(exportPool(t, nil)) {
		t.Run(name, func(t *testing.T) {
			logs, result, reason := runExport(t, h, failingWriter{httptest.NewRecorder()}, true)

			want := "error:encoder"
			switch name {
			case "activity log":
				want = "error:tx"
			case "audit periods", "vendors":
				want = "error:encode"
			}
			if result != want {
				t.Fatalf("result = %q, want %q", result, want)
			}
			assertFixedReason(t, logs, reason, "sample writer detail")
		})
	}
}

func TestExportAuthzFailureStoresFixedReason(t *testing.T) {
	engine, err := authz.NewEngine(t.Context(), failingRoles{})
	if err != nil {
		t.Fatalf("engine: %v", err)
	}
	pool := exportPool(t, nil)
	h := dashboardexport.NewHandler(pool, readingSource{pool}).WithAuthz(engine).ExportDashboard
	rec := httptest.NewRecorder()
	logs, result, reason := runExport(t, h, rec, true)

	if rec.Code != http.StatusInternalServerError || result != "error:authz" {
		t.Fatalf("status = %d, result = %q, want 500 %q", rec.Code, result, "error:authz")
	}
	assertFixedReason(t, logs, reason, "sample resolver detail")
}
