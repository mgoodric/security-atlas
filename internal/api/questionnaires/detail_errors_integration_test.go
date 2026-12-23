//go:build integration

package questionnaires_test

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/go-chi/chi/v5"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/mgoodric/security-atlas/internal/api/httperr"
	"github.com/mgoodric/security-atlas/internal/api/questionnaires"
	"github.com/mgoodric/security-atlas/internal/dbtest"
	"github.com/mgoodric/security-atlas/internal/questionnaire"
	"github.com/mgoodric/security-atlas/internal/tenancy"
)

// #3317: the detail read answers a missing id and another tenant's id alike,
// so it cannot be used to learn whether an id exists.
func TestGet_MissingAndOtherTenantsIDAreTheSame404(t *testing.T) {
	admin := dbtest.NewMigratePool(t)
	app := dbtest.NewAppPool(t)
	owner := testServer(t, app, freshTenant(t, admin))
	other := testServer(t, app, freshTenant(t, admin))
	_, body := doJSON(t, owner, http.MethodPost, "/v1/questionnaires",
		map[string]any{"name": "owned"})
	id, _ := body["id"].(string)

	get := func(env testEnv, id string) (int, string) {
		t.Helper()
		req, err := http.NewRequest(http.MethodGet, env.server.URL+"/v1/questionnaires/"+id, nil)
		if err != nil {
			t.Fatalf("new request: %v", err)
		}
		req.Header.Set("Authorization", "Bearer "+env.bearer)
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatalf("get: %v", err)
		}
		defer func() { _ = resp.Body.Close() }()
		raw, err := io.ReadAll(resp.Body)
		if err != nil {
			t.Fatalf("read: %v", err)
		}
		return resp.StatusCode, string(raw)
	}

	if code, got := get(owner, id); code != http.StatusOK {
		t.Fatalf("the owner's read = %d, want 200; body=%s", code, got)
	}
	missingCode, missing := get(other, "00000000-0000-0000-0000-000000000001")
	foreignCode, foreign := get(other, id)
	if missingCode != http.StatusNotFound || foreignCode != missingCode || foreign != missing {
		t.Errorf("missing id = %d %q, other tenant's id = %d %q; want one 404 for both",
			missingCode, missing, foreignCode, foreign)
	}
}

// cancelOn cancels a request's context as a query naming marker starts.
type cancelOn struct {
	marker string
	cancel context.CancelFunc
}

func (c cancelOn) TraceQueryStart(ctx context.Context, _ *pgx.Conn, q pgx.TraceQueryStartData) context.Context {
	if strings.Contains(q.SQL, c.marker) {
		c.cancel()
	}
	return ctx
}

func (cancelOn) TraceQueryEnd(context.Context, *pgx.Conn, pgx.TraceQueryEndData) {}

// #3317: a client that leaves during the second read, of the questions, is
// not a server fault either.
func TestGet_CancelledDuringSecondReadIs499(t *testing.T) {
	admin := dbtest.NewMigratePool(t)
	app := dbtest.NewAppPool(t)
	tenant := freshTenant(t, admin)
	_, body := doJSON(t, testServer(t, app, tenant), http.MethodPost, "/v1/questionnaires",
		map[string]any{"name": "cancel between reads"})
	id, _ := body["id"].(string)

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	cfg := app.Config()
	cfg.ConnConfig.Tracer = cancelOn{marker: "ListQuestionsForQuestionnaire", cancel: cancel}
	pool, err := pgxpool.NewWithConfig(context.Background(), cfg)
	if err != nil {
		t.Fatalf("pool: %v", err)
	}
	t.Cleanup(pool.Close)

	ctx, err = tenancy.WithTenant(ctx, tenant)
	if err != nil {
		t.Fatalf("WithTenant: %v", err)
	}
	route := chi.NewRouteContext()
	route.URLParams.Add("id", id)
	ctx = context.WithValue(ctx, chi.RouteCtxKey, route)

	w := httptest.NewRecorder()
	questionnaires.New(questionnaire.NewStore(pool)).Get(w,
		httptest.NewRequestWithContext(ctx, http.MethodGet, "/v1/questionnaires/"+id, nil))
	if ctx.Err() == nil {
		t.Fatal("the second read never ran, so nothing was cancelled")
	}
	if w.Code != httperr.StatusClientClosedRequest {
		t.Fatalf("status = %d, want %d; body=%s", w.Code, httperr.StatusClientClosedRequest, w.Body.String())
	}
}
