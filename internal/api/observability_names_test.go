package api_test

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"reflect"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"

	"go.opentelemetry.io/otel"
	metricnoop "go.opentelemetry.io/otel/metric/noop"
	tracenoop "go.opentelemetry.io/otel/trace/noop"
	"gopkg.in/yaml.v3"

	"github.com/mgoodric/security-atlas/internal/api"
	atlasotel "github.com/mgoodric/security-atlas/internal/observability/otel"
)

// #3493: the example dashboard and the trace-to-metrics queries may only use
// metric and label names atlas exports. The names come from running atlas's
// own instrumentation (OTel init, runtime metrics, pgx tracer, HTTP handler),
// so a renamed instrument or a library upgrade fails here as surely as a typo
// in a query does. No database or collector is needed.
func TestObservabilityExampleUsesExportedMetricNames(t *testing.T) {
	queries := exampleQueries(t)
	exported := exportedMetrics(t)

	for _, q := range queries {
		names, labels := promNames(q.expr)
		if len(names) == 0 {
			t.Errorf("%s: no metric name found in %q", q.where, q.expr)
		}
		for _, m := range promLegend.FindAllStringSubmatch(q.legend, -1) {
			labels = append(labels, m[1])
		}
		// The collector turns the service.name resource attribute into a
		// label on every series; le is the histogram bucket bound.
		known := map[string]bool{"service_name": true, "le": true}
		for _, n := range names {
			l, ok := exported[n]
			if !ok {
				t.Errorf("%s: atlas exports no metric %q", q.where, n)
			}
			for k := range l {
				known[k] = true
			}
		}
		for _, l := range labels {
			if !known[l] {
				t.Errorf("%s: no label %q on %v", q.where, l, names)
			}
		}
	}
}

// #3503: a point on the latency chart opens its trace only if the collector
// exports exemplars, Prometheus stores them and the panel asks for them.
func TestObservabilityExampleLinksLatencyToTraces(t *testing.T) {
	const dir = "../../deploy/observability/"
	read := func(name string, into any) {
		t.Helper()
		raw, err := os.ReadFile(dir + name)
		if err != nil {
			t.Fatal(err)
		}
		// The dashboard's JSON is YAML too.
		if err := yaml.Unmarshal(raw, into); err != nil {
			t.Fatalf("%s: %v", name, err)
		}
	}

	var collector struct {
		Exporters struct {
			Prometheus struct {
				EnableOpenMetrics bool `yaml:"enable_open_metrics"`
			}
		}
	}
	read("otel-collector-config.yaml", &collector)
	if !collector.Exporters.Prometheus.EnableOpenMetrics {
		t.Error("collector: the prometheus exporter needs enable_open_metrics: true")
	}

	var compose struct {
		Services struct{ Prometheus struct{ Command []string } }
	}
	read("docker-compose.yml", &compose)
	var features []string
	for _, arg := range compose.Services.Prometheus.Command {
		if v, ok := strings.CutPrefix(arg, "--enable-feature="); ok {
			features = append(features, strings.Split(v, ",")...)
		}
	}
	if !slices.Contains(features, "exemplar-storage") {
		t.Error("docker-compose: prometheus needs --enable-feature=exemplar-storage")
	}

	var dash struct {
		Panels []struct {
			Targets []struct {
				Expr     string
				Exemplar bool
			}
		}
	}
	read("dashboards/security-atlas-overview.json", &dash)
	linked := false
	for _, p := range dash.Panels {
		for _, tg := range p.Targets {
			linked = linked || tg.Exemplar && strings.Contains(tg.Expr, "http_server_request_duration_seconds_bucket")
		}
	}
	if !linked {
		t.Error("dashboard: no HTTP latency query has exemplar: true")
	}
}

type promQuery struct{ where, expr, legend string }

var (
	promString  = regexp.MustCompile(`"(?:[^"\\]|\\.)*"`)
	promMatcher = regexp.MustCompile(`([a-zA-Z_]\w*)\s*(?:=~|!~|!=|=)`)
	promGroupBy = regexp.MustCompile(`\b(?:by|without)\s*\(([^)]*)\)`)
	promLegend  = regexp.MustCompile(`\{\{\s*(\w+)\s*\}\}`)
	// Selectors, range windows, Grafana variables and numbers.
	promNoise = regexp.MustCompile(`\{[^}]*\}|\[[^\]]*\]|\$+\w+|\b\d[\w.]*`)
	promIdent = regexp.MustCompile(`[a-zA-Z_:][\w:]*`)
)

