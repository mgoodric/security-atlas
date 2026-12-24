//go:build integration

package oauth_test

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/mgoodric/security-atlas/internal/api/oauth"
	"github.com/mgoodric/security-atlas/internal/auth/jwt"
	"github.com/mgoodric/security-atlas/internal/auth/jwtmw"
	"github.com/mgoodric/security-atlas/internal/auth/keystore/fsstore"
	"github.com/mgoodric/security-atlas/internal/auth/oauthclient"
	"github.com/mgoodric/security-atlas/internal/auth/revocation"
	"github.com/mgoodric/security-atlas/internal/auth/superadmin"
	"github.com/mgoodric/security-atlas/internal/auth/tokensign"
)

// signInServer is the token, revoke and device-approval endpoints wired to one
// keystore and denylist, with the JWT middleware in front of the authenticated
// routes, as cmd/atlas mounts them.
type signInServer struct {
	srv      *httptest.Server
	signer   *tokensign.Signer
	devCodes *oauth.DeviceCodeStore
	revoked  *revocation.Store
	clientID string
	secret   string
	// duringExchange runs after a tenant switch has accepted its
	// subject_token and before it signs the new one. It runs only for a
	// super_admin subject_token.
	duringExchange *func()
	tenantA        uuid.UUID
	tenantB        uuid.UUID
}

func newSignInServer(t *testing.T) signInServer {
	t.Helper()
	pool := openTokenIntegrationPool(t)
	ks, err := fsstore.Open(t.TempDir())
	if err != nil {
		t.Fatalf("fsstore.Open: %v", err)
	}
	signer := tokensign.New(ks)
	clients := oauthclient.New(pool)
	revoked := revocation.New(pool)
	devCodes := oauth.NewDeviceCodeStore(pool)

	tokenEP := oauth.NewTokenEndpoint(signer, clients, oauth.TokenEndpointConfig{Issuer: testIssuer})
	tokenEP.AttachRevocationStore(revoked)
	tokenEP.AttachDeviceCodeStore(devCodes)
	duringExchange := new(func())
	tokenEP.AttachSuperAdminChecker(superadmin.CheckerFunc(func(context.Context, uuid.UUID) (bool, error) {
		if hook := *duringExchange; hook != nil {
			hook()
		}
		return true, nil
	}))
	clientID, secret := issueClientForTest(t, clients)

	h := oauth.New(ks, oauth.Config{Issuer: testIssuer})
	h.AttachTokenEndpoint(tokenEP)
	h.AttachRevocationEndpoint(oauth.NewRevocationEndpoint(signer, revoked, clients,
		oauth.RevocationEndpointConfig{Issuer: testIssuer}))
	h.AttachIntrospectionEndpoint(oauth.NewIntrospectionEndpoint(signer, revoked, clients,
		oauth.IntrospectionEndpointConfig{Issuer: testIssuer}))
	h.AttachDeviceApprovalEndpoint(oauth.NewDeviceApprovalEndpoint(devCodes, oauth.DeviceApprovalConfig{}))
	router := newRouter(h)
	router.Get("/v1/probe", func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusOK) })

	authed := jwtmw.Middleware(signer, revoked, jwtmw.Options{
		ExpectedIssuer:   testIssuer,
		ExpectedAudience: testIssuer,
	})(router)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/v1/probe" || r.URL.Path == oauth.PathDeviceApprove {
			authed.ServeHTTP(w, r)
			return
		}
		router.ServeHTTP(w, r)
	}))
	t.Cleanup(srv.Close)
	return signInServer{
		srv: srv, signer: signer, devCodes: devCodes, revoked: revoked,
		clientID: clientID, secret: secret, duringExchange: duringExchange,
		tenantA: uuid.New(), tenantB: uuid.New(),
	}
}

// signIn mints what a web sign-in issues: no sign-in ID claim, which is also
// the shape of every token issued before that claim existed.
func (s signInServer) signIn(t *testing.T, userID uuid.UUID, edit ...func(*jwt.AtlasClaims)) string {
	t.Helper()
	now := time.Now()
	claims := jwt.AtlasClaims{
		RegisteredClaims: jwt.RegisteredClaims{
			Issuer:    testIssuer,
			Subject:   "user:" + userID.String(),
			Audience:  []string{testIssuer},
			ExpiresAt: now.Add(time.Hour).Unix(),
			IssuedAt:  now.Unix(),
			NotBefore: now.Add(-time.Minute).Unix(),
			ID:        uuid.NewString(),
		},
		CurrentTenantID:  s.tenantA,
		AvailableTenants: []uuid.UUID{s.tenantA, s.tenantB},
		WebSignIn:        true,
	}
	for _, e := range edit {
		e(&claims)
	}
	tok, err := s.signer.Sign(context.Background(), claims)
	if err != nil {
		t.Fatalf("Sign: %v", err)
	}
	return tok
}

func (s signInServer) probe(t *testing.T, tok string) int {
	t.Helper()
	req, err := http.NewRequest(http.MethodGet, s.srv.URL+"/v1/probe", nil)
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Authorization", "Bearer "+tok)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("GET probe: %v", err)
	}
	_ = resp.Body.Close()
	return resp.StatusCode
}

