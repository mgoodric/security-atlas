package controlstate

// #3263: GET /v1/controls/{id}/state carries evaluation_failure on a live read
// while the control is failing to evaluate, beside states even when there are
// none.

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"

	"github.com/mgoodric/security-atlas/internal/eval"
	"github.com/mgoodric/security-atlas/internal/tenancy"
)

type stubFailures struct{ failure *eval.Failure }

func (s stubFailures) EvaluationFailure(context.Context, uuid.UUID) (*eval.Failure, error) {
	return s.failure, nil
}

func TestState_EvaluationFailure(t *testing.T) {
	t.Parallel()
	at := time.Date(2026, 3, 1, 12, 0, 0, 0, time.UTC)
	failing := eval.NewFailure(eval.FailureTimeout, at, at.Add(-time.Hour))
	for _, c := range []struct {
		name    string
		failure *eval.Failure
		query   string
		want    bool
	}{
		{"live and failing", failing, "", true},
		{"as of a past instant", failing, "?as-of=2026-01-01T00:00:00Z", false},
		{"not failing", nil, "", false},
	} {
		h := newHandlerWithEvaluator(stubEvaluator{})
		h.failures = stubFailures{failure: c.failure}
		router := chi.NewRouter()
		router.Get("/v1/controls/{id}/state", h.State)
		ctx, err := tenancy.WithTenant(context.Background(), evalTenantID)
		if err != nil {
			t.Fatal(err)
		}
		req := httptest.NewRequest(http.MethodGet, "/v1/controls/"+uuid.NewString()+"/state"+c.query, nil).WithContext(ctx)
		rec := httptest.NewRecorder()
		router.ServeHTTP(rec, req)

		var body struct {
			Failure map[string]string `json:"evaluation_failure"`
		}
		if rec.Code != http.StatusOK || json.Unmarshal(rec.Body.Bytes(), &body) != nil {
			t.Fatalf("%s: status %d body %s", c.name, rec.Code, rec.Body)
		}
		if got := body.Failure != nil; got != c.want {
			t.Errorf("%s: evaluation_failure = %v; want present=%v", c.name, body.Failure, c.want)
			continue
		}
		if c.want && (body.Failure["reason"] != eval.FailureTimeout || body.Failure["message"] == "" ||
			body.Failure["failed_at"] != "2026-03-01T12:00:00Z" || body.Failure["failing_since"] != "2026-03-01T11:00:00Z") {
			t.Errorf("%s: evaluation_failure = %v", c.name, body.Failure)
		}
	}
}
