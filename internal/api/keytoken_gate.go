package api

import (
	"net/http"
	"strings"

	"github.com/mgoodric/security-atlas/internal/api/httpresp"
	"github.com/mgoodric/security-atlas/internal/auth/jwtmw"
)

// keyTokenRefusedPaths are the routes a key-derived token may not write:
// those that create or approve a credential (an API key, a SCIM token, a
// calendar feed URL, an invite link, a device sign-in) and those that change
// who can sign in or what they may do. Either outlasts the hour the token
// lasts and the key's revocation, or escapes its role cap. Every /v1/admin
// write is declared one way or the other in keytoken_gate_test.go.
var keyTokenRefusedPaths = []string{
	"/v1/admin/credentials",
	"/v1/admin/scim-credentials",
	"/v1/admin/install/reset-bootstrap",
	"/v1/admin/users",
	"/v1/admin/group-role-mappings",
	"/v1/admin/sso",
	"/v1/admin/super-admins",
	"/v1/admin/tenants",
	"/v1/calendar/subscription",
	"/v1/me/api-keys",
	"/oauth/device_authorization/",
}

// refuseKeyTokenMinting answers 403 to a write on one of those routes made
// with a token exchanged from an API key (#3223). It runs after jwtmw.
func refuseKeyTokenMinting(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		claims := jwtmw.FromContext(r.Context())
		if claims != nil && claims.APIKey != nil && r.Method != http.MethodGet && r.Method != http.MethodHead {
			for _, p := range keyTokenRefusedPaths {
				if strings.HasPrefix(r.URL.Path, p) {
					httpresp.WriteError(w, http.StatusForbidden,
						"a token exchanged from an API key cannot change credentials or access; sign in instead")
					return
				}
			}
		}
		next.ServeHTTP(w, r)
	})
}