func (s signInServer) exchange(t *testing.T, tok string, target uuid.UUID) (int, string) {
	t.Helper()
	form := url.Values{}
	form.Set("grant_type", oauth.GrantTypeTokenExchange)
	form.Set("subject_token", tok)
	form.Set("subject_token_type", oauth.SubjectTokenTypeJWT)
	form.Set("atlas:target_tenant_id", target.String())
	resp, body := postFormAt(t, s.srv.URL+oauth.PathToken, form, nil)
	return resp.StatusCode, accessTokenOf(t, resp.StatusCode, body)
}

func (s signInServer) mustExchange(t *testing.T, tok string, target uuid.UUID) string {
	t.Helper()
	status, out := s.exchange(t, tok, target)
	if status != http.StatusOK {
		t.Fatalf("token exchange: status %d, want 200", status)
	}
	return out
}

func (s signInServer) signOut(t *testing.T, tok string) {
	t.Helper()
	form := url.Values{}
	form.Set("token", tok)
	resp, body := postFormAt(t, s.srv.URL+oauth.PathRevoke, form, map[string]string{"Authorization": "Bearer " + tok})
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("self-revoke: status %d body=%s", resp.StatusCode, body)
	}
}

func (s signInServer) introspect(t *testing.T, tok string) map[string]any {
	t.Helper()
	form := url.Values{}
	form.Set("token", tok)
	form.Set("client_id", s.clientID)
	form.Set("client_secret", s.secret)
	resp, body := postFormAt(t, s.srv.URL+oauth.PathIntrospect, form, nil)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("introspect: status %d body=%s", resp.StatusCode, body)
	}
	var out map[string]any
	if err := json.Unmarshal(body, &out); err != nil {
		t.Fatalf("decode introspection: %v", err)
	}
	return out
}

// approve posts a fresh device code to the approve route under tok and returns
// the status and the device_code to redeem.
func (s signInServer) approve(t *testing.T, tok string) (int, string) {
	t.Helper()
	deviceCode, userCode := newDeviceCode(), shortUserCode(t)
	if err := s.devCodes.Insert(context.Background(), oauth.DeviceCodeRow{
		DeviceCode: deviceCode,
		UserCode:   userCode,
		ClientID:   "atlas-cli",
		ExpiresAt:  time.Now().Add(10 * time.Minute),
		CreatedAt:  time.Now(),
	}); err != nil {
		t.Fatalf("Insert device code: %v", err)
	}
	req, err := http.NewRequest(http.MethodPost, s.srv.URL+oauth.PathDeviceApprove,
		strings.NewReader(`{"user_code":`+jsonString(userCode)+`}`))
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer "+tok)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("approve: %v", err)
	}
	_ = resp.Body.Close()
	return resp.StatusCode, deviceCode
}

// deviceSignIn approves a code from a browser session and redeems it.
func (s signInServer) deviceSignIn(t *testing.T, browser string) string {
	t.Helper()
	status, deviceCode := s.approve(t, browser)
	if status != http.StatusOK {
		t.Fatalf("approve from a browser sign-in: status %d, want 200", status)
	}
	form := url.Values{}
	form.Set("grant_type", oauth.GrantTypeDeviceCode)
	form.Set("device_code", deviceCode)
	form.Set("client_id", "atlas-cli")
	resp, body := postFormAt(t, s.srv.URL+oauth.PathToken, form, nil)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("redeem: status %d body=%s", resp.StatusCode, body)
	}
	return accessTokenOf(t, resp.StatusCode, body)
}

func accessTokenOf(t *testing.T, status int, body []byte) string {
	t.Helper()
	if status != http.StatusOK {
		return ""
	}
	var out struct {
		AccessToken string `json:"access_token"`
	}
	if err := json.Unmarshal(body, &out); err != nil || out.AccessToken == "" {
		t.Fatalf("no access_token in response: %v", err)
	}
	return out.AccessToken
}

func TestIntegrationSignOutEndsEveryTokenOfTheSignIn(t *testing.T) {
	s := newSignInServer(t)
	for name, signedOutWith := range map[string]int{"first token": 0, "switched token": 1, "twice switched token": 2} {
		t.Run(name, func(t *testing.T) {
			userID := uuid.New()
			first := s.signIn(t, userID)
			second := s.mustExchange(t, first, s.tenantB)
			third := s.mustExchange(t, second, s.tenantA)
			other := s.signIn(t, userID)
			family := []string{first, second, third}
			for i, tok := range family {
				if got := s.probe(t, tok); got != http.StatusOK {
					t.Fatalf("before sign-out: token %d status %d, want 200", i, got)
				}
			}

			s.signOut(t, family[signedOutWith])

			for i, tok := range family {
				if got := s.probe(t, tok); got != http.StatusUnauthorized {
					t.Errorf("after sign-out: token %d status %d, want 401", i, got)
				}
				if status, _ := s.exchange(t, tok, s.tenantB); status != http.StatusUnauthorized {
					t.Errorf("after sign-out: exchange of token %d status %d, want 401", i, status)
				}
			}
			if got := s.probe(t, other); got != http.StatusOK {
				t.Errorf("a separate sign-in of the same user: status %d, want 200", got)
			}
		})
	}
}