// promNames splits a PromQL expression into the metric and label names it uses.
// An identifier left over after selectors and group-by clauses are removed,
// and not called as a function, is a metric name.
func promNames(expr string) (metrics, labels []string) {
	for _, m := range promMatcher.FindAllStringSubmatch(promString.ReplaceAllString(expr, `""`), -1) {
		labels = append(labels, m[1])
	}
	for _, m := range promGroupBy.FindAllStringSubmatch(expr, -1) {
		labels = append(labels, promIdent.FindAllString(m[1], -1)...)
	}
	rest := promString.ReplaceAllString(expr, "")
	rest = promNoise.ReplaceAllString(promGroupBy.ReplaceAllString(rest, " "), " ")
	for _, loc := range promIdent.FindAllStringIndex(rest, -1) {
		if !strings.HasPrefix(strings.TrimSpace(rest[loc[1]:]), "(") {
			metrics = append(metrics, rest[loc[0]:loc[1]])
		}
	}
	return metrics, labels
}

// exampleQueries returns every Prometheus query the example ships.
func exampleQueries(t *testing.T) []promQuery {
	t.Helper()
	const dir = "../../deploy/observability/"

	var dash struct {
		Panels []struct {
			Title      string
			Datasource struct{ Type string }
			Targets    []struct{ Expr, LegendFormat string }
		}
	}
	raw, err := os.ReadFile(dir + "dashboards/security-atlas-overview.json")
	if err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(raw, &dash); err != nil {
		t.Fatal(err)
	}
	var out []promQuery
	for _, p := range dash.Panels {
		if p.Datasource.Type != "prometheus" {
			continue
		}
		for _, tg := range p.Targets {
			out = append(out, promQuery{"panel " + p.Title, tg.Expr, tg.LegendFormat})
		}
	}
	panelQueries := len(out)

	var ds struct {
		Datasources []struct {
			JSONData struct {
				TracesToMetrics struct {
					Tags    []struct{ Key, Value string }
					Queries []struct{ Name, Query string }
				} `yaml:"tracesToMetrics"`
			} `yaml:"jsonData"`
		}
	}
	raw, err = os.ReadFile(dir + "grafana-datasources.yaml")
	if err != nil {
		t.Fatal(err)
	}
	if err := yaml.Unmarshal(raw, &ds); err != nil {
		t.Fatal(err)
	}
	for _, d := range ds.Datasources {
		ttm := d.JSONData.TracesToMetrics
		for _, q := range ttm.Queries {
			out = append(out, promQuery{where: "trace-to-metrics " + q.Name, expr: q.Query})
		}
		// $__tags expands to matchers on each tag's value (the label name),
		// or on the key itself, which is no Prometheus label if it has a dot.
		for _, tag := range ttm.Tags {
			if tag.Value != "service_name" {
				t.Errorf("trace-to-metrics tag %q must map to the label service_name, got %q", tag.Key, tag.Value)
			}
		}
	}
	if panelQueries == 0 || len(out) == panelQueries {
		t.Fatalf("found %d panel queries and %d trace-to-metrics queries; want some of each",
			panelQueries, len(out)-panelQueries)
	}
	return out
}

var promSample = regexp.MustCompile(`(?m)^([a-zA-Z_:][\w:]*)(?:\{(.*)\})? `)

// startTelemetry runs atlas's OTel init with the Prometheus reader on.
func startTelemetry(t *testing.T) (context.Context, *atlasotel.Result) {
	t.Helper()
	// Nothing listens on port 1: the push exporter and the database both fail.
	t.Setenv(atlasotel.EnvEndpoint, "http://127.0.0.1:1")
	t.Setenv(atlasotel.EnvProtocol, "")
	t.Setenv(atlasotel.EnvMetricsFallback, "true")
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	t.Cleanup(cancel)

	res, err := atlasotel.Init(ctx, atlasotel.Options{})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		stop, done := context.WithTimeout(context.Background(), time.Second)
		defer done()
		_ = res.Shutdown(stop) // the final push has nowhere to go
		otel.SetMeterProvider(metricnoop.NewMeterProvider())
		otel.SetTracerProvider(tracenoop.NewTracerProvider())
	})
	return ctx, res
}

