// Package pdfrendertest holds the check the PDF export handlers share: a
// client that gives up stops the render (#3281). It needs no Chrome. Not for
// production use.
package pdfrendertest

import (
	"bytes"
	"context"
	"errors"
	"log"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/mgoodric/security-atlas/internal/api/httperr"
	"github.com/mgoodric/security-atlas/internal/pdfrender"
)

// wait bounds each step, far below the render deadline, so only the
// cancellation can end the render in time.
const wait = 30 * time.Second

// AssertCancelStopsRender serves h, sends it req, cancels the request while the
// render is in progress, and fails t unless the render drops its browser and
// gives its slot back, and the handler answers 499 without logging an error.
// The limiter's line about the abandoned render must name the export.
// The browser is a CHROME_DEBUG_URL that reads and never answers. req's scheme
// and host are replaced by those of the server it starts.
//
// It sets CHROME_DEBUG_URL, the default limiter and the default logger, which
// are process-wide: do not call it from a parallel test.
func AssertCancelStopsRender(t *testing.T, h http.Handler, req *http.Request) {
	t.Helper()

	readLog := captureLog(t)
	answered := make(chan int, 1)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		rec := &statusRecorder{ResponseWriter: w}
		h.ServeHTTP(rec, r)
		answered <- rec.status
	}))
	t.Cleanup(srv.Close)

	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen: %v", err)
	}
	dialled, hungUp, stop := make(chan struct{}), make(chan struct{}), make(chan struct{})
	go func() {
		conn, err := l.Accept()
		if err != nil {
			return
		}
		go func() { <-stop; _ = conn.Close() }()
		buf := make([]byte, 4096)
		if _, err := conn.Read(buf); err != nil {
			return
		}
		close(dialled)
		for {
			if _, err := conn.Read(buf); err != nil {
				close(hungUp)
				return
			}
		}
	}()
	// Cleanups run last first, so the browser closes before the server. That
	// ends a render that ignored the cancellation and lets the server close.
	t.Cleanup(func() { close(stop); _ = l.Close() })
	t.Setenv("CHROME_DEBUG_URL", "ws://"+l.Addr().String()+"/devtools/browser/hung")

	lim := pdfrender.New(1, 10*wait, wait)
	t.Cleanup(pdfrender.SetDefaultForTest(lim))

	ctx, cancel := context.WithCancel(req.Context())
	defer cancel()
	req = req.Clone(ctx)
	req.URL.Scheme, req.URL.Host, req.Host = "http", srv.Listener.Addr().String(), ""
	done := make(chan error, 1)
	go func() {
		resp, err := http.DefaultClient.Do(req)
		if err == nil {
			_ = resp.Body.Close()
			err = errors.New(resp.Status)
		}
		done <- err
	}()

	select {
	case <-dialled:
	case err := <-done:
		t.Fatalf("%s %s ended before it rendered: %v", req.Method, req.URL.Path, err)
	case <-time.After(wait):
		t.Fatal("the render never reached the browser")
	}
	cancel()
	select {
	case <-hungUp:
	case <-time.After(wait):
		t.Fatal("the request was cancelled and the render kept its browser")
	}
	if _, err := lim.Do(context.Background(), func(context.Context) ([]byte, error) {
		return nil, nil
	}); err != nil {
		t.Fatalf("the request was cancelled and the render kept its slot: %v", err)
	}
	select {
	case status := <-answered:
		if status != httperr.StatusClientClosedRequest {
			t.Errorf("a cancelled request answered %d, want %d", status, httperr.StatusClientClosedRequest)
		}
	case <-time.After(wait):
		t.Fatal("the handler never returned")
	}
	logged := readLog()
	if strings.Contains(logged, "level=ERROR") {
		t.Errorf("a cancelled request logged an error:\n%s", logged)
	}
	_, line, _ := strings.Cut(logged, `msg="pdf render abandoned by caller"`)
	line, _, _ = strings.Cut(line, "\n")
	if !strings.Contains(line, "path="+req.URL.Path+" ") || strings.Contains(line, `artifact=""`) ||
		strings.Contains(line, `request_id=""`) {
		t.Errorf("the abandoned render's log line does not name the export:\n%s", logged)
	}
}

type statusRecorder struct {
	http.ResponseWriter
	status int
}

func (s *statusRecorder) WriteHeader(code int) {
	s.status = code
	s.ResponseWriter.WriteHeader(code)
}

// captureLog sends the default logger's records to a buffer until the test
// ends, and returns a reader of it.
func captureLog(t *testing.T) func() string {
	t.Helper()
	var mu sync.Mutex
	var buf bytes.Buffer
	prev, out, flags := slog.Default(), log.Writer(), log.Flags()
	slog.SetDefault(slog.New(slog.NewTextHandler(
		writerFunc(func(p []byte) (int, error) {
			mu.Lock()
			defer mu.Unlock()
			return buf.Write(p)
		}),
		nil,
	)))
	t.Cleanup(func() {
		slog.SetDefault(prev)
		// SetDefault also points the log package at the new handler, and
		// restoring the first default does not undo that.
		log.SetOutput(out)
		log.SetFlags(flags)
	})
	return func() string {
		mu.Lock()
		defer mu.Unlock()
		return buf.String()
	}
}

type writerFunc func([]byte) (int, error)

func (f writerFunc) Write(p []byte) (int, error) { return f(p) }