func TestIntegrationOnlyAWebSignInApprovesADevice(t *testing.T) {
	s := newSignInServer(t)
	browser := s.signIn(t, uuid.New())
	device := s.deviceSignIn(t, browser)

	if status, _ := s.approve(t, device); status != http.StatusForbidden {
		t.Errorf("approve with a device token: status %d, want 403", status)
	}
	if status, _ := s.approve(t, s.mustExchange(t, device, s.tenantA)); status != http.StatusForbidden {
		t.Errorf("approve with a device token after a tenant switch: status %d, want 403", status)
	}
	// A device token issued before this change carries no web sign-in claim.
	old := s.signIn(t, uuid.New(), func(c *jwt.AtlasClaims) { c.WebSignIn = false })
	if status, _ := s.approve(t, old); status != http.StatusForbidden {
		t.Errorf("approve without a web sign-in: status %d, want 403", status)
	}
	if status, _ := s.approve(t, s.mustExchange(t, browser, s.tenantB)); status != http.StatusOK {
		t.Errorf("approve with a switched web sign-in: status %d, want 200", status)
	}
}

func TestIntegrationBrowserSignOutLeavesADeviceSignIn(t *testing.T) {
	s := newSignInServer(t)
	browser := s.signIn(t, uuid.New())
	device := s.deviceSignIn(t, browser)

	s.signOut(t, browser)

	if got := s.probe(t, device); got != http.StatusOK {
		t.Errorf("device sign-in after browser sign-out: status %d, want 200", got)
	}
}

func TestIntegrationIntrospectionFollowsTheSignIn(t *testing.T) {
	s := newSignInServer(t)
	var firstID string
	first := s.signIn(t, uuid.New(), func(c *jwt.AtlasClaims) { firstID = c.ID })
	second := s.mustExchange(t, first, s.tenantB)

	for name, tok := range map[string]string{"first": first, "switched": second} {
		out := s.introspect(t, tok)
		if out["active"] != true || out["atlas:sign_in_id"] != firstID {
			t.Errorf("%s token: active=%v sign_in_id=%v, want true and %s",
				name, out["active"], out["atlas:sign_in_id"], firstID)
		}
	}

	s.signOut(t, second)

	if out := s.introspect(t, first); out["active"] != false {
		t.Errorf("sibling after sign-out: active=%v, want false", out["active"])
	}
}

// The sign-in entry has its own lifetime: it must not lapse, or be swept, with
// the token that was presented to sign out.
func TestIntegrationSignInEntryOutlivesThePresentedToken(t *testing.T) {
	s := newSignInServer(t)
	userID := uuid.New()
	var oldID string
	old := s.signIn(t, userID, func(c *jwt.AtlasClaims) {
		oldID = c.ID
		c.ExpiresAt = time.Now().Add(-time.Minute).Unix()
	})
	live := s.signIn(t, userID, func(c *jwt.AtlasClaims) { c.SignInID = oldID })

	before := time.Now()
	form := url.Values{}
	form.Set("token", old)
	resp, body := postFormAt(t, s.srv.URL+oauth.PathRevoke, form, map[string]string{"Authorization": "Bearer " + live})
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("revoke: status %d body=%s", resp.StatusCode, body)
	}

	var until time.Time
	if err := openTokenIntegrationPool(t).QueryRow(context.Background(),
		`SELECT expires_at FROM oauth_revoked_tokens WHERE jti = $1`, "signin:"+oldID).Scan(&until); err != nil {
		t.Fatalf("read sign-in entry: %v", err)
	}
	// Longer than a token lifetime, to cover a switch still in flight.
	if min := before.Add(oauth.AccessTokenLifetime + 4*time.Minute); until.Before(min) {
		t.Errorf("sign-in entry expires %s, want after %s", until, min)
	}

	if _, err := s.revoked.Sweep(context.Background()); err != nil {
		t.Fatalf("Sweep: %v", err)
	}
	if got := s.probe(t, live); got != http.StatusUnauthorized {
		t.Errorf("after sweep: status %d, want 401", got)
	}
}

func TestIntegrationSwitchInFlightDuringSignOut(t *testing.T) {
	s := newSignInServer(t)
	first := s.signIn(t, uuid.New(), func(c *jwt.AtlasClaims) { c.SuperAdmin = true })
	signedOut := false
	*s.duringExchange = func() {
		signedOut = true
		s.signOut(t, first)
	}

	status, switched := s.exchange(t, first, s.tenantB)
	if !signedOut || status != http.StatusOK {
		t.Fatalf("exchange: signed out during=%v status=%d, want true and 200", signedOut, status)
	}
	if got := s.probe(t, switched); got != http.StatusUnauthorized {
		t.Errorf("token signed after sign-out: status %d, want 401", got)
	}
}
