//go:build integration

// #3257 integration tests — the policy PDF export goes through the shared
// render limiter and takes its deadline from it, as the other PDF exports
// do. No Chrome is needed: the slow browser start is a CHROME_DEBUG_URL that
// accepts the connection and never answers. Real Postgres under RLS.
//
// None of these tests is parallel: CHROME_DEBUG_URL and the default limiter
// are process-wide.

package policies_test

import (
	"context"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/go-chi/chi/v5"

	"github.com/mgoodric/security-atlas/internal/api/authctx"
	"github.com/mgoodric/security-atlas/internal/api/credstore"
	"github.com/mgoodric/security-atlas/internal/api/policies"
	"github.com/mgoodric/security-atlas/internal/pdfrender"
	"github.com/mgoodric/security-atlas/internal/policy"
	policypdf "github.com/mgoodric/security-atlas/internal/policy/pdf"
	"github.com/mgoodric/security-atlas/internal/tenancy"
)

// slowStartDeadline is past chromedp's own 10s limit on dialling a remote
// browser, so that limit cannot end the render first.
const slowStartDeadline = 11 * time.Second

// stalledBrowser is a CHROME_DEBUG_URL whose browser never finishes
// starting: the kernel accepts the connection and nothing ever reads it.
func stalledBrowser(t *testing.T) string {
	t.Helper()
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen: %v", err)
	}
	t.Cleanup(func() { _ = l.Close() })
	return "ws://" + l.Addr().String() + "/devtools/browser/stalled"
}

func TestPolicyPDF_SlowBrowserStartDegradesTo503(t *testing.T) {
	s := setup(t)
	id := createDraftPolicy(t, s, "Slow Start", "1", []string{"everyone"})
	t.Setenv("CHROME_DEBUG_URL", stalledBrowser(t))
	restore := pdfrender.SetDefaultForTest(pdfrender.New(1, slowStartDeadline, time.Second))
	defer restore()

	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	req, _ := http.NewRequestWithContext(ctx, http.MethodGet, s.server.URL+"/v1/policies/"+id+"/pdf", nil)
	req.Header.Set("Authorization", "Bearer "+s.adminBear)
	start := time.Now()
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("GET pdf: %v", err)
	}
	defer func() { _ = resp.Body.Close() }()
	body, _ := io.ReadAll(resp.Body)
	if resp.StatusCode != http.StatusServiceUnavailable {
		t.Fatalf("status = %d after %v, want 503; body=%s", resp.StatusCode, time.Since(start), body)
	}
	if resp.Header.Get("Retry-After") == "" {
		t.Error("503 carries no Retry-After")
	}
}

// TestPolicyPDF_HandlerSetsNoDeadline holds the other half: a deadline set by
// the handler would cap ATLAS_PDF_RENDER_TIMEOUT when an operator raises it.
func TestPolicyPDF_HandlerSetsNoDeadline(t *testing.T) {
	s := setup(t)
	id := createDraftPolicy(t, s, "No Deadline", "1", []string{"everyone"})

	var rendered, hadDeadline bool
	h := policies.New(policy.NewStore(s.app)).WithRenderer(
		func(ctx context.Context, _ policypdf.Doc) ([]byte, error) {
			rendered = true
			_, hadDeadline = ctx.Deadline()
			return []byte("%PDF-"), nil
		})

	ctx, err := tenancy.WithTenant(context.Background(), s.tenant)
	if err != nil {
		t.Fatalf("WithTenant: %v", err)
	}
	ctx = authctx.WithCredential(ctx, credstore.Credential{TenantID: s.tenant})
	route := chi.NewRouteContext()
	route.URLParams.Add("id", id)
	ctx = context.WithValue(ctx, chi.RouteCtxKey, route)

	w := httptest.NewRecorder()
	h.PDF(w, httptest.NewRequestWithContext(ctx, http.MethodGet, "/v1/policies/"+id+"/pdf", nil))
	if w.Code != http.StatusOK || !rendered {
		t.Fatalf("status = %d, rendered = %v; body=%s", w.Code, rendered, w.Body.String())
	}
	if hadDeadline {
		t.Error("handler passed the renderer a context with its own deadline")
	}
}

// TestPolicyPDF_SharesFollowTheSignedInPerson proves the limiter sees who the
// HTTP request is from (#3271): with the admin's one slot held, the admin's
// export is refused and a second person's is not. The limiter does not queue,
// so nothing here waits on a clock. The second person's render may answer 409
// on a machine with no Chrome.
func TestPolicyPDF_SharesFollowTheSignedInPerson(t *testing.T) {
	s := setup(t)
	id := createDraftPolicy(t, s, "Shares", "1", []string{"everyone"})
	lim := pdfrender.NewWithShares(2, pdfrender.DefaultRenderTimeout, 0,
		pdfrender.Shares{SlotsPerPerson: 1, SlotsPerTenant: 2})
	restore := pdfrender.SetDefaultForTest(lim)
	defer restore()

	held, release, done := make(chan struct{}), make(chan struct{}), make(chan struct{})
	ctx, err := tenancy.WithTenant(context.Background(), s.tenant)
	if err != nil {
		t.Fatalf("WithTenant: %v", err)
	}
	ctx = authctx.WithCredential(ctx, credstore.Credential{UserID: s.adminUser.String()})
	go func() {
		defer close(done)
		_, _ = lim.Do(ctx, func(context.Context) ([]byte, error) {
			close(held)
			<-release
			return nil, nil
		})
	}()
	<-held
	defer func() { close(release); <-done }()

	get := func(bearer string) *http.Response {
		req, _ := http.NewRequest(http.MethodGet, s.server.URL+"/v1/policies/"+id+"/pdf", nil)
		req.Header.Set("Authorization", "Bearer "+bearer)
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatalf("GET pdf: %v", err)
		}
		t.Cleanup(func() { _ = resp.Body.Close() })
		return resp
	}
	mine := get(s.adminBear)
	if mine.StatusCode != http.StatusServiceUnavailable || mine.Header.Get("Retry-After") == "" {
		t.Errorf("the person holding a slot: status = %d, Retry-After = %q, want 503 with a hint",
			mine.StatusCode, mine.Header.Get("Retry-After"))
	}
	if other := get(s.approverBear); other.StatusCode == http.StatusServiceUnavailable {
		t.Errorf("a second person: status = 503, want their own share")
	}
}
