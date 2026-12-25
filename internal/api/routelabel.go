package api

import (
	"net/http"

	"github.com/go-chi/chi/v5"
	"go.opentelemetry.io/contrib/instrumentation/net/http/otelhttp"
	semconv "go.opentelemetry.io/otel/semconv/v1.43.0"
	"go.opentelemetry.io/otel/trace"
)

// routeLabel adds the matched route pattern as http.route to the request's
// metrics and span (#3500). It sits between otelhttp and the router: the router
// sets the pattern on a copy of the request that otelhttp never sees. It looks
// the route up before serving, so a request the middleware chain refuses, which
// is never routed, is labelled too.
func routeLabel(router *chi.Mux) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		// No labeler means otelhttp filtered this request out.
		if labeler, ok := otelhttp.LabelerFromContext(r.Context()); ok {
			if route := matchedRoute(router, r); route != "" {
				attr := semconv.HTTPRoute(route)
				labeler.Add(attr)
				trace.SpanFromContext(r.Context()).SetAttributes(attr)
			}
		}
		router.ServeHTTP(w, r)
	})
}

// matchedRoute is the router's pattern for the request, never its path, or ""
// when no route matches. A method the metrics report as _OTHER gets no route.
func matchedRoute(router *chi.Mux, r *http.Request) string {
	switch r.Method {
	case http.MethodConnect, http.MethodDelete, http.MethodGet, http.MethodHead,
		http.MethodOptions, http.MethodPatch, http.MethodPost, http.MethodPut,
		http.MethodTrace:
	default:
		return ""
	}
	path := routedPath(r)
	if path == "" {
		path = "/"
	}
	// chi.Mux.RoutePattern is not used: it is empty for a request refused
	// before routing, and "/*" for a path the mounted router does not know.
	return router.Find(chi.NewRouteContext(), r.Method, path)
}
