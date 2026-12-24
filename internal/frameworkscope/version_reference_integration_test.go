//go:build integration

package frameworkscope_test

import (
	"bytes"
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/mgoodric/security-atlas/internal/api"
	"github.com/mgoodric/security-atlas/internal/api/liveroletest"
	"github.com/mgoodric/security-atlas/internal/dbtest"
)

// A framework version id in a create request must be one the caller's tenant
// can see. The foreign keys do not check that: they bypass row-level security.
// Another tenant's version and an unknown id get the same answer.
func TestHTTP_CreateRequiresVisibleFrameworkVersion(t *testing.T) {
	admin := dbtest.NewMigratePool(t)
	// Seeded first so its cleanup runs last, after the rows that point at it.
	var shared uuid.UUID
	{
		framework, version := uuid.New(), uuid.New()
		ctx := context.Background()
		if _, err := admin.Exec(ctx, `INSERT INTO frameworks (id, tenant_id, slug, name, issuer) VALUES ($1, NULL, $2, 's', 's')`,
			framework, "shared-"+framework.String()); err != nil {
			t.Fatalf("seed shared framework: %v", err)
		}
		if _, err := admin.Exec(ctx, `INSERT INTO framework_versions (id, tenant_id, framework_id, version, status) VALUES ($1, NULL, $2, '1', 'current')`,
			version, framework); err != nil {
			t.Fatalf("seed shared version: %v", err)
		}
		shared = version
		t.Cleanup(func() {
			if _, err := admin.Exec(context.Background(), `DELETE FROM frameworks WHERE id = $1`, framework); err != nil {
				t.Logf("cleanup shared framework: %v", err)
			}
		})
	}
	owner := freshTenant(t, admin)
	caller := freshTenant(t, admin)
	t.Cleanup(func() {
		ctx := context.Background()
		if _, err := admin.Exec(ctx, `DELETE FROM audit_period_audit_log WHERE tenant_id = $1`, caller); err != nil {
			t.Logf("cleanup audit_period_audit_log: %v", err)
		}
		if err := dbtest.DeleteAuditPeriods(ctx, admin, `tenant_id = $1`, caller); err != nil {
			t.Logf("cleanup audit_periods: %v", err)
		}
	})
	private := seedFrameworkVersion(t, admin, owner)
	own := seedFrameworkVersion(t, admin, caller)
	app := dbtest.NewAppPool(t)
	srv := api.New(api.Config{RotationGrace: time.Hour})
	srv.AttachDB(app)
	liveroletest.Attach(t, srv, app)
	bearer := liveroletest.Bearer(t, srv, caller, "admin")
	ts := httptest.NewServer(srv.HTTPHandlerForTests())
	t.Cleanup(ts.Close)

	cases := []struct {
		name, path, body string
	}{
		{"framework scope", "/v1/framework-scopes",
			`{"framework_version_id":%q,"name":"s","predicate":{"op":"eq","dim":"environment","value":"prod"}}`},
		{"audit period", "/v1/audit-periods",
			`{"framework_version_id":%q,"name":%[1]q,"period_start":"2026-01-01T00:00:00Z","period_end":"2026-03-31T00:00:00Z"}`},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			var answers [][]byte
			for _, id := range []uuid.UUID{private, uuid.New()} {
				resp, body := doJSON(t, http.MethodPost, ts.URL+tc.path, bearer, fmt.Sprintf(tc.body, id))
				if resp.StatusCode != http.StatusNotFound {
					t.Fatalf("version %s: status %d, want 404; body %s", id, resp.StatusCode, body)
				}
				answers = append(answers, body)
			}
			if !bytes.Equal(answers[0], answers[1]) {
				t.Fatalf("another tenant's version %s differs from an unknown one %s", answers[0], answers[1])
			}
			for _, id := range []uuid.UUID{own, shared} {
				resp, body := doJSON(t, http.MethodPost, ts.URL+tc.path, bearer, fmt.Sprintf(tc.body, id))
				if resp.StatusCode != http.StatusCreated {
					t.Fatalf("visible version %s: status %d, want 201; body %s", id, resp.StatusCode, body)
				}
			}
		})
	}

	// A revision sends no framework_version_id, so the answer names the source.
	t.Run("revision of a stored scope", func(t *testing.T) {
		source := uuid.New()
		if _, err := admin.Exec(context.Background(), `
			INSERT INTO framework_scopes (id, tenant_id, framework_version_id, name, state, predicate, predicate_hash)
			VALUES ($1, $2, $3, 'old', 'draft', '{"op":"eq","dim":"environment","value":"prod"}', 'h')
		`, source, caller, private); err != nil {
			t.Fatalf("seed source scope: %v", err)
		}
		resp, body := doJSON(t, http.MethodPost, ts.URL+"/v1/framework-scopes", bearer,
			fmt.Sprintf(`{"from_scope_id":%q}`, source))
		if resp.StatusCode != http.StatusNotFound || !bytes.Contains(body, []byte("from_scope_id")) {
			t.Fatalf("status %d, want 404 naming from_scope_id; body %s", resp.StatusCode, body)
		}
	})
}
