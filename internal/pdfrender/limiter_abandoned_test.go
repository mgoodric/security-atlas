package pdfrender

import (
	"bytes"
	"context"
	"errors"
	"log"
	"log/slog"
	"strings"
	"testing"
	"time"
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
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			logged := captureLog(t)
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()

			_, err := New(1, time.Minute, time.Second).Do(ctx, tc.render(cancel))
			if !errors.Is(err, context.Canceled) {
				t.Fatalf("Do: err = %v, want context.Canceled", err)
			}
			got := logged.String()
			if n := strings.Count(got, "pdf render abandoned by caller"); n != 1 {
				t.Fatalf("abandoned render logged %d times, want 1:\n%s", n, got)
			}
			for _, want := range tc.want {
				if !strings.Contains(got, want) {
					t.Errorf("log is missing %q:\n%s", want, got)
				}
			}
		})
	}
}
