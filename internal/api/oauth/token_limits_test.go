package oauth_test

import (
	"context"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/mgoodric/security-atlas/internal/api/oauth"
	"github.com/mgoodric/security-atlas/internal/auth/jwt"
)

// client_credentials and device_code are limited per source address, whatever
// client_id the request names. The clock is pinned, so no bucket refills.
func TestTokenEndpoint_LimitsClientAndDeviceGrantsPerAddress(t *testing.T) {
	t.Parallel()
	for _, grant := range []string{
		oauth.GrantTypeClientCredentials,
		oauth.GrantTypeDeviceCode,
	} {
		t.Run(grant, func(t *testing.T) {
			t.Parallel()
			srv := newDeviceGrantServerNoStore(t) // 60/min per client_id
			for i := range 120 {
				if got := postJunk(t, srv.URL, grant, i); got == http.StatusTooManyRequests {
					t.Fatalf("request %d limited; the address allowance is 120", i+1)
				}
			}
			if got := postJunk(t, srv.URL, grant, 120); got != http.StatusTooManyRequests {
				t.Errorf("request 121 = %d; want 429", got)
			}
		})
	}
}

// The sign-in grants have no address limit: neither junk requests nor a spent
// API key exchange limit stops a valid tenant switch from the same address.
// authorization_code is only shown not to be limited; no code is redeemed.
func TestTokenEndpoint_JunkDoesNotLimitSignInGrants(t *testing.T) {
	t.Parallel()
	srv, signer, _ := newTokenTestServer(t) // 60/min per client_id
	for _, grant := range []string{oauth.GrantTypeTokenExchange, oauth.GrantTypeAuthorizationCode} {
		for i := range 150 {
			if got := postJunk(t, srv.URL, grant, i); got == http.StatusTooManyRequests {
				t.Fatalf("%s: junk request %d limited", grant, i+1)
			}
		}
	}
	for i := range oauth.APIKeyExchangeRatePerMin + 1 {
		resp, _ := postForm(t, srv.URL, url.Values{
			"grant_type":         {oauth.GrantTypeTokenExchange},
			"subject_token":      {"x"},
			"subject_token_type": {oauth.SubjectTokenTypeAPIKey},
		})
		if limited := resp.StatusCode == http.StatusTooManyRequests; limited != (i == oauth.APIKeyExchangeRatePerMin) {
			t.Fatalf("API key exchange %d = %d; the allowance is %d", i+1, resp.StatusCode, oauth.APIKeyExchangeRatePerMin)
		}
	}
	tenant := uuid.New()
	subject, err := signer.Sign(context.Background(), jwt.AtlasClaims{
		RegisteredClaims: jwt.RegisteredClaims{
			Issuer:    testIssuer,
			Subject:   "user:switcher",
			Audience:  []string{testIssuer},
			ExpiresAt: pinnedNow().Add(time.Hour).Unix(),
			IssuedAt:  pinnedNow().Unix(),
			ID:        uuid.NewString(),
		},
		CurrentTenantID:  tenant,
		AvailableTenants: []uuid.UUID{tenant},
	})
	if err != nil {
		t.Fatalf("Sign subject: %v", err)
	}
	resp, body := postForm(t, srv.URL, url.Values{
		"grant_type":             {oauth.GrantTypeTokenExchange},
		"subject_token":          {subject},
		"subject_token_type":     {oauth.SubjectTokenTypeJWT},
		"atlas:target_tenant_id": {tenant.String()},
	})
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("valid switch after junk = %d %s; want 200", resp.StatusCode, body)
	}
}

func postJunk(t *testing.T, srvURL, grant string, i int) int {
	t.Helper()
	resp, _ := postForm(t, srvURL, url.Values{
		"grant_type":    {grant},
		"client_id":     {"client-" + strconv.Itoa(i)},
		"client_secret": {"x"},
	})
	return resp.StatusCode
}

// A device_code of the wrong length or form is refused before it reaches the
// poll tracker or the store (which here has no database).
func TestDeviceGrant_RefusesAMalformedDeviceCode(t *testing.T) {
	t.Parallel()
	srv := newDeviceGrantServerWithStore(t)
	for name, code := range map[string]string{
		"short":     "abc",
		"long":      strings.Repeat("A", 4096),
		"bad chars": strings.Repeat("!", 86),
		"padded":    strings.Repeat("A", 85) + "=",
	} {
		resp, body := postForm(t, srv.URL, url.Values{
			"grant_type":  {oauth.GrantTypeDeviceCode},
			"device_code": {code},
			"client_id":   {"cli"},
		})
		if resp.StatusCode != http.StatusBadRequest || !strings.Contains(string(body), "invalid_grant") {
			t.Errorf("%s: %d %s; want 400 invalid_grant", name, resp.StatusCode, body)
		}
	}
}
