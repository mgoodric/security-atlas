package walkthroughs_test

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/mgoodric/security-atlas/internal/api/authctx"
	"github.com/mgoodric/security-atlas/internal/api/credstore"
	"github.com/mgoodric/security-atlas/internal/api/httperr"
	"github.com/mgoodric/security-atlas/internal/api/walkthroughs"
	"github.com/mgoodric/security-atlas/internal/audit/walkthrough"
	"github.com/mgoodric/security-atlas/internal/tenancy"
)

// #3304: a tab closed before the walkthrough was read is not a fault. The read
// stops on the cancelled context, so the pool never dials.
func TestExport_CancelledBeforeReadIs499(t *testing.T) {
	t.Parallel()
	pool, err := pgxpool.New(context.Background(), "postgres://atlas@127.0.0.1:1/atlas?sslmode=disable")
	if err != nil {
		t.Fatalf("pool: %v", err)
	}
	t.Cleanup(pool.Close)
	tenant := uuid.NewString()
	ctx, err := tenancy.WithTenant(context.Background(), tenant)
	if err != nil {
		t.Fatalf("WithTenant: %v", err)
	}
	route := chi.NewRouteContext()
	route.URLParams.Add("id", uuid.NewString())
	ctx = authctx.WithCredential(context.WithValue(ctx, chi.RouteCtxKey, route),
		credstore.Credential{TenantID: tenant})
	ctx, cancel := context.WithCancel(ctx)
	cancel()

	w := httptest.NewRecorder()
	walkthroughs.New(walkthrough.NewStore(walkthrough.Config{Pool: pool}), nil).Export(w,
		httptest.NewRequestWithContext(ctx, http.MethodGet, "/v1/walkthroughs/x/export?format=pdf", nil))
	if w.Code != httperr.StatusClientClosedRequest {
		t.Fatalf("status = %d, want %d; body=%s", w.Code, httperr.StatusClientClosedRequest, w.Body.String())
	}
}
