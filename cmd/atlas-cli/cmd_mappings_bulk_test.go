package main

import (
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// #1799: `mappings overlay import | export`. runOverlay is in
// cmd_mappings_test.go.

// rawAPI records a non-JSON request and replies with a fixed body.
type rawAPI struct {
	method, path, query, auth string
	body                      string
}

func (a *rawAPI) server(t *testing.T, status int, contentType, resp string) *httptest.Server {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		a.method, a.path, a.query, a.auth = r.Method, r.URL.Path, r.URL.RawQuery, r.Header.Get("Authorization")
		raw, _ := io.ReadAll(r.Body)
		a.body = string(raw)
		w.Header().Set("Content-Type", contentType)
		w.WriteHeader(status)
		_, _ = io.WriteString(w, resp)
	}))
	t.Cleanup(srv.Close)
	return srv
}

func TestMappingsOverlayExport_WritesCSV(t *testing.T) {
	const csvBody = "id,framework\ne-1,soc2\n"
	api := &rawAPI{}
	srv := api.server(t, http.StatusOK, "text/csv; charset=utf-8", csvBody)

	out, err := runOverlay(t, srv, "export", "--status", "active", "--framework", "soc2")
	if err != nil {
		t.Fatalf("export: %v\n%s", err, out)
	}
	if api.method != http.MethodGet || api.path != "/v1/mapping-overlays/export" || api.query != "framework=soc2&status=active" {
		t.Errorf("request %s %s?%s", api.method, api.path, api.query)
	}
	if out != csvBody {
		t.Errorf("stdout = %q; want %q", out, csvBody)
	}

	dst := filepath.Join(t.TempDir(), "out.csv")
	if _, err := runOverlay(t, srv, "export", "-o", dst); err != nil {
		t.Fatalf("export -o: %v", err)
	}
	if got, _ := os.ReadFile(dst); string(got) != csvBody {
		t.Errorf("file = %q", got)
	}
	if api.query != "" {
		t.Errorf("unfiltered export query = %q", api.query)
	}
}

func TestMappingsOverlayExport_SurfacesAPIRefusal(t *testing.T) {
	api := &rawAPI{}
	srv := api.server(t, http.StatusBadRequest, "application/json",
		`{"error":"mapping overlay: invalid overlay edge: status must be active or retired","code":"invalid_overlay_edge"}`)
	_, err := runOverlay(t, srv, "export", "--status", "gone")
	if err == nil || !strings.Contains(err.Error(), "HTTP 400") || !strings.Contains(err.Error(), "status must be active or retired") {
		t.Errorf("err = %v", err)
	}
}
