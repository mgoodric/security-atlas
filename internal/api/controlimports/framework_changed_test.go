package controlimports

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5/pgconn"
)

// The database's refusal of a control naming a framework that was just renamed
// or removed is the caller's to retry, not a server error (#3327).
func TestWriteDecisionError_FrameworkChanged(t *testing.T) {
	t.Parallel()
	w := httptest.NewRecorder()
	r := httptest.NewRequest(http.MethodPost, "/", nil)
	writeDecisionError(w, r, fmt.Errorf("controlimport: approve: %w", &pgconn.PgError{
		Code: "40001", ConstraintName: "controls_tested_under_framework", Message: "renamed; try again",
	}))
	if w.Code != http.StatusConflict || !strings.Contains(w.Body.String(), "renamed; try again") {
		t.Fatalf("got %d %s", w.Code, w.Body.String())
	}
}
