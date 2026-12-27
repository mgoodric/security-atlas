package oauth

import (
	"errors"
	"net/url"
	"strings"
	"unicode"
)

// ValidatePublicURL checks ATLAS_PUBLIC_BASE_URL, the base that links people
// open are built on (#3247). Empty is valid: callers fall back.
//
// The error does not echo the value, which may carry credentials.
func ValidatePublicURL(raw string) error {
	if raw == "" {
		return nil
	}
	bad := errors.New("must be an absolute http:// or https:// URL " +
		"with no user name, password, query, fragment or spaces, " +
		"for example https://atlas.example.com")
	// url.Parse keeps spaces in a path and hides an empty "?" or "#".
	if strings.ContainsAny(raw, "?#") || strings.IndexFunc(raw, unicode.IsSpace) >= 0 {
		return bad
	}
	u, err := url.Parse(raw)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Hostname() == "" || u.User != nil {
		return bad
	}
	return nil
}

// browserBase is the base for the URLs a person's browser opens: the public
// URL, or the issuer when there is none. Both come from configuration, never
// from a request.
func browserBase(publicURL, issuer string) string {
	if base := strings.TrimRight(publicURL, "/"); base != "" {
		return base
	}
	return issuer
}
