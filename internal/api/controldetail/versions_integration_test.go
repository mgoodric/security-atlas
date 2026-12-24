//go:build integration

// #3215 — GET /v1/controls/{id}/versions against a real Postgres with RLS.

package controldetail_test

import (
	"context"
	"net/http"
	"strings"
	"testing"

	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"

	"github.com/mgoodric/security-atlas/internal/api"
	"github.com/mgoodric/security-atlas/internal/api/authctx"
	"github.com/mgoodric/security-atlas/internal/api/controldetail"
	"github.com/mgoodric/security-atlas/internal/api/credstore"
	"github.com/mgoodric/security-atlas/internal/api/liveroletest"
	"github.com/mgoodric/security-atlas/internal/api/tenancymw"
	"github.com/mgoodric/security-atlas/internal/dbtest"
	"github.com/mgoodric/security-atlas/internal/tenancy"
)

func versionsURL(id uuid.UUID) string { return "/v1/controls/" + id.String() + "/versions" }

func TestVersions_ListsEveryRevisionNewestFirst(t *testing.T) {
	admin := dbtest.NewMigratePool(t)
	app := dbtest.NewAppPool(t)
	tenant := freshTenant(t, admin)
	other := freshTenant(t, admin)

	v1, v2 := uuid.New(), seedControl(t, admin, tenant)
	// The earlier revision, superseded by v2, later edited in place: its
	// uploader is the first recorded manifest's, not the row's.
	if _, err := admin.Exec(context.Background(), `
		WITH head AS (
			UPDATE controls SET version = 2, bundle_uploaded_by = 'second' WHERE id = $2
			RETURNING tenant_id, bundle_id
		), old AS (
			INSERT INTO controls (
				id, tenant_id, title, control_family, implementation_type,
				bundle_id, evidence_queries, applicability_expr, version, superseded_by,
				bundle_uploaded_by
			)
			SELECT $1, tenant_id, 'earlier', 'AAA', 'automated',
			       bundle_id, '[]'::jsonb, 'true', 1, $2, 'editor'
			FROM head
			RETURNING tenant_id, id
		)
		INSERT INTO control_manifest_revisions (tenant_id, control_id, bundle_manifest_yaml, bundle_manifest_hash, bundle_uploaded_by, bundle_uploaded_at)
		SELECT tenant_id, id, 'bundle_id: x', 'hash-3215', 'first', now() FROM old
	`, v1, v2); err != nil {
		t.Fatalf("seed revisions: %v", err)
	}
	// #3373: an exception left on the earlier revision.
	if _, err := admin.Exec(context.Background(), `
		INSERT INTO exceptions (id, tenant_id, control_id, scope_cell_predicate, justification, requested_by, expires_at)
		VALUES (gen_random_uuid(), $1, $2, '{"op":"true"}'::jsonb, 'left behind', 'tester', now() + interval '30 days')`, tenant, v1); err != nil {
		t.Fatalf("seed exception: %v", err)
	}
	t.Cleanup(func() {
		_, _ = admin.Exec(context.Background(), `DELETE FROM exceptions WHERE tenant_id = $1`, tenant)
	})

	srv := api.New(api.Config{})
	srv.AttachDB(app)
	liveroletest.Attach(t, srv, app)
	viewer := testEnv{bearer: liveroletest.Bearer(t, srv, tenant, "viewer")}
	foreign := testEnv{bearer: liveroletest.Bearer(t, srv, other, "admin")}
	ts := newServer(t, srv)
	viewer.server, foreign.server = ts, ts

	for _, id := range []uuid.UUID{v1, v2} {
		resp, body := get(t, viewer, versionsURL(id))
		if resp.StatusCode != http.StatusOK || body["count"] != float64(2) {
			t.Fatalf("via %s: status %d body %v; want 200 with two versions", id, resp.StatusCode, body)
		}
		left := body["links_left_behind"].(map[string]any)
		if left["exceptions"] != float64(1) || left["owners"] != float64(0) ||
			left["carry_forward_path"] != "/v1/controls/"+v1.String()+"/carry-forward" {
			t.Fatalf("via %s: links_left_behind = %v", id, left)
		}
		got := body["versions"].([]any)
		head, old := got[0].(map[string]any), got[1].(map[string]any)
		if head["control_id"] != v2.String() || head["current"] != true || head["uploaded_by"] != "second" {
			t.Fatalf("head = %v", head)
		}
		if old["control_id"] != v1.String() || old["current"] != false || old["uploaded_by"] != "first" {
			t.Fatalf("earlier = %v", old)
		}
	}
	if resp, body := get(t, foreign, versionsURL(v2)); resp.StatusCode != http.StatusNotFound {
		t.Fatalf("other tenant: status %d body %v; want 404", resp.StatusCode, body)
	}
	if resp, _ := get(t, viewer, versionsURL(uuid.New())); resp.StatusCode != http.StatusNotFound {
		t.Fatalf("unknown control: status %d; want 404", resp.StatusCode)
	}
	if resp, _ := get(t, viewer, "/v1/controls/not-a-uuid/versions"); resp.StatusCode != http.StatusBadRequest {
		t.Fatalf("bad id: status %d; want 400", resp.StatusCode)
	}
}

// The store refuses a context with no usable tenant, and reports a database
// failure as an error, never as "no such control".
func TestVersionsForControl_FailsClosed(t *testing.T) {
	app := dbtest.NewAppPool(t)
	store := controldetail.NewStore(app)
	ctx := context.Background()
	if _, _, err := store.VersionsForControl(ctx, uuid.New(), true); err == nil {
		t.Error("no tenant: want an error")
	}
	cancelled, cancel := context.WithCancel(withTenant(t, uuid.NewString()))
	cancel()
	if _, _, err := store.VersionsForControl(cancelled, uuid.New(), true); err == nil {
		t.Error("cancelled context: want an error")
	}
}

// A database failure answers 500 and leaks nothing about it.
func TestVersions_DatabaseFailureIs500(t *testing.T) {
	app := dbtest.NewAppPool(t)
	app.Close()
	h := controldetail.New(controldetail.NewStore(app))
	r := chi.NewRouter()
	r.Use(func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
			ctx := authctx.WithCredential(req.Context(), credstore.Credential{
				TenantID: uuid.NewString(), UserID: "admin-3215", IsAdmin: true,
			})
			next.ServeHTTP(w, req.WithContext(ctx))
		})
	})
	r.Use(tenancymw.Middleware)
	r.Get("/v1/controls/{id}/versions", h.Versions)
	rec := serve(r, versionsURL(uuid.New()))
	if rec.Code != http.StatusInternalServerError || strings.Contains(rec.Body.String(), "pool") {
		t.Fatalf("status %d body %s; want a plain 500", rec.Code, rec.Body.String())
	}
}

func withTenant(t *testing.T, id string) context.Context {
	t.Helper()
	ctx, err := tenancy.WithTenant(context.Background(), id)
	if err != nil {
		t.Fatalf("tenant %q: %v", id, err)
	}
	return ctx
}
