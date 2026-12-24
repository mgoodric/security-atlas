package api

import (
	"net/http"
	"strings"

	"github.com/go-chi/chi/v5"

	"github.com/mgoodric/security-atlas/internal/api/httpresp"
	"github.com/mgoodric/security-atlas/internal/auth/jwtmw"
)

// webSignInMessage is what a refused caller is told (#3230, #3329).
const webSignInMessage = "Do this in the web app. " +
	"A token from an API key, a machine client or a command-line login cannot approve or change mappings. " +
	"If you are already in the web app, sign out and sign in again."

// webSignInAccountMessage is what a refused account change is told.
const webSignInAccountMessage = "Do this in the web app. " +
	"A token from an API key, a machine client or a command-line login cannot change who has access, " +
	"how people sign in or where they are signed in. " +
	"If you are already in the web app, sign out and sign in again."

// webSignInLLMMessage is what a refused routing change is told.
const webSignInLLMMessage = "Send this with the token of a password or single-sign-on login. " +
	"A token from an API key, a machine client or a command-line login cannot set where AI drafting is sent."

// webSignInRoutes are the writes that only a person signed in to the web app
// may make, each a POST or a PATCH. Each approves AI or imported work, or
// changes a control mapping. Exception, policy, framework-scope and risk-acceptance approvals
// and manual attestations are deliberately not here (#3329 decisions log).
var webSignInRoutes = routeSet(
	// AI proposals and drafts.
	"/v1/mcp/write-proposals/{id}/confirm",
	"/v1/questionnaires/{id}/answers/{qid}/ai-approve",
	"/v1/questionnaires/{id}/questions/{qid}/scf-mapping/{proposalID}/approve",
	"/v1/board/narrative/approve",
	"/v1/board-packs/{id}/sections/{key}/approve",
	"/v1/controls/checklist/sections/{id}:approve",
	// Control mappings and remaps.
	"/v1/controls/remap-proposals/{id}/approve",
	"/v1/controls/remap-proposals/approve-unchanged",
	"/v1/admin/crosswalk-edge-remap-proposals/{id}/approve",
	"/v1/admin/crosswalk-edge-remap-proposals/approve-unchanged",
	"/v1/mapping-overlays/remap-proposals/{id}/approve",
	"/v1/mapping-overlays",
	"/v1/mapping-overlays/import",
	"/v1/mapping-overlays/carry-over",
	"/v1/mapping-overlays/{id}/retire",
	"/v1/oscal/component-claims/{id}:accept",
	"/v1/oscal/component-claims/{id}/scf-anchor",
	// Imports.
	"/v1/controls/imports/{id}/approve-clear",
	"/v1/controls/imports/{id}/rows/{row}/approve",
	"/v1/risks/imports/{id}/approve",
	"/v1/risks/imports/{id}/rows/{row}/approve",
)

// routeSet is a chi router used only to match paths, so that a path reaches
// this gate exactly when it reaches the handler's pattern.
func routeSet(patterns ...string) *chi.Mux {
	m := chi.NewRouter()
	for _, p := range patterns {
		m.Handle(p, http.HandlerFunc(func(http.ResponseWriter, *http.Request) {}))
	}
	return m
}

// requireWebSignIn answers 403 to a write that only a person signed in to
// the web app may make, whatever the token's roles. It is mounted ahead of
// authorization so the answer names the web app, and fails closed: a request
// with no verified web sign-in is refused.
func requireWebSignIn(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if msg := webSignInRefusal(r); msg != "" && !jwtmw.IsWebSignIn(r.Context()) {
			httpresp.WriteJSON(w, http.StatusForbidden, map[string]string{
				"error":   msg,
				"code":    "web_sign_in_required",
				"message": msg,
			})
			return
		}
		next.ServeHTTP(w, r)
	})
}

// webSignInRefusal returns the refusal for a write that needs a web sign-in, or
// "" for any other request. Those writes are the approvals and mapping writes
// in webSignInRoutes (#3230, #3329), and creating a way to sign in (an invite
// link, a password-reset link, the SSO provider, a SCIM credential), giving,
// changing or taking away access (super admin, role assignment, group-role
// mappings, module access, audit-period auditors), saving cloud LLM routing and
// ending the caller's sessions. A command-line login that could do one of the
// latter could make itself a web sign-in, give itself more, lock others out, or
// sign the owner out. ADR 0030 records that rule, including what stays open to
// a command-line login. testdata/websignin_writes.golden classifies every
// privileged write route, and testdata/keytoken_writes.golden marks the gated
// ones "web" or "refuse+web".
func webSignInRefusal(r *http.Request) string {
	method, path := r.Method, routedPath(r)
	if method == http.MethodGet || method == http.MethodHead || method == http.MethodOptions {
		return ""
	}
	if (method == http.MethodPost || method == http.MethodPatch) && webSignInOnly(r) {
		return webSignInMessage
	}
	// Saving cloud LLM routing sends the tenant's drafting to a provider
	// account. Clearing it reverts to the local model, so DELETE stays open.
	if method == http.MethodPut && path == "/v1/admin/llm-routing" {
		return webSignInLLMMessage
	}
	switch {
	// A SCIM credential can change a provisioned user's email, and with it
	// which IdP account signs in as them. Revoking one grants nothing.
	case path == "/v1/admin/sso", path == "/v1/admin/scim-credentials",
		// Granting and demoting: a demote could leave no working super admin.
		path == "/v1/admin/super-admins", strings.HasPrefix(path, "/v1/admin/super-admins/"),
		isAuditorAssignment(path),
		path == "/v1/admin/group-role-mappings",
		strings.HasPrefix(path, "/v1/admin/group-role-mappings/"),
		path == "/v1/me/sessions", strings.HasPrefix(path, "/v1/me/sessions/"):
		return webSignInAccountMessage
	}
	rest, ok := strings.CutPrefix(path, "/v1/admin/users/")
	if !ok {
		return ""
	}
	switch {
	case rest == "invites", rest == "invites/settings",
		strings.HasPrefix(rest, "invites/") && strings.HasSuffix(rest, "/reissue"),
		strings.HasSuffix(rest, "/password-reset"),
		rest == "assign", rest == "revoke",
		strings.HasSuffix(rest, "/roles"),
		strings.HasSuffix(rest, "/module-access"):
		return webSignInAccountMessage
	}
	return ""
}

// routedPath is the path chi routes on: the escaped form when the request has
// one, so an encoded slash in a parameter cannot step around a check.
func routedPath(r *http.Request) string {
	if r.URL.RawPath != "" {
		return r.URL.RawPath
	}
	return r.URL.Path
}

// webSignInOnly reports a path in webSignInRoutes.
func webSignInOnly(r *http.Request) bool {
	return webSignInRoutes.Match(chi.NewRouteContext(), http.MethodPost, routedPath(r))
}
