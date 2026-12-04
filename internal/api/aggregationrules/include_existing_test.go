package aggregationrules

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"

	"github.com/mgoodric/security-atlas/internal/api/authctx"
	"github.com/mgoodric/security-atlas/internal/api/credstore"
	"github.com/mgoodric/security-atlas/internal/tenancy"
)

// TestIncludeExisting_BadValueIs400 covers #3134 through the routes: a
// non-boolean include_existing on activate or evaluate is refused before the
// store is reached (the handler has no store, so reaching it would panic).
func TestIncludeExisting_BadValueIs400(t *testing.T) {
	t.Parallel()
	tenant := "11111111-1111-1111-1111-111111111111"
	h := New(nil)
	router := chi.NewRouter()
	router.Patch("/v1/aggregation-rules/{id}/activate", h.Activate)
	router.Post("/v1/aggregation-rules/evaluate", h.EvaluateNow)
	paths := map[string]string{
		http.MethodPatch: "/v1/aggregation-rules/" + uuid.NewString() + "/activate?include_existing=maybe",
		http.MethodPost:  "/v1/aggregation-rules/evaluate?include_existing=maybe",
	}
	for method, path := range paths {
		t.Run(method, func(t *testing.T) {
			t.Parallel()
			ctx, err := tenancy.WithTenant(context.Background(), tenant)
			if err != nil {
				t.Fatalf("WithTenant: %v", err)
			}
			ctx = authctx.WithCredential(ctx, credstore.Credential{ID: "key_abc", TenantID: tenant, IsAdmin: true})
			w := httptest.NewRecorder()
			router.ServeHTTP(w, httptest.NewRequest(method, path, nil).WithContext(ctx))
			if w.Code != http.StatusBadRequest {
				t.Fatalf("status %d, want 400: %s", w.Code, w.Body.String())
			}
		})
	}
}

// TestIncludeExistingParam covers #3134: absent means false, a boolean is
// honoured, and anything else is a 400.
func TestIncludeExistingParam(t *testing.T) {
	cases := []struct {
		query    string
		want     bool
		wantOK   bool
		wantCode int
	}{
		{"", false, true, http.StatusOK},
		{"include_existing=true", true, true, http.StatusOK},
		{"include_existing=false", false, true, http.StatusOK},
		{"include_existing=maybe", false, false, http.StatusBadRequest},
	}
	for _, c := range cases {
		t.Run(c.query, func(t *testing.T) {
			rec := httptest.NewRecorder()
			req := httptest.NewRequest(http.MethodPost, "/v1/aggregation-rules/evaluate?"+c.query, nil)
			got, ok := includeExistingParam(rec, req)
			if got != c.want || ok != c.wantOK || rec.Code != c.wantCode {
				t.Fatalf("got (%v,%v,%d), want (%v,%v,%d)", got, ok, rec.Code, c.want, c.wantOK, c.wantCode)
			}
		})
	}
}
