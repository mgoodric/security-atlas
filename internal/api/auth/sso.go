package auth

import (
	"bytes"
	"context"
	"encoding/json"
	"log/slog"
	"net/http"
	"net/url"
	"strings"

	"github.com/mgoodric/security-atlas/internal/api/requestidmw"
)

// AttachSSOProbe wires the check behind SSOAvailable. Attach it only where
// an SSO sign-in can finish: the DB-backed IdP resolver, a secret key and
// the AS.
func (h *Handler) AttachSSOProbe(f func(context.Context) (bool, error)) { h.ssoConfigured = f }

// SSOAvailable reports whether the sign-in page should offer SSO.
func (h *Handler) SSOAvailable(ctx context.Context) (bool, error) {
	if h.ssoConfigured == nil {
		return false, nil
	}
	return h.ssoConfigured(ctx)
}

// wantsPage reports a browser navigation, as opposed to an API client.
func wantsPage(r *http.Request) bool {
	return strings.Contains(r.Header.Get("Accept"), "text/html")
}

// forBrowser runs an OIDC route. A refusal to a browser navigation goes to the
// sign-in page with the same fixed message an API client gets as JSON, and
// with the path the person was headed for. returnPath is "/" when there is
// none.
func forBrowser(w http.ResponseWriter, r *http.Request, returnPath string, next http.HandlerFunc) {
	if !wantsPage(r) {
		next(w, r)
		return
	}
	rec := &refusalRecorder{ResponseWriter: w}
	next(rec, r)
	if rec.status < http.StatusBadRequest {
		return
	}
	var body struct {
		Error string `json:"error"`
	}
	msg := "sign-in failed"
	if json.Unmarshal(rec.body.Bytes(), &body) == nil && body.Error != "" {
		msg = body.Error
	}
	if msg == "auth_provider_unavailable" {
		msg = "the identity provider cannot be reached; try again shortly"
	}
	// The redirect hides the status from traces, so it is logged here. msg
	// is one of this package's fixed texts.
	slog.WarnContext(r.Context(), "oidc sign-in refused",
		"request_id", requestidmw.RequestIDFromContext(r.Context()),
		"status", rec.status, "message", msg)
	query := url.Values{"error": {msg}}
	if returnPath != "/" {
		query.Set("from", returnPath)
	}
	w.Header().Del("Content-Type")
	http.Redirect(w, r, "/login?"+query.Encode(), http.StatusFound)
}

// refusalRecorder holds back a refusal; anything else goes straight through.
// Headers, cookies included, are the real response's.
type refusalRecorder struct {
	http.ResponseWriter
	status int
	body   bytes.Buffer
}

func (r *refusalRecorder) WriteHeader(code int) {
	r.status = code
	if code < http.StatusBadRequest {
		r.ResponseWriter.WriteHeader(code)
	}
}

// Write keeps a refusal's body and drops every other one: these routes only
// redirect or refuse, and a redirect needs no body.
func (r *refusalRecorder) Write(p []byte) (int, error) {
	if r.status >= http.StatusBadRequest {
		return r.body.Write(p)
	}
	return len(p), nil
}
