package pdfrender

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"log"
	"log/slog"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/mgoodric/security-atlas/internal/api/requestidmw"
)

// captureLog sends the default logger to a buffer until the test ends. It is
// process-wide, so its callers are not parallel.
func captureLog(t *testing.T) *bytes.Buffer {
	t.Helper()
	var buf bytes.Buffer
	prev, out, flags := slog.Default(), log.Writer(), log.Flags()
	slog.SetDefault(slog.New(slog.NewTextHandler(&buf, nil)))
	t.Cleanup(func() {
		slog.SetDefault(prev)
		// SetDefault also points the log package at the new handler.
		log.SetOutput(out)
		log.SetFlags(flags)
	})
	return &buf
}

// #3304: Do answers an abandoned render with the caller's error, which the
// handlers do not log, so Do logs what the renderer said.
func TestDo_AbandonedRenderIsLogged(t *testing.T) {
	cases := []struct {
		name   string
		render func(cancel context.CancelFunc) renderFunc
		want   []string
	}{
		{
			"chrome fails as the client leaves",
			func(cancel context.CancelFunc) renderFunc {
				return func(context.Context) ([]byte, error) {
					cancel()
					return nil, errors.New("chrome crashed")
				}
			},
			[]string{"level=WARN", `error="chrome crashed"`, "elapsed="},
		},
		{
			"client leaves a hung render",
			func(cancel context.CancelFunc) renderFunc {
				return func(ctx context.Context) ([]byte, error) {
					cancel()
					<-ctx.Done()
					return nil, renderError(ctx.Err())
				}
			},
			[]string{"level=INFO", "context canceled", "elapsed="},
		},
		{
			// The shape of chromedp v0.24.8's browserExitError.
			"chrome dies as the client leaves",
			func(cancel context.CancelFunc) renderFunc {
				return func(context.Context) ([]byte, error) {
					cancel()
					return nil, renderError(fmt.Errorf("browser process exited: %w: %w",
						errors.New("signal: killed"), context.Canceled))
				}
			},
			[]string{"level=WARN", "signal: killed"},
		},
		{
			// The shape of chromedp v0.24.8's Browser.lostError.
			"chrome drops the connection as the client leaves",
			func(cancel context.CancelFunc) renderFunc {
				return func(context.Context) ([]byte, error) {
					cancel()
					return nil, renderError(fmt.Errorf("lost the connection to the browser: %w: %w",
						io.EOF, context.Canceled))
				}
			},
			[]string{"level=WARN", "EOF"},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			logged := captureLog(t)
			ctx := requestidmw.WithRequestID(context.Background(), "req-1")
			ctx, cancel := context.WithCancel(WithExport(ctx, "policy", "/v1/policies/p/pdf"))
			defer cancel()

			_, err := New(1, time.Minute, time.Second).Do(ctx, tc.render(cancel))
			if !errors.Is(err, context.Canceled) {
				t.Fatalf("Do: err = %v, want context.Canceled", err)
			}
			got := logged.String()
			if n := strings.Count(got, "pdf render abandoned by caller"); n != 1 {
				t.Fatalf("abandoned render logged %d times, want 1:\n%s", n, got)
			}
			for _, want := range append(tc.want,
				"artifact=policy", "path=/v1/policies/p/pdf", "request_id=req-1") {
				if !strings.Contains(got, want) {
					t.Errorf("log is missing %q:\n%s", want, got)
				}
			}
		})
	}
}

// #3304: a render the caller sat through for a long time may have hung, so the
// plain cancellation is a WARN then.
func TestDo_AbandonedSlowRenderWarns(t *testing.T) {
	for _, tc := range []struct {
		after time.Duration
		want  string
	}{
		{abandonedSlowRender - time.Second, "level=INFO"},
		{abandonedSlowRender, "level=WARN"},
	} {
		logged := captureLog(t)
		synctest.Test(t, func(t *testing.T) {
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			time.AfterFunc(tc.after, cancel)
			_, _ = New(1, time.Hour, time.Second).Do(ctx, func(ctx context.Context) ([]byte, error) {
				<-ctx.Done()
				return nil, renderError(ctx.Err())
			})
		})
		if got := logged.String(); !strings.Contains(got, tc.want) {
			t.Errorf("abandoned after %v, want %s:\n%s", tc.after, tc.want, got)
		}
	}
}
