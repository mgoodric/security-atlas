// Pure-Go tests of the API key exchange (#3223); the HTTP chain, RLS and
// revocation are covered by internal/api's integration tests.
package oauth_test

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/mgoodric/security-atlas/internal/api/credstore"
	"github.com/mgoodric/security-atlas/internal/api/oauth"
	"github.com/mgoodric/security-atlas/internal/auth/apikeystore"
	"github.com/mgoodric/security-atlas/internal/auth/keystore/fsstore"
	"github.com/mgoodric/security-atlas/internal/auth/tokensign"
)

type fakeKeys struct {
	key               credstore.Credential
	authErr, writeErr error
}

func (f fakeKeys) Authenticate(context.Context, string) (credstore.Credential, error) {
	return f.key, f.authErr
}

func (f fakeKeys) RecordExchange(context.Context, credstore.Credential, string, time.Time) error {
	return f.writeErr
}

func exchangeWith(t *testing.T, keys oauth.APIKeyExchanger, form url.Values) (int, map[string]any) {
	t.Helper()
	ks, err := fsstore.Open(t.TempDir())
	if err != nil {
		t.Fatalf("fsstore: %v", err)
	}
	ep := oauth.NewTokenEndpoint(tokensign.New(ks), nil, oauth.TokenEndpointConfig{Issuer: "https://atlas.test"})
	h := oauth.New(ks, oauth.Config{Issuer: "https://atlas.test"})
	h.AttachTokenEndpoint(ep)
	if keys != nil {
		h.AttachAPIKeyExchanger(keys)
	}
	if form == nil {
		form = url.Values{"subject_token": {"atlas_k"}}
	}
	form.Set("grant_type", oauth.GrantTypeTokenExchange)
	form.Set("subject_token_type", oauth.SubjectTokenTypeAPIKey)
	req := httptest.NewRequest(http.MethodPost, "/oauth/token", strings.NewReader(form.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	w := httptest.NewRecorder()
	ep.ServeHTTP(w, req)
	out := map[string]any{}
	_ = json.Unmarshal(w.Body.Bytes(), &out)
	return w.Code, out
}

func personalKey() credstore.Credential {
	return credstore.Credential{
		ID: "key_" + uuid.NewString(), UserID: uuid.NewString(), TenantID: uuid.NewString(),
		ScopePredicate: "{}", OwnerRoles: []string{"viewer"}, Purpose: credstore.PurposeAPIAccess,
	}
}

func TestAPIKeyExchangeOutcomes(t *testing.T) {
	t.Parallel()
	with := func(mutate func(*credstore.Credential)) fakeKeys {
		k := personalKey()
		mutate(&k)
		return fakeKeys{key: k}
	}
	boom := errors.New("db down")
	cases := map[string]struct {
		keys oauth.APIKeyExchanger
		form url.Values
		want int
	}{
		"personal key":   {fakeKeys{key: personalKey()}, nil, http.StatusOK},
		"not configured": {nil, nil, http.StatusServiceUnavailable},
		"no token":       {fakeKeys{}, url.Values{}, http.StatusBadRequest},
		"unknown":        {fakeKeys{authErr: apikeystore.ErrUnknownKey}, nil, http.StatusUnauthorized},
		"lookup fails":   {fakeKeys{authErr: boom}, nil, http.StatusInternalServerError},
		"record fails":   {fakeKeys{key: personalKey(), writeErr: boom}, nil, http.StatusInternalServerError},
		"revoked race":   {fakeKeys{key: personalKey(), writeErr: apikeystore.ErrUnknownKey}, nil, http.StatusUnauthorized},
		"unbound":        {with(func(k *credstore.Credential) { k.UserID = k.ID }), nil, http.StatusUnauthorized},
		"kinds":          {with(func(k *credstore.Credential) { k.Kinds = []string{"x"} }), nil, http.StatusUnauthorized},
		"admin flag":     {with(func(k *credstore.Credential) { k.IsAdmin = true }), nil, http.StatusUnauthorized},
		"approver flag":  {with(func(k *credstore.Credential) { k.IsApprover = true }), nil, http.StatusUnauthorized},
		"predicate":      {with(func(k *credstore.Credential) { k.ScopePredicate = `{"env":["prod"]}` }), nil, http.StatusUnauthorized},
		"policy sync":    {with(func(k *credstore.Credential) { k.Purpose = credstore.PurposePolicySync }), nil, http.StatusUnauthorized},
		"bad tenant":     {with(func(k *credstore.Credential) { k.TenantID = "nope" }), nil, http.StatusInternalServerError},
		"expiring now": {with(func(k *credstore.Credential) {
			k.TTL, k.IssuedAt = time.Second, time.Now().Add(-time.Minute)
		}), nil, http.StatusUnauthorized},
		"other tenant": {fakeKeys{key: personalKey()}, url.Values{
			"subject_token": {"atlas_k"}, "atlas:target_tenant_id": {uuid.NewString()},
		}, http.StatusForbidden},
	}
	for name, c := range cases {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			got, out := exchangeWith(t, c.keys, c.form)
			if got != c.want {
				t.Fatalf("status = %d %v; want %d", got, out, c.want)
			}
			if _, has := out["access_token"]; has != (c.want == http.StatusOK) {
				t.Errorf("access_token present = %v for status %d", has, got)
			}
		})
	}
}
