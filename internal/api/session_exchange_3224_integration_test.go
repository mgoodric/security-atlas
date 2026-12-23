//go:build integration

// The JWT token exchange (tenant switch) honors the revocation list and the
// subject token's own expiry.

package api_test

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"net/http"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/mgoodric/security-atlas/internal/api/oauth"
	"github.com/mgoodric/security-atlas/internal/api/testjwt"
	"github.com/mgoodric/security-atlas/internal/auth/revocation"
)

func claimsOf3224(t *testing.T, token string) (jti string, exp int64) {
	t.Helper()
	parts := strings.Split(token, ".")
	if len(parts) != 3 {
		t.Fatalf("not a JWT")
	}
	raw, err := base64.RawURLEncoding.DecodeString(parts[1])
	if err != nil {
		t.Fatalf("decode: %v", err)
	}
	var c struct {
		JTI string `json:"jti"`
		Exp int64  `json:"exp"`
	}
	if err := json.Unmarshal(raw, &c); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	return c.JTI, c.Exp
}

func (e *env3223) switchTenant(t *testing.T, token string) (int, map[string]any) {
	t.Helper()
	form := url.Values{
		"grant_type":             {oauth.GrantTypeTokenExchange},
		"subject_token":          {token},
		"subject_token_type":     {oauth.SubjectTokenTypeJWT},
		"atlas:target_tenant_id": {e.tenant},
	}
	return e.call(t, http.MethodPost, "/oauth/token", "", "application/x-www-form-urlencoded", form.Encode())
}

func TestTokenExchange3224_RefusesARevokedToken(t *testing.T) {
	t.Parallel()
	e := newEnv3223(t)
	claims := testjwt.OwnerFor(uuid.MustParse(e.tenant), []string{"viewer"})
	claims.Subject = "user:" + uuid.NewString()
	claims.ID = uuid.NewString()
	session := e.srv.IssueTestJWT(t, claims)
	if status, out := e.switchTenant(t, session); status != http.StatusOK {
		t.Fatalf("before revocation = %d %v; want 200", status, out)
	}
	jti, exp := claimsOf3224(t, session)
	if err := revocation.New(e.app).Revoke(context.Background(), jti, time.Unix(exp, 0), "user:test", ""); err != nil {
		t.Fatalf("revoke: %v", err)
	}
	status, out := e.switchTenant(t, session)
	if status != http.StatusUnauthorized || out["error"] != "invalid_token" {
		t.Errorf("after revocation = %d %v; want 401 invalid_token", status, out["error"])
	}
}

func TestTokenExchange3224_KeepsTheSubjectExpiry(t *testing.T) {
	t.Parallel()
	e := newEnv3223(t)
	claims := testjwt.OwnerFor(uuid.MustParse(e.tenant), []string{"viewer"})
	claims.Subject = "user:" + uuid.NewString()
	claims.ExpiresAt = time.Now().Add(5 * time.Minute).Unix()
	short := e.srv.IssueTestJWT(t, claims)
	_, want := claimsOf3224(t, short)

	status, out := e.switchTenant(t, short)
	if status != http.StatusOK {
		t.Fatalf("exchange = %d %v", status, out)
	}
	_, got := claimsOf3224(t, out["access_token"].(string))
	if got > want {
		t.Errorf("new token expires %ds after the subject token", got-want)
	}
	if in, _ := out["expires_in"].(float64); in <= 0 || in > 300 {
		t.Errorf("expires_in = %v; want the remaining lifetime, at most 300", out["expires_in"])
	}
}
