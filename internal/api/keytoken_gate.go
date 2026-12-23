package api

import (
	"net/http"
	"strings"

	"github.com/mgoodric/security-atlas/internal/api/httpresp"
	"github.com/mgoodric/security-atlas/internal/auth/jwtmw"
)

// credentialMintingPaths are the routes whose writes create or approve a
// credential: an API key, a SCIM token, a calendar feed URL or a device
// sign-in. Each would outlive the hour a key-derived token lasts, or escape
// its role cap. A route that hands out a new secret belongs here.
var credentialMintingPaths = []string{
	"/v1/admin/credentials",
	"/v1/admin/scim-credentials",
	"/v1/admin/install/reset-bootstrap",
	"/v1/calendar/subscription",
	"/v1/me/api-keys",
	"/oauth/device_authorization/",
}

// refuseKeyTokenMinting answers 403 to a write on a credential-minting route
// made with a token exchanged from an API key (#3223). It runs after jwtmw.
func refuseKeyTokenMinting(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		claims := jwtmw.FromContext(r.Context())
		if claims != nil && claims.APIKey != nil && r.Method != http.MethodGet && r.Method != http.MethodHead {
			for _, p := range credentialMintingPaths {
				if strings.HasPrefix(r.URL.Path, p) {
					httpresp.WriteError(w, http.StatusForbidden,
						"a token exchanged from an API key cannot create or change credentials; sign in instead")
					return
				}
			}
		}
		next.ServeHTTP(w, r)
	})
}
