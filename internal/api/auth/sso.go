package auth

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/url"
	"strings"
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

// forBrowser runs an OIDC route. A refusal to a browser navigation (one that
// accepts text/html) goes to the sign-in page with the same fixed message an
// API client gets as JSON.
func forBrowser(w http.ResponseWriter, r *http.Request, next http.HandlerFunc) {
	if !strings.Contains(r.Header.Get("Accept"), "text/html") {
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
	w.Header().Del("Content-Type")
	http.Redirect(w, r, "/login?error="+url.QueryEscape(msg), http.StatusFound)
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

func (r *refusalRecorder) Write(p []byte) (int, error) {
	if r.status >= http.StatusBadRequest {
		return r.body.Write(p)
	}
	return r.ResponseWriter.Write(p)
}
