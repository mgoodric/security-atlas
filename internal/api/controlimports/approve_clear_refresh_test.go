package controlimports

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"

	"github.com/mgoodric/security-atlas/internal/api/authctx"
	"github.com/mgoodric/security-atlas/internal/api/credstore"
	"github.com/mgoodric/security-atlas/internal/controlimport"
	"github.com/mgoodric/security-atlas/internal/tenancy"
)

type clearDecisions struct {
	controlimport.DecisionStore
	approved int
	err      error
}

func (d clearDecisions) ApproveClear(context.Context, controlimport.ApproveClearInput) (controlimport.ApproveClearResult, error) {
	return controlimport.ApproveClearResult{ApprovedCount: d.approved}, d.err
}

type countingRefresher struct {
	calls   int
	bounded bool // every call had a deadline
	err     error
}

func (c *countingRefresher) Refresh(ctx context.Context) (int, error) {
	_, ok := ctx.Deadline()
	c.bounded = ok && (c.calls == 0 || c.bounded)
	c.calls++
	return 0, c.err
}

// #3360: approve-clear refreshes freshness once for the whole batch, and only
// when it created controls.
func TestApproveClearRefreshesFreshnessOnce(t *testing.T) {
	boom := errors.New("boom")
	for _, tc := range []struct {
		name       string
		approved   int
		err        error
		refreshErr error
		wantStatus int
		wantCalls  int
	}{
		{name: "several rows approved", approved: 3, wantStatus: http.StatusOK, wantCalls: 1},
		{name: "nothing approved", approved: 0, wantStatus: http.StatusOK, wantCalls: 0},
		{name: "refresh fails", approved: 1, refreshErr: boom, wantStatus: http.StatusOK, wantCalls: 1},
		{name: "run fails part-way", approved: 2, err: boom, wantStatus: http.StatusInternalServerError, wantCalls: 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			refresher := &countingRefresher{err: tc.refreshErr}
			h := New(nil).WithDecisions(clearDecisions{approved: tc.approved, err: tc.err}).WithFreshness(refresher)
			r := chi.NewRouter()
			h.RegisterRoutes(r)

			ctx, err := tenancy.WithTenant(context.Background(), uuid.NewString())
			if err != nil {
				t.Fatal(err)
			}
			ctx = authctx.WithCredential(ctx, credstore.Credential{ID: "key_1", UserID: uuid.NewString()})
			req := httptest.NewRequest(http.MethodPost,
				"/v1/controls/imports/"+uuid.NewString()+"/approve-clear", strings.NewReader("{}")).WithContext(ctx)
			w := httptest.NewRecorder()
			r.ServeHTTP(w, req)

			if w.Code != tc.wantStatus {
				t.Fatalf("status = %d, want %d; body=%s", w.Code, tc.wantStatus, w.Body)
			}
			if refresher.calls != tc.wantCalls {
				t.Errorf("refresh calls = %d, want %d", refresher.calls, tc.wantCalls)
			}
			if refresher.calls > 0 && !refresher.bounded {
				t.Error("refresh ran without a deadline")
			}
		})
	}
}
