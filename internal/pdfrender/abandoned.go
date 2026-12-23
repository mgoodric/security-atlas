package pdfrender

import (
	"context"
	"errors"
	"log/slog"
	"time"

	"github.com/mgoodric/security-atlas/internal/api/requestidmw"
)

// abandonedSlowRender is the render time from which a render the caller gave
// up on is a WARN. Ordinary renders take seconds, and a cold chrome on a CI
// runner about 20s (#1847). It is under the 60s default read timeout of common
// proxies, less the 15s queue wait, so a hang such a proxy cuts off still warns.
const abandonedSlowRender = 30 * time.Second

type exportKey struct{}

type exportName struct{ artifact, path string }

// WithExport names the export a render is for, so that a log line about the
// render can be matched to its request.
func WithExport(ctx context.Context, artifact, path string) context.Context {
	return context.WithValue(ctx, exportKey{}, exportName{artifact, path})
}

// logAbandoned records a render that failed after its caller had gone. Do
// returns the caller's error then, which handlers answer without logging, so
// this is the only trace of what the renderer said (#3304). A short render
// that ended in nothing but the cancellation is a closed tab, logged at INFO.
// A renderer failure is a WARN, and so is a long render: it may have hung.
func logAbandoned(ctx context.Context, err error, elapsed time.Duration) {
	level := slog.LevelWarn
	if onlyCancellation(err, ctx.Err()) && elapsed < abandonedSlowRender {
		level = slog.LevelInfo
	}
	e, _ := ctx.Value(exportKey{}).(exportName)
	slog.Log(ctx, level, "pdf render abandoned by caller",
		"artifact", e.artifact,
		"path", e.path,
		"request_id", requestidmw.RequestIDFromContext(ctx),
		"error", err.Error(),
		"elapsed", elapsed,
	)
}

// onlyCancellation reports whether every error at the leaves of err's tree is
// cause. errors.Is(err, cause) is not enough: chromedp's errors for a browser
// that died or dropped its connection wrap context.Canceled next to the reason.
func onlyCancellation(err, cause error) bool {
	switch e := err.(type) {
	case interface{ Unwrap() []error }:
		for _, inner := range e.Unwrap() {
			if !onlyCancellation(inner, cause) {
				return false
			}
		}
		return true
	case interface{ Unwrap() error }:
		if inner := e.Unwrap(); inner != nil {
			return onlyCancellation(inner, cause)
		}
	}
	return errors.Is(err, cause)
}
