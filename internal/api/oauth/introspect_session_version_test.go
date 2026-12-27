package oauth

import (
	"encoding/json"
	"net/http/httptest"
	"testing"

	"github.com/mgoodric/security-atlas/internal/auth/jwt"
)

func TestIntrospect_ReportsSessionVersion(t *testing.T) {
	for version, want := range map[int64]any{0: nil, 3: float64(3)} {
		rec := httptest.NewRecorder()
		writeActive(rec, jwt.AtlasClaims{SessionVersion: version})
		var body map[string]any
		if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
			t.Fatalf("decode: %v", err)
		}
		if got := body["atlas:session_version"]; got != want {
			t.Errorf("session version %d reported as %v, want %v", version, got, want)
		}
	}
}
