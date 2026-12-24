package incidents

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/mgoodric/security-atlas/internal/evidence/ingest"
)

// A failed registry read is retryable; a broken registration is not.
func TestIncidentIngestRegistryRefusals(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		err    error
		status int
		code   string
	}{
		{ingest.ErrRegistryUnavailable, http.StatusServiceUnavailable, "schema_registry_unavailable"},
		{ingest.ErrSchemaUnusable, http.StatusUnprocessableEntity, "schema_unusable"},
	} {
		err := fmt.Errorf("ingest evidence: %w", c.err)
		rec := httptest.NewRecorder()
		req := httptest.NewRequest(http.MethodPost, "/v1/x", nil)
		(&Handler{}).writeErr(rec, req, "close", err)
		var body map[string]string
		if jerr := json.Unmarshal(rec.Body.Bytes(), &body); jerr != nil || rec.Code != c.status || body["code"] != c.code {
			t.Errorf("%v: %d %s (%v), want %d %s", c.err, rec.Code, rec.Body.String(), jerr, c.status, c.code)
		}
	}
}
