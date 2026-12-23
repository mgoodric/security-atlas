// Package pdfrendertest holds the check the PDF export handlers share: a
// client that gives up stops the render (#3281). It needs no Chrome. Not for
// production use.
package pdfrendertest

import (
	"context"
	"errors"
	"net"
	"net/http"
	"testing"
	"time"

	"github.com/mgoodric/security-atlas/internal/pdfrender"
)

// wait bounds each step, far below the render deadline, so only the
// cancellation can end the render in time.
const wait = 30 * time.Second

// AssertCancelStopsRender sends req, cancels it while the render is in
// progress, and fails t unless the render drops its browser and gives its slot
// back. The browser is a CHROME_DEBUG_URL that reads and never answers.
//
// It sets CHROME_DEBUG_URL and the default limiter, which are process-wide:
// do not call it from a parallel test.
func AssertCancelStopsRender(t *testing.T, req *http.Request) {
	t.Helper()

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
	// Closing the browser ends a render that ignored the cancellation, so the
	// server under test can still shut down.
	t.Cleanup(func() { close(stop); _ = l.Close() })
	t.Setenv("CHROME_DEBUG_URL", "ws://"+l.Addr().String()+"/devtools/browser/hung")

	lim := pdfrender.New(1, 10*wait, wait)
	t.Cleanup(pdfrender.SetDefaultForTest(lim))

	ctx, cancel := context.WithCancel(req.Context())
	defer cancel()
	done := make(chan error, 1)
	go func() {
		resp, err := http.DefaultClient.Do(req.WithContext(ctx))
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
}
