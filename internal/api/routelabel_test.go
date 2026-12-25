package api

import (
	"context"
	"net/http"
	"net/http/httptest"
	"regexp"
	"sort"
	"strings"
	"testing"

	"github.com/go-chi/chi/v5"
	"go.opentelemetry.io/contrib/instrumentation/net/http/otelhttp"
	"go.opentelemetry.io/otel"
	metricnoop "go.opentelemetry.io/otel/metric/noop"
	sdkmetric "go.opentelemetry.io/otel/sdk/metric"
	"go.opentelemetry.io/otel/sdk/metric/metricdata"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	"go.opentelemetry.io/otel/sdk/trace/tracetest"
	tracenoop "go.opentelemetry.io/otel/trace/noop"
)

// #3500: the request metrics and spans of the served handler carry the router's
// pattern, including for requests refused before routing, and nothing when no
// route matches. No database is needed: every request here is answered by the
// middleware.
func TestHTTPRouteTelemetry(t *testing.T) {
	reader := sdkmetric.NewManualReader()
	spans := tracetest.NewSpanRecorder()
	mp := sdkmetric.NewMeterProvider(sdkmetric.WithReader(reader))
	tp := sdktrace.NewTracerProvider(sdktrace.WithSpanProcessor(spans))
	otel.SetMeterProvider(mp)
	otel.SetTracerProvider(tp)
	t.Cleanup(func() {
		otel.SetMeterProvider(metricnoop.NewMeterProvider())
		otel.SetTracerProvider(tracenoop.NewTracerProvider())
	})

	h := routeWalkServer(t).HTTPHandlerForTests()

	cases := []struct {
		method, path string
		status       int
		wantMethod   string
		wantRoute    string
	}{
		// A route on a mounted sub-router and one on the root router, both
		// refused by the credential gate before the router runs.
		{"GET", "/v1/anchors/abc123", 401, "GET", "/v1/anchors/{id}"},
		{"DELETE", "/v1/action-plans/abc123", 401, "DELETE", "/v1/action-plans/{id}"},
		// Served by its handler.
		{"GET", "/.well-known/openid-configuration", 200, "GET", "/.well-known/openid-configuration"},
		// No route: unknown path, wrong method, preflight, made-up method.
		{"GET", "/v1/no-such-thing/abc123", 401, "GET", ""},
		{"PUT", "/v1/anchors/abc123", 401, "PUT", ""},
		{"OPTIONS", "/v1/anchors", 204, "OPTIONS", ""},
		{"BREW", "/v1/anchors", 401, "_OTHER", ""},
		// The router knows QUERY, but the metrics fold it into _OTHER.
		{"QUERY", "/v1/anchors", 401, "_OTHER", ""},
	}
	for _, c := range cases {
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, httptest.NewRequest(c.method, c.path, nil))
		if rec.Code != c.status {
			t.Errorf("%s %s: status %d, want %d", c.method, c.path, rec.Code, c.status)
		}
	}

	ended := spans.Ended()
	if len(ended) != len(cases) {
		t.Fatalf("got %d spans, want %d", len(ended), len(cases))
	}
	for i, c := range cases {
		got := ""
		for _, kv := range ended[i].Attributes() {
			if kv.Key == "http.route" {
				got = kv.Value.AsString()
			}
		}
		if got != c.wantRoute {
			t.Errorf("%s %s: span http.route = %q, want %q", c.method, c.path, got, c.wantRoute)
		}
	}

	var rm metricdata.ResourceMetrics
	if err := reader.Collect(context.Background(), &rm); err != nil {
		t.Fatal(err)
	}
	got := map[string]bool{}
	for _, sm := range rm.ScopeMetrics {
		for _, m := range sm.Metrics {
			if m.Name != "http.server.request.duration" {
				continue
			}
			for _, p := range m.Data.(metricdata.Histogram[float64]).DataPoints {
				method, _ := p.Attributes.Value("http.request.method")
				route, _ := p.Attributes.Value("http.route")
				got[method.AsString()+" "+route.AsString()] = true
			}
		}
	}
	want := map[string]bool{}
	for _, c := range cases {
		want[c.wantMethod+" "+c.wantRoute] = true
	}
	if g, w := keys(got), keys(want); g != w {
		t.Errorf("method and route per series:\n got %s\nwant %s", g, w)
	}
}

func keys(m map[string]bool) string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	sort.Strings(out)
	return strings.Join(out, ", ")
}

// Every registered route resolves to its own pattern, so no route's traffic
// goes unlabelled or lands on another's.
func TestRouteLabelMatchesEveryRegisteredRoute(t *testing.T) {
	t.Setenv("ATLAS_TEST_MODE", "1")
	router := routeWalkServer(t).buildRouter()
	param := regexp.MustCompile(`\{[^}]*\}|\*`)
	n := 0
	if err := chi.Walk(router, func(method, route string, _ http.Handler, _ ...func(http.Handler) http.Handler) error {
		n++
		r := httptest.NewRequest(method, param.ReplaceAllString(route, "x1"), nil)
		if got := matchedRoute(router, r); got != route {
			t.Errorf("%s %s: matched %q", method, route, got)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if n == 0 {
		t.Fatal("no routes walked")
	}
}

// The label is added before the request is served, so it is there however the
// chain ends, and a panic still propagates.
func TestRouteLabelSurvivesPanic(t *testing.T) {
	router := chi.NewRouter()
	router.Use(func(http.Handler) http.Handler {
		return http.HandlerFunc(func(http.ResponseWriter, *http.Request) { panic("boom") })
	})
	router.Get("/v1/things/{id}", func(http.ResponseWriter, *http.Request) {})

	labeler := &otelhttp.Labeler{}
	r := httptest.NewRequest(http.MethodGet, "/v1/things/abc123", nil)
	r = r.WithContext(otelhttp.ContextWithLabeler(r.Context(), labeler))

	defer func() {
		if recover() == nil {
			t.Error("the panic did not propagate")
		}
		attrs := labeler.Get()
		if len(attrs) != 1 || attrs[0].Value.AsString() != "/v1/things/{id}" {
			t.Errorf("labeler attributes = %v", attrs)
		}
	}()
	routeLabel(router).ServeHTTP(httptest.NewRecorder(), r)
}
