package board_test

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"

	apiboard "github.com/mgoodric/security-atlas/internal/api/board"
	"github.com/mgoodric/security-atlas/internal/api/httperr"
	board "github.com/mgoodric/security-atlas/internal/board"
	"github.com/mgoodric/security-atlas/internal/tenancy"
)

// #3304: a tab closed before the brief was read is not a fault. The read
// stops on the cancelled context, so the pool never dials.
func TestBriefPDF_CancelledBeforeReadIs499(t *testing.T) {
	t.Parallel()
	pool, err := pgxpool.New(context.Background(), "postgres://atlas@127.0.0.1:1/atlas?sslmode=disable")
	if err != nil {
		t.Fatalf("pool: %v", err)
	}
	t.Cleanup(pool.Close)
	ctx, err := tenancy.WithTenant(context.Background(), uuid.NewString())
	if err != nil {
		t.Fatalf("WithTenant: %v", err)
	}
	route := chi.NewRouteContext()
	route.URLParams.Add("id", uuid.NewString())
	ctx, cancel := context.WithCancel(context.WithValue(ctx, chi.RouteCtxKey, route))
	cancel()

	w := httptest.NewRecorder()
	apiboard.New(nil, board.NewStore(pool)).PDF(w,
		httptest.NewRequestWithContext(ctx, http.MethodGet, "/v1/board-briefs/x/pdf", nil))
	if w.Code != httperr.StatusClientClosedRequest {
		t.Fatalf("status = %d, want %d; body=%s", w.Code, httperr.StatusClientClosedRequest, w.Body.String())
	}
}
