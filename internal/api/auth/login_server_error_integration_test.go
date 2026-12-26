//go:build integration

package auth_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"

	authapi "github.com/mgoodric/security-atlas/internal/api/auth"
	"github.com/mgoodric/security-atlas/internal/auth/oidc"
	"github.com/mgoodric/security-atlas/internal/auth/sessions"
	"github.com/mgoodric/security-atlas/internal/auth/users"
)

type deriverFunc func() error

func (f deriverFunc) DeriveOnLogin(context.Context, uuid.UUID, string, []string) error { return f() }

// loginParts are the callback's collaborators, each replaceable to make one
// step fail.
type loginParts struct {
	idp     *fakeIdP
	users   *users.Store
	session *sessions.Store
	deriver authapi.OIDCGroupDeriver
	// beforeCallback runs after the flow has started.
	beforeCallback func()
}

func ownPool(t *testing.T, env string) *pgxpool.Pool {
	t.Helper()
	p, err := pgxpool.New(context.Background(), os.Getenv(env))
	if err != nil {
		t.Fatalf("pool: %v", err)
	}
	t.Cleanup(p.Close)
	return p
}

func closedPool(t *testing.T) *pgxpool.Pool {
	t.Helper()
	p := ownPool(t, "DATABASE_URL_APP")
	p.Close()
	return p
}

func signInWith(t *testing.T, tenant uuid.UUID, p loginParts) *httptest.ResponseRecorder {
	t.Helper()
	authn := oidc.New(stubResolver{cfg: oidc.IdpConfig{
		ID:           uuid.New(),
		TenantID:     tenant,
		Name:         "primary",
		IssuerURL:    p.idp.srv.URL,
		ClientID:     fakeClientID,
		ClientSecret: "test-secret",
		RedirectURL:  "http://localhost:9999/auth/oidc/callback",
	}}, testStateKey, loopbackIdP)
	login, err := authn.BeginLogin(context.Background(), oidc.LoginInput{TenantID: tenant, IdpName: "primary"}, false)
	if err != nil {
		t.Fatalf("BeginLogin: %v", err)
	}
	var state string
	for _, c := range login.Cookies {
		switch c.Name {
		case oidc.StateCookie:
			state = c.Value
		case oidc.NonceCookie:
			p.idp.nonce = c.Value
		}
	}
	handler := authapi.New(authn, p.users, p.session, false, nil)
	if p.deriver != nil {
		handler.AttachGroupDeriver(p.deriver)
	}
	if p.beforeCallback != nil {
		p.beforeCallback()
	}
	req := httptest.NewRequest(http.MethodGet, fmt.Sprintf(
		"/auth/oidc/callback?tenant_id=%s&code=test-code&state=%s",
		tenant, url.QueryEscape(state)), nil)
	for _, c := range login.Cookies {
		req.AddCookie(c)
	}
	rec := httptest.NewRecorder()
	handler.OIDCCallback(rec, req)
	return rec
}

func TestOIDCCallback_ServerErrorsAnswerFixedMessage(t *testing.T) {
	const closed = "closed pool"
	for name, tc := range map[string]struct {
		status  int
		cause   string
		arrange func(t *testing.T, h harness, p *loginParts)
	}{
		"code exchange": {http.StatusBadGateway, "connection refused", func(_ *testing.T, _ harness, p *loginParts) {
			p.beforeCallback = p.idp.srv.Close
		}},
		"first user check": {http.StatusInternalServerError, closed, func(t *testing.T, h harness, p *loginParts) {
			p.users = users.NewStoreWithAuthPool(h.app, closedPool(t))
		}},
		"first user reload": {http.StatusInternalServerError, closed, func(t *testing.T, h harness, p *loginParts) {
			p.users = users.NewStoreWithAuthPool(closedPool(t), h.admin)
		}},
		"user upsert": {http.StatusInternalServerError, closed, func(t *testing.T, _ harness, p *loginParts) {
			p.users = users.NewStore(closedPool(t))
		}},
		"role derivation": {http.StatusInternalServerError, "example derive failure", func(_ *testing.T, _ harness, p *loginParts) {
			p.deriver = deriverFunc(func() error { return errors.New("example derive failure") })
		}},
		"role derivation waited too long": {http.StatusServiceUnavailable, "lock not acquired", func(_ *testing.T, _ harness, p *loginParts) {
			p.deriver = deriverFunc(func() error { return users.ErrRosterBusy })
		}},
		"session version": {http.StatusInternalServerError, closed, func(t *testing.T, h harness, p *loginParts) {
			own := ownPool(t, "DATABASE_URL_APP")
			p.users = users.NewStoreWithAuthPool(own, h.admin)
			p.deriver = deriverFunc(func() error { own.Close(); return nil })
		}},
		"session insert": {http.StatusInternalServerError, closed, func(t *testing.T, _ harness, p *loginParts) {
			p.session = sessions.NewStore(closedPool(t), time.Hour)
		}},
	} {
		t.Run(name, func(t *testing.T) {
			h := newHarness(t)
			p := loginParts{
				idp:     newFakeIdP(t),
				users:   users.NewStoreWithAuthPool(h.app, h.admin),
				session: sessions.NewStore(h.app, time.Hour),
			}
			tc.arrange(t, h, &p)
			logs := captureSlog(t)

			rec := signInWith(t, uuid.New(), p)
			for _, c := range rec.Result().Cookies() {
				if c.Name == sessions.CookieName && c.Value != "" {
					t.Errorf("failed sign-in got a session cookie")
				}
			}

			if rec.Code != tc.status {
				t.Fatalf("status = %d %s, want %d", rec.Code, rec.Body.String(), tc.status)
			}
			var body map[string]string
			if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
				t.Fatalf("body %q: %v", rec.Body.String(), err)
			}
			if len(body) != 1 || body["error"] != authapi.ErrMsgSignInFailed {
				t.Errorf("body = %q, want only the fixed message", rec.Body.String())
			}
			n := 0
			for line := range strings.Lines(logs.String()) {
				if strings.Contains(line, tc.cause) {
					n++
				}
			}
			if n != 1 {
				t.Errorf("log lines with %q = %d, want 1:\n%s", tc.cause, n, logs.String())
			}
		})
	}
}
