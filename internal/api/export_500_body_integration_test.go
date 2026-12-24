//go:build integration

package api_test

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/mgoodric/security-atlas/internal/api/adminauditlog"
	"github.com/mgoodric/security-atlas/internal/api/anchors"
	"github.com/mgoodric/security-atlas/internal/api/audit"
	"github.com/mgoodric/security-atlas/internal/api/authctx"
	"github.com/mgoodric/security-atlas/internal/api/controls"
	"github.com/mgoodric/security-atlas/internal/api/credstore"
	"github.com/mgoodric/security-atlas/internal/api/evidence"
	"github.com/mgoodric/security-atlas/internal/api/exceptions"
	"github.com/mgoodric/security-atlas/internal/api/policies"
	"github.com/mgoodric/security-atlas/internal/api/risks"
	"github.com/mgoodric/security-atlas/internal/tenancy"
)

// A failed query must answer the generic 500 body. An empty search_path
// lets the transaction open and makes the first read fail with a Postgres
// error that names a relation.
func TestExport500BodyIsGeneric(t *testing.T) {
	dsn := os.Getenv("DATABASE_URL_APP")
	if dsn == "" {
		t.Skip("DATABASE_URL_APP unset")
	}
	cfg, err := pgxpool.ParseConfig(dsn)
	if err != nil {
		t.Fatalf("parse dsn: %v", err)
	}
	cfg.ConnConfig.RuntimeParams["search_path"] = "nowhere"
	pool, err := pgxpool.NewWithConfig(t.Context(), cfg)
	if err != nil {
		t.Fatalf("pool: %v", err)
	}
	t.Cleanup(pool.Close)

	handlers := map[string]http.HandlerFunc{
		"activity log":     adminauditlog.New(pool).ExportUnified,
		"anchors":          anchors.NewExportHandler(pool).ExportAnchors,
		"samples":          audit.NewSamplesExportHandler(pool).ExportSamples,
		"controls":         controls.NewExportHandler(pool).ExportControls,
		"controls history": controls.NewHistoryExportHandler(pool).ExportControlsHistory,
		"evidence":         evidence.NewExportHandler(pool).ExportEvidence,
		"exceptions":       exceptions.NewExportHandler(pool).ExportExceptions,
		"policies":         policies.NewExportHandler(pool).ExportPolicies,
		"risks":            risks.NewExportHandler(pool).ExportRisks,
	}
	for name, h := range handlers {
		t.Run(name, func(t *testing.T) {
			tenant := uuid.New()
			ctx, err := tenancy.WithTenant(t.Context(), tenant.String())
			if err != nil {
				t.Fatalf("tenant context: %v", err)
			}
			ctx = authctx.WithCredential(ctx, credstore.Credential{
				ID: "test", UserID: uuid.NewString(), TenantID: tenant.String(), IsAdmin: true,
			})
			rec := httptest.NewRecorder()
			h(rec, httptest.NewRequest(http.MethodGet, "/export?format=csv&from=2030-01-01T00:00:00Z&to=2030-01-02T00:00:00Z", nil).WithContext(ctx))

			if rec.Code != http.StatusInternalServerError {
				t.Fatalf("status = %d, want 500; body = %s", rec.Code, rec.Body)
			}
			var body map[string]string
			if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
				t.Fatalf("body is not JSON: %v", err)
			}
			if body["error"] != "internal error" || body["request_id"] == "" || len(body) != 2 {
				t.Errorf("body = %s, want the generic error and a request_id", strings.TrimSpace(rec.Body.String()))
			}
		})
	}
}
