package oauth_test

import (
	"context"
	"encoding/base64"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/mgoodric/security-atlas/internal/api/oauth"
	"github.com/mgoodric/security-atlas/internal/auth/oauthcode"
)

// newUnreachableCodeServer wires the code store to a closed port, so any
// request that reaches the database answers 500.
func newUnreachableCodeServer(t *testing.T) *httptest.Server {
	t.Helper()
	pool, err := pgxpool.New(context.Background(),
		"postgres://nobody:nothing@127.0.0.1:1/none?sslmode=disable&connect_timeout=1")
	if err != nil {
		t.Fatalf("pgxpool.New: %v", err)
	}
	t.Cleanup(pool.Close)
	h, signer := newHandler(t)
	tokenEP := oauth.NewTokenEndpoint(signer, nil, oauth.TokenEndpointConfig{
		Issuer: testIssuer, Now: pinnedNow,
	})
	tokenEP.AttachAuthCodeStore(oauthcode.New(pool))
	h.AttachTokenEndpoint(tokenEP)
	srv := httptest.NewServer(routerFor(h))
	t.Cleanup(srv.Close)
	return srv
}

func codeForm(code string) url.Values {
	return url.Values{
		"grant_type":    {oauth.GrantTypeAuthorizationCode},
		"code":          {code},
		"code_verifier": {"example-verifier"},
		"redirect_uri":  {"https://app.example.test/callback"},
		"client_id":     {"example-client"},
	}
}

func wellFormedCode() string {
	a, b := uuid.New(), uuid.New()
	return base64.RawURLEncoding.EncodeToString(append(a[:], b[:]...))
}

func TestCodeGrant_RefusesAMalformedCodeWithoutALookup(t *testing.T) {
	t.Parallel()
	srv := newUnreachableCodeServer(t)
	good := wellFormedCode()
	for name, code := range map[string]string{
		"short":     "abc",
		"long":      strings.Repeat("A", 4096),
		"bad chars": strings.Repeat("!", 43),
		"padded":    good[:42] + "=",
		"nul":       good[:42] + "\x00",
	} {
		resp, body := postForm(t, srv.URL, codeForm(code))
		if resp.StatusCode != http.StatusBadRequest || !strings.Contains(string(body), "invalid_grant") {
			t.Fatalf("%s: %d %s; want 400 invalid_grant", name, resp.StatusCode, body)
		}
	}
	// A well-formed one does reach the store.
	if resp, body := postForm(t, srv.URL, codeForm(good)); resp.StatusCode != http.StatusInternalServerError {
		t.Errorf("well-formed code = %d %s; want 500 from the unreachable store", resp.StatusCode, body)
	}
}

// A store that cannot be reached is a server error, not "try again".
func TestCodeGrant_StoreFailureIsAServerError(t *testing.T) {
	t.Parallel()
	srv := newUnreachableCodeServer(t)
	if resp, body := postForm(t, srv.URL, codeForm(wellFormedCode())); resp.StatusCode != http.StatusInternalServerError {
		t.Fatalf("redemption = %d %s; want 500", resp.StatusCode, body)
	}
}
