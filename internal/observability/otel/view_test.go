package otel

import (
	"context"
	"testing"

	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/metric"
	sdkmetric "go.opentelemetry.io/otel/sdk/metric"
	"go.opentelemetry.io/otel/sdk/metric/metricdata"
	"go.opentelemetry.io/otel/trace"
)

// An exemplar of an HTTP server metric links to its trace and carries nothing
// else, so the attributes the view leaves out do not come back with it (#3500).
func TestHTTPServerExemplarsCarryOnlyTheTraceLink(t *testing.T) {
	reader := sdkmetric.NewManualReader()
	mp := sdkmetric.NewMeterProvider(sdkmetric.WithReader(reader), sdkmetric.WithView(httpServerView))
	h, err := mp.Meter("test").Float64Histogram("http.server.request.duration",
		metric.WithExplicitBucketBoundaries(1, 2))
	if err != nil {
		t.Fatal(err)
	}
	ctx := trace.ContextWithSpanContext(context.Background(), trace.NewSpanContext(trace.SpanContextConfig{
		TraceID: trace.TraceID{1}, SpanID: trace.SpanID{1}, TraceFlags: trace.FlagsSampled,
	}))
	h.Record(ctx, 0.5, metric.WithAttributes(
		attribute.String("http.request.method", "GET"),
		attribute.String("url.scheme", "http"),
	))

	var rm metricdata.ResourceMetrics
	if err := reader.Collect(context.Background(), &rm); err != nil {
		t.Fatal(err)
	}
	exemplars := rm.ScopeMetrics[0].Metrics[0].Data.(metricdata.Histogram[float64]).DataPoints[0].Exemplars
	if len(exemplars) != 1 {
		t.Fatalf("got %d exemplars, want 1", len(exemplars))
	}
	if len(exemplars[0].TraceID) == 0 || len(exemplars[0].FilteredAttributes) != 0 {
		t.Errorf("exemplar trace id %x, attributes %v; want a trace id and no attributes",
			exemplars[0].TraceID, exemplars[0].FilteredAttributes)
	}
}
