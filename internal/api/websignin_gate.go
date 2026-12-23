package api

import (
	"net/http"
	"strings"

	"github.com/mgoodric/security-atlas/internal/api/httpresp"
	"github.com/mgoodric/security-atlas/internal/auth/jwtmw"
)

// webSignInMessage is what a refused caller is told (#3230).
const webSignInMessage = "Confirm this in the web app, in Approvals. " +
	"A token from an API key, a machine client or a command-line login cannot confirm. " +
	"If you are already in the web app, sign out and sign in again."

// requireWebSignIn answers 403 to a write that only a person signed in to
// the web app may make (#3230), whatever the token's roles. It is mounted
// ahead of authorization so the answer names the web app, and fails closed:
// a request with no verified web sign-in is refused. #3329 adds routes to
// webSignInOnly. testdata/keytoken_writes.golden says "allow" for confirm:
// that file records the key-token gate only.
func requireWebSignIn(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodPost && webSignInOnly(r.URL.Path) && !jwtmw.IsWebSignIn(r.Context()) {
			httpresp.WriteJSON(w, http.StatusForbidden, map[string]string{
				"error":   webSignInMessage,
				"code":    "web_sign_in_required",
				"message": webSignInMessage,
			})
			return
		}
		next.ServeHTTP(w, r)
	})
}

// webSignInOnly reports POST /v1/mcp/write-proposals/{id}/confirm.
func webSignInOnly(path string) bool {
	rest, ok := strings.CutPrefix(path, "/v1/mcp/write-proposals/")
	return ok && strings.HasSuffix(rest, "/confirm")
}