// The HTTP server metrics carry the labels the dashboard uses and no others,
// however else the requests differ (#3500).
func TestHTTPServerMetricsKeepTheDashboardLabels(t *testing.T) {
	ctx, res := startTelemetry(t)
	pool, err := atlasotel.NewTracedPool(ctx, "postgres://atlas@127.0.0.1:1/atlas?connect_timeout=1")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(pool.Close)
	srv := api.New(api.Config{})
	srv.AttachDB(pool)
	h := srv.HTTPHandlerForTests()

	plain := httptest.NewRequest(http.MethodGet, "http://example.com/v1/anchors", nil)
	secure := httptest.NewRequest(http.MethodGet, "https://other.example:8443/v1/anchors?limit=1", nil)
	secure.Proto, secure.ProtoMajor, secure.ProtoMinor = "HTTP/2.0", 2, 0
	old := httptest.NewRequest(http.MethodGet, "http://third.example:81/v1/anchors", strings.NewReader("body"))
	old.Proto, old.ProtoMajor, old.ProtoMinor = "HTTP/1.0", 1, 0
	old.Header.Set("User-Agent", "example")
	for _, r := range []*http.Request{plain, secure, old} {
		h.ServeHTTP(httptest.NewRecorder(), r)
	}

	rec := httptest.NewRecorder()
	res.PrometheusHandler.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/metrics", nil))
	got := map[string]map[string]bool{}
	for _, m := range promSample.FindAllStringSubmatch(rec.Body.String(), -1) {
		name, ok := strings.CutSuffix(m[1], "_count")
		if !ok || !strings.HasPrefix(name, "http_server_") {
			continue
		}
		var labels []string
		for _, l := range promMatcher.FindAllStringSubmatch(promString.ReplaceAllString(m[2], `""`), -1) {
			// The reader adds the instrumentation scope; the collector does not.
			if !strings.HasPrefix(l[1], "otel_scope_") {
				labels = append(labels, l[1])
			}
		}
		slices.Sort(labels)
		if got[name] == nil {
			got[name] = map[string]bool{}
		}
		got[name][strings.Join(labels, ",")] = true
	}
	sizes := map[string]bool{"http_request_method,http_response_status_code": true}
	want := map[string]map[string]bool{
		"http_server_request_duration_seconds": {"http_request_method,http_response_status_code,http_route": true},
		"http_server_request_body_size_bytes":  sizes,
		"http_server_response_body_size_bytes": sizes,
	}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("label sets per HTTP metric:\n got %v\nwant %v", got, want)
	}
	// One series per histogram: the three requests differ in nothing kept.
	for name := range want {
		if n := len(regexp.MustCompile(`(?m)^`+name+`_count\{`).FindAllString(rec.Body.String(), -1)); n != 1 {
			t.Errorf("%s: %d series, want 1", name, n)
		}
	}
}

// exportedMetrics runs atlas's instrumentation once and returns each metric
// name it exports with that metric's label names. It reads atlas's own
// Prometheus reader, which names metrics as the collector's exporter does.
func exportedMetrics(t *testing.T) map[string]map[string]bool {
	t.Helper()
	ctx, res := startTelemetry(t)
	if err := atlasotel.StartRuntimeMetrics(); err != nil {
		t.Fatal(err)
	}
	pool, err := atlasotel.NewTracedPool(ctx, "postgres://atlas@127.0.0.1:1/atlas?connect_timeout=1")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(pool.Close)
	if err := pool.Ping(ctx); err == nil {
		t.Fatal("ping of a closed port succeeded")
	}
	srv := api.New(api.Config{})
	srv.AttachDB(pool)
	srv.HTTPHandlerForTests().ServeHTTP(httptest.NewRecorder(),
		httptest.NewRequest(http.MethodGet, "/v1/anchors", nil))

	rec := httptest.NewRecorder()
	res.PrometheusHandler.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/metrics", nil))

	out := map[string]map[string]bool{}
	for _, m := range promSample.FindAllStringSubmatch(rec.Body.String(), -1) {
		labels := map[string]bool{}
		for _, l := range promMatcher.FindAllStringSubmatch(promString.ReplaceAllString(m[2], `""`), -1) {
			labels[l[1]] = true
		}
		if out[m[1]] == nil {
			out[m[1]] = map[string]bool{}
		}
		for l := range labels {
			out[m[1]][l] = true
		}
	}
	return out
}
