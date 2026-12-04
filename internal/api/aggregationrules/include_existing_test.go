package aggregationrules

import (
	"net/http"
	"net/http/httptest"
	"testing"
)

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
