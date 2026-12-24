package api

import (
	"net/http"

	"github.com/go-chi/chi/v5"

	"github.com/mgoodric/security-atlas/internal/api/httpresp"
	"github.com/mgoodric/security-atlas/internal/auth/jwtmw"
)

// webSignInMessage is what a refused caller is told (#3230, #3329).
const webSignInMessage = "Do this in the web app. " +
	"A token from an API key, a machine client or a command-line login cannot approve or change mappings. " +
	"If you are already in the web app, sign out and sign in again."

// webSignInRoutes are the writes that only a person signed in to the web app
// may make, each a POST or a PATCH. Each approves AI or imported work, or changes a control
// mapping. Exception, policy, framework-scope and risk-acceptance approvals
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

// requireWebSignIn answers 403 to a write in webSignInRoutes, whatever the
// token's roles. It is mounted ahead of authorization so the answer names the
// web app, and fails closed: a request with no verified web sign-in is
// refused. testdata/keytoken_writes.golden marks these routes "web".
func requireWebSignIn(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if (r.Method == http.MethodPost || r.Method == http.MethodPatch) && webSignInOnly(r) && !jwtmw.IsWebSignIn(r.Context()) {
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

// webSignInOnly matches the path chi routes on: the escaped form when the
// request has one, so an encoded slash in a parameter cannot step around it.
func webSignInOnly(r *http.Request) bool {
	path := r.URL.RawPath
	if path == "" {
		path = r.URL.Path
	}
	return webSignInRoutes.Match(chi.NewRouteContext(), http.MethodPost, path)
}
