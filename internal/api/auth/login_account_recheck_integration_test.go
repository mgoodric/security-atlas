//go:build integration

package auth_test

import (
	"net/http"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/mgoodric/security-atlas/internal/auth/sessions"
	"github.com/mgoodric/security-atlas/internal/auth/users"
)

// #3512: an account refused by the role derivation gets the same answer as one
// refused at the sign-in check, and no session.
func TestOIDCCallback_DerivationAccountCheckAnswers401_3512(t *testing.T) {
	h := newHarness(t)
	rec := signInWith(t, uuid.New(), loginParts{
		idp:     newFakeIdP(t),
		users:   users.NewStoreWithAuthPool(h.app, h.admin),
		session: sessions.NewStore(h.app, time.Hour),
		deriver: deriverFunc(func() error { return users.ErrSignInNotAllowed }),
	})
	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("status = %d, want 401; body = %s", rec.Code, rec.Body.String())
	}
	for _, c := range rec.Result().Cookies() {
		if c.Name == sessions.CookieName && c.Value != "" {
			t.Fatal("refused sign-in got a session cookie")
		}
	}
}
