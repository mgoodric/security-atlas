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
// who can sign in, what they may do, or tenant policy. Either outlasts the
// hour the token lasts and the key's revocation, or escapes its role cap.
// Every write route is declared one way or the other in
// testdata/keytoken_writes.golden. Audit-period auditors are matched by
// isAuditorAssignment, since their path carries the period id.
var keyTokenRefusedPaths = []string{
	"/v1/admin/credentials",
	"/v1/admin/scim-credentials",
	"/v1/admin/install/reset-bootstrap",
	"/v1/admin/users",
	"/v1/admin/group-role-mappings",
	"/v1/admin/sso",
	"/v1/admin/super-admins",
	"/v1/admin/tenants",
	"/v1/admin/llm-routing",
	// #3268: tenant policy (module switches, the import local-LLM opt-in).
	"/v1/admin/features/",
	"/v1/controls/imports/settings",
	"/v1/tenants",
	"/v1/calendar/subscription",
	"/v1/me/api-keys",
	// #3226: a password change outlasts the key.
	"/v1/me/password",
	"/oauth/device_authorization/",
}

// refuseKeyTokenMinting answers 403 to a write on one of those routes made
// with a token exchanged from an API key (#3223). It runs after jwtmw.
func refuseKeyTokenMinting(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		claims := jwtmw.FromContext(r.Context())
		if claims != nil && claims.APIKey != nil && r.Method != http.MethodGet && r.Method != http.MethodHead {
			if keyTokenRefused(r.URL.Path) {
				httpresp.WriteError(w, http.StatusForbidden,
					"a token exchanged from an API key cannot change credentials, access or tenant policy; sign in instead")
				return
			}
		}
		next.ServeHTTP(w, r)
	})
}

func keyTokenRefused(path string) bool {
	for _, p := range keyTokenRefusedPaths {
		if strings.HasPrefix(path, p) {
			return true
		}
	}
	return isAuditorAssignment(path)
}

// isAuditorAssignment reports /v1/audit-periods/{id}/auditors[/{userID}].
func isAuditorAssignment(path string) bool {
	rest, ok := strings.CutPrefix(path, "/v1/audit-periods/")
	if !ok {
		return false
	}
	_, tail, _ := strings.Cut(rest, "/")
	return tail == "auditors" || strings.HasPrefix(tail, "auditors/")
}
