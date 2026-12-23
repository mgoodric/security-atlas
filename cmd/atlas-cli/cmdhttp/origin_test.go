package cmdhttp

// Not t.Parallel, as guard_test.go: these set the package-level pin.

import (
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

func TestPinOriginRefusesAnotherPortAfterARedirect(t *testing.T) {
	other, hits, _ := countingServer(t)
	first := httptest.NewServer(http.RedirectHandler(other.URL, http.StatusFound))
	t.Cleanup(first.Close)
	origin, ok := Origin(first.URL)
	if !ok {
		t.Fatalf("Origin(%q) refused", first.URL)
	}
	PinOrigin(origin)
	t.Cleanup(func() { PinOrigin("") })
	c := Client(5 * time.Second)

	if err := doGet(t, c, first.URL); !errors.Is(err, ErrOtherOrigin) {
		t.Fatalf("err = %v, want ErrOtherOrigin", err)
	}
	if n := hits.Load(); n != 0 {
		t.Fatalf("the other port saw %d requests, want 0", n)
	}
	// A refused request with a body has it closed, as RoundTrip must.
	resp, err := c.Post(other.URL, "text/plain", strings.NewReader("x")) //nolint:noctx
	if resp != nil {
		_ = resp.Body.Close()
	}
	if !errors.Is(err, ErrOtherOrigin) {
		t.Fatalf("POST: err = %v, want ErrOtherOrigin", err)
	}

	PinOrigin("")
	if err := doGet(t, c, first.URL); err != nil {
		t.Fatalf("unpinned redirect: %v", err)
	}
}

func TestOrigin(t *testing.T) {
	same := [][2]string{
		{"https://Atlas.example.test", "https://atlas.example.test:443/v1"},
		{"HTTP://localhost/", "http://localhost:80"},
		{"http://[::1]:8080", "http://[::1]:8080/x"},
		{"https://user:pw@atlas.example.test", "https://atlas.example.test"},
		// Userinfo that looks like a host does not change the host.
		{"https://atlas.example.test@other.example.test", "https://other.example.test"},
	}
	for _, p := range same {
		a, aok := Origin(p[0])
		b, bok := Origin(p[1])
		if !aok || !bok || a != b {
			t.Errorf("Origin(%q) = %q, Origin(%q) = %q; want equal", p[0], a, p[1], b)
		}
	}
	// A trailing dot is another origin, so the pin refuses it.
	if a, b := mustOrigin(t, "https://atlas.example.test."), mustOrigin(t, "https://atlas.example.test"); a == b {
		t.Errorf("trailing dot: both are %q, want different origins", a)
	}
	for _, raw := range []string{"", "localhost:8080", "ftp://atlas.example.test", "https://", "http://[::1"} {
		if got, ok := Origin(raw); ok {
			t.Errorf("Origin(%q) = %q, want refusal", raw, got)
		}
	}
}

func mustOrigin(t *testing.T, raw string) string {
	t.Helper()
	origin, ok := Origin(raw)
	if !ok {
		t.Fatalf("Origin(%q) refused", raw)
	}
	return origin
}
