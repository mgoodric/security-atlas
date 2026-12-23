package httperr

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestClientGone(t *testing.T) {
	t.Parallel()
	live := context.Background()
	cancelled, cancel := context.WithCancel(live)
	cancel()
	expired, stop := context.WithTimeout(live, 0)
	defer stop()

	wrapped := fmt.Errorf("get pack: %w", context.Canceled)
	for name, tc := range map[string]struct {
		ctx  context.Context
		err  error
		want bool
	}{
		"client left":                   {cancelled, context.Canceled, true},
		"client left, wrapped":          {cancelled, wrapped, true},
		"cancel from elsewhere":         {live, context.Canceled, false},
		"client left, another failure":  {cancelled, errors.New("boom"), false},
		"request deadline, not a leave": {expired, context.Canceled, false},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			w := httptest.NewRecorder()
			r := httptest.NewRequestWithContext(tc.ctx, http.MethodGet, "/", nil)
			if got := ClientGone(w, r, tc.err); got != tc.want {
				t.Fatalf("ClientGone = %v, want %v", got, tc.want)
			}
			wantCode := http.StatusOK // the recorder's default: nothing written
			if tc.want {
				wantCode = StatusClientClosedRequest
			}
			if w.Code != wantCode || w.Body.Len() != 0 {
				t.Errorf("answered %d %q, want %d and no body", w.Code, w.Body.String(), wantCode)
			}
		})
	}
}
