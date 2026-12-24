package anchors

import (
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/google/uuid"

	"github.com/mgoodric/security-atlas/internal/api/authctx"
	"github.com/mgoodric/security-atlas/internal/api/credstore"
)

func TestExportSecondReadFailureBodyIsGeneric(t *testing.T) {
	t.Parallel()

	const cause = "sample store detail"
	h := NewExportHandler(nil).WithSource(&stubAnchorsSource{edgesErr: errors.New(cause)})
	req := httptest.NewRequest(http.MethodGet, "/v1/anchors/export", nil)
	req = req.WithContext(authctx.WithCredential(req.Context(), credstore.Credential{
		ID: "test", TenantID: uuid.NewString(), IsAdmin: true,
	}))
	rec := httptest.NewRecorder()
	h.ExportAnchors(rec, req)

	if rec.Code != http.StatusInternalServerError {
		t.Fatalf("status = %d, want 500", rec.Code)
	}
	if body := rec.Body.String(); strings.Contains(body, cause) || !strings.Contains(body, `"request_id"`) {
		t.Errorf("body = %s, want the generic error and a request_id", body)
	}
}
