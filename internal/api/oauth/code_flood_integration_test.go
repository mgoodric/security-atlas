//go:build integration

package oauth_test

import (
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/mgoodric/security-atlas/internal/api/oauth"
	"github.com/mgoodric/security-atlas/internal/auth/keystore/fsstore"
	"github.com/mgoodric/security-atlas/internal/auth/oauthclient"
	"github.com/mgoodric/security-atlas/internal/auth/oauthcode"
	"github.com/mgoodric/security-atlas/internal/auth/sessions"
	"github.com/mgoodric/security-atlas/internal/auth/tokensign"
)

type codeFixture struct {
	srv       *httptest.Server
	ep        *oauth.TokenEndpoint
	authorize func() string
	form      func(code string) url.Values
	http      *http.Client
}

func newCodeFixture(t *testing.T, pool *pgxpool.Pool) codeFixture {
	t.Helper()
	const redirectURI = "https://atlas.example.test/oauth/callback"
	clientID, _, sess, identity := setupAuthorizeFixture(t, pool, redirectURI)
	srv, ep := newCodeServer(t, pool, sess, identity)
	verifier := "atlas-test-verifier-" + uuid.NewString()
	challenge := oauth.ExportComputePKCEChallengeS256(verifier)
	tr := &http.Transport{MaxIdleConnsPerHost: 64}
	t.Cleanup(tr.CloseIdleConnections)
	return codeFixture{
		srv: srv,
		ep:  ep,
		authorize: func() string {
			return mustAuthorize(t, srv.URL, clientID, redirectURI, challenge, sess, identity)
		},
		form: func(code string) url.Values {
			f := codeForm(code)
			f.Set("client_id", clientID)
			f.Set("redirect_uri", redirectURI)
			f.Set("code_verifier", verifier)
			return f
		},
		http: &http.Client{Transport: tr, Timeout: time.Minute},
	}
}

func newCodeServer(t *testing.T, pool *pgxpool.Pool, sess sessions.Session, identity oauth.UserIdentity) (*httptest.Server, *oauth.TokenEndpoint) {
	t.Helper()
	ks, err := fsstore.Open(t.TempDir())
	if err != nil {
		t.Fatalf("fsstore.Open: %v", err)
	}
	clients := oauthclient.New(pool)
	codes := oauthcode.New(pool)
	ep := oauth.NewTokenEndpoint(tokensign.New(ks), clients, oauth.TokenEndpointConfig{
		Issuer: testIssuer, RatePerMinute: 600,
	})
	ep.AttachAuthCodeStore(codes)
	h := oauth.New(ks, oauth.Config{Issuer: testIssuer})
	h.AttachTokenEndpoint(ep)
	h.AttachAuthorizeEndpoint(oauth.NewAuthorizeEndpoint(oauth.AuthorizeEndpointConfig{
		Codes:    codes,
		Clients:  clients,
		Sessions: &itSessionResolver{sess: sess},
		Users:    &itUserResolver{identity: identity},
		Issuer:   testIssuer,
	}))
	srv := httptest.NewServer(routerFor(h))
	t.Cleanup(srv.Close)
	return srv, ep
}

// redeem is safe to call from any goroutine. Status 0 is a transport error.
func (f codeFixture) redeem(code string) (status int, retryAfter, body string) {
	resp, err := f.http.Post(f.srv.URL+oauth.PathToken, "application/x-www-form-urlencoded",
		strings.NewReader(f.form(code).Encode()))
	if err != nil {
		return 0, "", err.Error()
	}
	defer func() { _ = resp.Body.Close() }()
	b, _ := io.ReadAll(resp.Body)
	return resp.StatusCode, resp.Header.Get("Retry-After"), string(b)
}

// Real sign-ins get through while many junk codes arrive at the same time
// from the same address.
func TestIntegrationCodeGrant_SignsInDuringManyJunkCodes(t *testing.T) {
	f := newCodeFixture(t, openTokenIntegrationPool(t))

	var sent atomic.Int64
	var wg sync.WaitGroup
	stop := make(chan struct{})
	for range 32 {
		wg.Go(func() {
			for {
				select {
				case <-stop:
					return
				default:
				}
				// What the junk is answered is not what this test is about.
				if status, _, body := f.redeem(wellFormedCode()); status == 0 {
					t.Errorf("junk code: %s", body)
					return
				}
				sent.Add(1)
			}
		})
	}
	defer func() { close(stop); wg.Wait() }()

	// More than any per-minute allowance of a few hundred.
	for deadline := time.Now().Add(time.Minute); sent.Load() < 1000; time.Sleep(10 * time.Millisecond) {
		if time.Now().After(deadline) || t.Failed() {
			t.Fatalf("only %d junk codes sent", sent.Load())
		}
	}
	before := sent.Load()
	for i := range 10 {
		if status, _, body := f.redeem(f.authorize()); status != http.StatusOK {
			t.Fatalf("sign-in %d = %d %s; want 200", i+1, status, body)
		}
	}
	if sent.Load() == before {
		t.Fatal("no junk arrived during the sign-ins")
	}
}
