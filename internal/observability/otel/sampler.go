package otel

import (
	"fmt"
	"log/slog"
	"os"
	"strconv"
	"strings"

	sdktrace "go.opentelemetry.io/otel/sdk/trace"
)

// The OTel-standard sampler variables.
const (
	envTracesSampler    = "OTEL_TRACES_SAMPLER"
	envTracesSamplerArg = "OTEL_TRACES_SAMPLER_ARG"
)

// The sampler names the pinned SDK accepts (sdk/trace/sampler_env.go).
const (
	samplerAlwaysOn                = "always_on"
	samplerAlwaysOff               = "always_off"
	samplerTraceIDRatio            = "traceidratio"
	samplerParentBasedAlwaysOn     = "parentbased_always_on"
	samplerParentBasedAlwaysOff    = "parentbased_always_off"
	samplerParentBasedTraceIDRatio = "parentbased_traceidratio"
)

const (
	// defaultSampleRatio is atlas's ratio when no sampler is named
	// (P0-A5: never sample everything by default).
	defaultSampleRatio = 0.1
	// namedSampleRatio is the OTel default ratio for a named ratio
	// sampler whose argument is unset or unusable.
	namedSampleRatio = 1.0
)

// samplerChoice is the sampler atlas installs, with what the startup log
// says about it.
type samplerChoice struct {
	sampler sdktrace.Sampler
	name    string
	// arg is the ratio in use; empty for samplers that take none.
	arg string
	// unusable lists the variables whose value was not used.
	unusable []string
}

// logUnusable names each value atlas could not use, with the sampler that
// is used instead.
func (c samplerChoice) logUnusable(logger *slog.Logger) {
	using := c.name
	if c.arg != "" {
		using += " " + c.arg
	}
	for _, variable := range c.unusable {
		logger.Warn("atlas: opentelemetry: unusable sampling setting",
			slog.String("variable", variable),
			slog.String("value", os.Getenv(variable)),
			slog.String("using", using),
		)
	}
}

// samplerFromEnv resolves OTEL_TRACES_SAMPLER and OTEL_TRACES_SAMPLER_ARG.
// The result is always passed to WithSampler, because the SDK's own default
// when the name is unset is to sample everything. A bad value is reported,
// never an error: it must not stop the start.
func samplerFromEnv() samplerChoice {
	name := strings.ToLower(strings.TrimSpace(os.Getenv(envTracesSampler)))
	switch name {
	case samplerAlwaysOn:
		return samplerChoice{sampler: sdktrace.AlwaysSample(), name: name}
	case samplerAlwaysOff:
		return samplerChoice{sampler: sdktrace.NeverSample(), name: name}
	case samplerParentBasedAlwaysOn:
		return samplerChoice{sampler: sdktrace.ParentBased(sdktrace.AlwaysSample()), name: name}
	case samplerParentBasedAlwaysOff:
		return samplerChoice{sampler: sdktrace.ParentBased(sdktrace.NeverSample()), name: name}
	case samplerTraceIDRatio, samplerParentBasedTraceIDRatio:
		return namedRatioSampler(name)
	case "":
		return defaultSampler()
	default:
		// An unrecognized name behaves as if it were unset.
		choice := defaultSampler()
		choice.unusable = append([]string{envTracesSampler}, choice.unusable...)
		return choice
	}
}

// namedRatioSampler builds the ratio sampler the operator asked for by name.
// The valid argument range is [0, 1].
func namedRatioSampler(name string) samplerChoice {
	ratio := namedSampleRatio
	var unusable []string
	if raw := strings.TrimSpace(os.Getenv(envTracesSamplerArg)); raw != "" {
		v, err := strconv.ParseFloat(raw, 64)
		// Written as a negated range so that NaN is rejected too.
		if err != nil || !(v >= 0 && v <= 1) {
			unusable = []string{envTracesSamplerArg}
		} else {
			ratio = v
		}
	}
	sampler := sdktrace.TraceIDRatioBased(ratio)
	if name == samplerParentBasedTraceIDRatio {
		sampler = sdktrace.ParentBased(sampler)
	}
	return samplerChoice{sampler: sampler, name: name, arg: formatRatio(ratio), unusable: unusable}
}

// defaultSampler is what atlas uses when no sampler is named. The argument
// alone still sets the ratio, in (0, 1].
func defaultSampler() samplerChoice {
	raw := strings.TrimSpace(os.Getenv(envTracesSamplerArg))
	ratio := parseFloat(raw, defaultSampleRatio)
	var unusable []string
	// parseFloat returns the fallback it was given only when it rejects
	// the value, so two different fallbacks expose a rejection.
	if raw != "" && ratio == defaultSampleRatio && parseFloat(raw, namedSampleRatio) == namedSampleRatio {
		unusable = []string{envTracesSamplerArg}
	}
	return samplerChoice{
		sampler:  sdktrace.ParentBased(sdktrace.TraceIDRatioBased(ratio)),
		name:     samplerParentBasedTraceIDRatio,
		arg:      formatRatio(ratio),
		unusable: unusable,
	}
}

func formatRatio(ratio float64) string {
	return strconv.FormatFloat(ratio, 'g', -1, 64)
}

// parseFloat parses a ratio in (0, 1]; falls back to the supplied default
// on any error.
func parseFloat(raw string, fallback float64) float64 {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return fallback
	}
	var f float64
	if _, err := fmt.Sscanf(raw, "%f", &f); err != nil {
		return fallback
	}
	if f <= 0 || f > 1 {
		return fallback
	}
	return f
}
