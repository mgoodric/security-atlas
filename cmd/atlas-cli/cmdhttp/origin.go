package cmdhttp

// #3248: a bearer the user did not type, the saved sign-in, must reach only
// the server that issued it. Go's http.Client keeps Authorization on a
// redirect to another port or to a subdomain, so the check is in Guard, which
// sees every hop.

import (
	"errors"
	"net"
	"net/url"
	"strings"
	"sync/atomic"
)

// ErrOtherOrigin is returned, before anything is sent, for a request outside
// the pinned origin.
var ErrOtherOrigin = errors.New("refusing to send the saved sign-in to another origin")

var pinnedOrigin atomic.Pointer[string]

// PinOrigin makes Guard refuse every request, redirects included, whose
// origin is not origin (as Origin returns it). "" removes the pin.
func PinOrigin(origin string) { pinnedOrigin.Store(&origin) }

// Origin is raw's scheme, host and port, with the default port filled in. ok
// is false unless raw is an http or https URL with a host.
func Origin(raw string) (origin string, ok bool) {
	u, err := url.Parse(raw)
	if err != nil || u.Hostname() == "" {
		return "", false
	}
	scheme := strings.ToLower(u.Scheme)
	port := u.Port()
	switch {
	case scheme != "http" && scheme != "https":
		return "", false
	case port == "" && scheme == "http":
		port = "80"
	case port == "":
		port = "443"
	}
	return scheme + "://" + net.JoinHostPort(strings.ToLower(u.Hostname()), port), true
}
