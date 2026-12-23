package api

import (
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/mgoodric/security-atlas/internal/auth/jwt"
	"github.com/mgoodric/security-atlas/internal/auth/jwtmw"
)

func TestRefuseKeyTokenMinting(t *testing.T) {
	t.Parallel()
	ok := http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusOK) })
	key := &jwt.AtlasClaims{APIKey: &jwt.APIKeyClaim{ID: "key_1"}}
	for name, c := range map[string]struct {
		claims       *jwt.AtlasClaims
		method, path string
		want         int
	}{
		"key token mints":         {key, http.MethodPost, "/v1/admin/credentials", http.StatusForbidden},
		"key token approves":      {key, http.MethodPost, "/oauth/device_authorization/approve", http.StatusForbidden},
		"key token reads":         {key, http.MethodGet, "/v1/admin/credentials", http.StatusOK},
		"key token writes a risk": {key, http.MethodPost, "/v1/risks", http.StatusOK},
		"session mints":           {&jwt.AtlasClaims{}, http.MethodPost, "/v1/admin/credentials", http.StatusOK},
		"no claims":               {nil, http.MethodPost, "/v1/admin/credentials", http.StatusOK},
	} {
		req := httptest.NewRequest(c.method, c.path, nil)
		if c.claims != nil {
			req = req.WithContext(jwtmw.WithClaimsForTest(req.Context(), c.claims))
		}
		w := httptest.NewRecorder()
		refuseKeyTokenMinting(ok).ServeHTTP(w, req)
		if w.Code != c.want {
			t.Errorf("%s: %d; want %d", name, w.Code, c.want)
		}
	}
}
