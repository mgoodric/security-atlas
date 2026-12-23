package questionnaires

import (
	"bytes"
	"context"
	"log"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/mgoodric/security-atlas/internal/api/httperr"
	"github.com/mgoodric/security-atlas/internal/questionnaire"
	"github.com/mgoodric/security-atlas/internal/tenancy"
)

// exportWithoutDB runs the export against a database nothing answers on.
func exportWithoutDB(t *testing.T, ctx context.Context) *httptest.ResponseRecorder {
	t.Helper()
	pool, err := pgxpool.New(context.Background(), "postgres://atlas@127.0.0.1:1/atlas?sslmode=disable")
	if err != nil {
		t.Fatalf("pool: %v", err)
	}
	t.Cleanup(pool.Close)
	ctx, err = tenancy.WithTenant(ctx, uuid.NewString())
	if err != nil {
		t.Fatalf("WithTenant: %v", err)
	}
	w := httptest.NewRecorder()
	New(questionnaire.NewStore(pool)).ExportPDF(w,
		httptest.NewRequestWithContext(ctx, http.MethodPost, "/v1/questionnaires/x/export-pdf", nil))
	return w
}

// #3304: a database failure is not "questionnaire not found". Not parallel:
// the default logger is process-wide.
func TestExportPDF_DatabaseDownIs500AndLogged(t *testing.T) {
	var logged bytes.Buffer
	prev, out, flags := slog.Default(), log.Writer(), log.Flags()
	slog.SetDefault(slog.New(slog.NewTextHandler(&logged, nil)))
	t.Cleanup(func() {
		slog.SetDefault(prev)
		log.SetOutput(out)
		log.SetFlags(flags)
	})

	w := exportWithoutDB(t, context.Background())
	if w.Code != http.StatusInternalServerError {
		t.Fatalf("status = %d, want 500; body=%s", w.Code, w.Body.String())
	}
	if got := logged.String(); !strings.Contains(got, "level=ERROR") || !strings.Contains(got, "127.0.0.1") {
		t.Errorf("the database failure was not logged:\n%s", got)
	}
}

func TestExportPDF_CancelledBeforeReadIs499(t *testing.T) {
	t.Parallel()
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if w := exportWithoutDB(t, ctx); w.Code != httperr.StatusClientClosedRequest {
		t.Fatalf("status = %d, want %d; body=%s", w.Code, httperr.StatusClientClosedRequest, w.Body.String())
	}
}

// The detail read tells a database failure from "not found" the same way.
func TestGet_CancelledBeforeReadIs499(t *testing.T) {
	t.Parallel()
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	pool, err := pgxpool.New(context.Background(), "postgres://atlas@127.0.0.1:1/atlas?sslmode=disable")
	if err != nil {
		t.Fatalf("pool: %v", err)
	}
	t.Cleanup(pool.Close)
	ctx, err = tenancy.WithTenant(ctx, uuid.NewString())
	if err != nil {
		t.Fatalf("WithTenant: %v", err)
	}
	w := httptest.NewRecorder()
	New(questionnaire.NewStore(pool)).Get(w,
		httptest.NewRequestWithContext(ctx, http.MethodGet, "/v1/questionnaires/x", nil))
	if w.Code != httperr.StatusClientClosedRequest {
		t.Fatalf("status = %d, want %d; body=%s", w.Code, httperr.StatusClientClosedRequest, w.Body.String())
	}
}
