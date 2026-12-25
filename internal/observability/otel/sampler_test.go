package otel

import (
	"bytes"
	"context"
	"log/slog"
	"slices"
	"strings"
	"testing"

	"go.opentelemetry.io/otel"
)

const (
	descDefault   = "ParentBased{root:TraceIDRatioBased{0.1},"
	descRatioHalf = "TraceIDRatioBased{0.5}"
)

func TestSamplerFromEnv(t *testing.T) {
	bad := []string{envTracesSamplerArg}
	badName := []string{envTracesSampler}
	const pbRatio = "parentbased_traceidratio"

	cases := []struct {
		sampler, arg string
		// desc is a prefix of the sampler's Description().
		desc, name, wantArg string
		unusable            []string
	}{
		// No name: atlas's own default, with the argument alone honored.
		{"", "", descDefault, pbRatio, "0.1", nil},
		{"  ", "", descDefault, pbRatio, "0.1", nil},
		{"", "0.5", "ParentBased{root:TraceIDRatioBased{0.5},", pbRatio, "0.5", nil},
		{"", "1", "ParentBased{root:TraceIDRatioBased{1},", pbRatio, "1", nil},
		{"", "0.1", descDefault, pbRatio, "0.1", nil},
		{"", "0", descDefault, pbRatio, "0.1", bad},
		{"", "-1", descDefault, pbRatio, "0.1", bad},
		{"", "1.5", descDefault, pbRatio, "0.1", bad},
		{"", "abc", descDefault, pbRatio, "0.1", bad},

		{"always_on", "", "AlwaysOnSampler", "always_on", "", nil},
		{"always_off", "", "AlwaysOffSampler", "always_off", "", nil},
		{"always_off", "0.5", "AlwaysOffSampler", "always_off", "", nil},
		{" Always_On ", "", "AlwaysOnSampler", "always_on", "", nil},
		{"parentbased_always_on", "", "ParentBased{root:AlwaysOnSampler,", "parentbased_always_on", "", nil},
		{"parentbased_always_off", "", "ParentBased{root:AlwaysOffSampler,", "parentbased_always_off", "", nil},

		{"traceidratio", "0.5", descRatioHalf, "traceidratio", "0.5", nil},
		{"traceidratio", "", "TraceIDRatioBased{1}", "traceidratio", "1", nil},
		{"traceidratio", "0", "TraceIDRatioBased{0}", "traceidratio", "0", nil},
		{"traceidratio", "1.5", "TraceIDRatioBased{1}", "traceidratio", "1", bad},
		{"traceidratio", "-0.1", "TraceIDRatioBased{1}", "traceidratio", "1", bad},
		{"traceidratio", "NaN", "TraceIDRatioBased{1}", "traceidratio", "1", bad},
		{"traceidratio", "0.5x", "TraceIDRatioBased{1}", "traceidratio", "1", bad},

		{pbRatio, " 0.5 ", "ParentBased{root:TraceIDRatioBased{0.5},", pbRatio, "0.5", nil},
		{pbRatio, "", "ParentBased{root:TraceIDRatioBased{1},", pbRatio, "1", nil},
		{pbRatio, "0", "ParentBased{root:TraceIDRatioBased{0},", pbRatio, "0", nil},
		{pbRatio, "abc", "ParentBased{root:TraceIDRatioBased{1},", pbRatio, "1", bad},

		// A name the SDK does not build behaves as if unset.
		{"sometimes", "", descDefault, pbRatio, "0.1", badName},
		{"jaeger_remote", "0.5", "ParentBased{root:TraceIDRatioBased{0.5},", pbRatio, "0.5", badName},
		{"xray", "abc", descDefault, pbRatio, "0.1", []string{envTracesSampler, envTracesSamplerArg}},
	}
	for _, tc := range cases {
		t.Run(tc.sampler+"/"+tc.arg, func(t *testing.T) {
			t.Setenv(envTracesSampler, tc.sampler)
			t.Setenv(envTracesSamplerArg, tc.arg)
			got := samplerFromEnv()
			if d := got.sampler.Description(); !strings.HasPrefix(d, tc.desc) {
				t.Errorf("description = %q; want prefix %q", d, tc.desc)
			}
			if got.name != tc.name || got.arg != tc.wantArg {
				t.Errorf("name, arg = %q, %q; want %q, %q", got.name, got.arg, tc.name, tc.wantArg)
			}
			if !slices.Equal(got.unusable, tc.unusable) {
				t.Errorf("unusable = %v; want %v", got.unusable, tc.unusable)
			}
		})
	}
}

// TestInit_Sampler proves the resolved sampler is the one installed, and
// that the startup log says so.
func TestInit_Sampler(t *testing.T) {
	cases := []struct {
		name, sampler, arg string
		sampled            bool
		want               []string
		notWant            string
	}{
		{
			name: "always_on", sampler: "always_on", sampled: true,
			want: []string{"sampler=always_on "}, notWant: "sampler_arg",
		},
		{
			name: "always_off", sampler: "always_off", sampled: false,
			want: []string{"sampler=always_off "}, notWant: "unusable",
		},
		{
			name: "unknown name", sampler: "sometimes", arg: "1", sampled: true,
			want: []string{
				`level=WARN msg="atlas: opentelemetry: unusable sampling setting" variable=OTEL_TRACES_SAMPLER value=sometimes using="parentbased_traceidratio 1"`,
				"sampler=parentbased_traceidratio sampler_arg=1 ",
			},
			notWant: "sampler=sometimes",
		},
		{
			name: "unusable arg", sampler: "traceidratio", arg: "lots", sampled: true,
			want: []string{
				`variable=OTEL_TRACES_SAMPLER_ARG value=lots using="traceidratio 1"`,
				"sampler=traceidratio sampler_arg=1 ",
			},
			notWant: "sampler_arg=lots",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			withSavedGlobals(t)
			t.Setenv(EnvEndpoint, "localhost:4318")
			t.Setenv(EnvProtocol, "http/protobuf")
			t.Setenv(EnvMetricsFallback, "")
			t.Setenv(envTracesSampler, tc.sampler)
			t.Setenv(envTracesSamplerArg, tc.arg)

			buf := &bytes.Buffer{}
			res, err := Init(context.Background(), Options{Logger: slog.New(slog.NewTextHandler(buf, nil))})
			if err != nil {
				t.Fatalf("Init: %v", err)
			}
			// A canceled context keeps shutdown from waiting on a
			// collector that is not there.
			ctx, cancel := context.WithCancel(context.Background())
			cancel()
			defer func() { _ = res.Shutdown(ctx) }()

			_, span := otel.Tracer("test").Start(context.Background(), "root")
			if got := span.SpanContext().IsSampled(); got != tc.sampled {
				t.Errorf("IsSampled = %v; want %v", got, tc.sampled)
			}
			out := buf.String()
			for _, want := range tc.want {
				if !strings.Contains(out, want) {
					t.Errorf("startup log missing %q: %q", want, out)
				}
			}
			if strings.Contains(out, tc.notWant) {
				t.Errorf("startup log contains %q: %q", tc.notWant, out)
			}
		})
	}
}
