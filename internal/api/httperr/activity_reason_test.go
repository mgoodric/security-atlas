package httperr_test

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/mgoodric/security-atlas/internal/api/httperr"
	"github.com/mgoodric/security-atlas/internal/api/requestidmw"
)

func TestActivityReasonNamesTheRequestID(t *testing.T) {
	t.Parallel()
	r := httptest.NewRequest(http.MethodGet, "/", nil)
	for name, req := range map[string]*http.Request{
		"set by middleware": r.WithContext(requestidmw.WithRequestID(r.Context(), "sample-id")),
		"none yet":          r,
	} {
		got, reason := httperr.ActivityReason(req)
		id := requestidmw.RequestIDFromContext(got.Context())
		if id == "" || reason != "internal error (request_id "+id+")" {
			t.Errorf("%s: id %q, reason %q", name, id, reason)
		}
		if name == "set by middleware" && !strings.Contains(reason, "sample-id") {
			t.Errorf("%s: reason %q dropped the existing ID", name, reason)
		}
	}
}
