package main

import (
	"fmt"

	oauthapi "github.com/mgoodric/security-atlas/internal/api/oauth"
)

// resolvePublicURL picks the base for links people open (#3247). set is
// ATLAS_PUBLIC_BASE_URL, the operator's own value: a bad one is an error.
// composeDefault is ATLAS_PUBLIC_BASE_URL_DEFAULT, which the compose files
// build from the web port. A port that holds an address
// (WEB_PORT=127.0.0.1:3000) makes it a non-URL on an install that works, so
// a bad default is dropped with a warning.
func resolvePublicURL(set, composeDefault string) (url, warning string, err error) {
	if set != "" {
		if err := oauthapi.ValidatePublicURL(set); err != nil {
			return "", "", fmt.Errorf("ATLAS_PUBLIC_BASE_URL %w", err)
		}
		return set, "", nil
	}
	if oauthapi.ValidatePublicURL(composeDefault) != nil {
		return "", "the default public URL built from WEB_PORT (or EDGE_WEB_PORT) is not a URL " +
			"and is ignored; set ATLAS_PUBLIC_BASE_URL so login and notification links work. " +
			"Until then `atlas-cli login` links and the discovery document's authorization_endpoint use ATLAS_ISSUER_URL, which a browser usually can't reach", nil
	}
	return composeDefault, "", nil
}
