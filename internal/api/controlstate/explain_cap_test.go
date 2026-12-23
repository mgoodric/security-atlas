package controlstate

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"

	"github.com/mgoodric/security-atlas/internal/api/authctx"
	"github.com/mgoodric/security-atlas/internal/api/credstore"
	"github.com/mgoodric/security-atlas/internal/eval"
	"github.com/mgoodric/security-atlas/internal/tenancy"
)

type noStates struct{ controlEvaluator }

func (noStates) ControlState(context.Context, uuid.UUID, string, time.Time) ([]eval.State, error) {
	return nil, nil
}

type blockedExplainer struct {
	entered chan struct{}
	release chan struct{}
}

func (b blockedExplainer) Explain(context.Context, uuid.UUID, time.Time) (eval.Explanation, error) {
	b.entered <- struct{}{}
	<-b.release
	return eval.Explanation{}, nil
}

// #3227 review: each explanation holds a pooled connection, so one principal
// may only run a few at once.
func TestState_ExplanationIsCappedPerPrincipal(t *testing.T) {
	t.Parallel()

	const tenant = "11111111-1111-1111-1111-111111111111"
	b := blockedExplainer{entered: make(chan struct{}, 16), release: make(chan struct{})}
	h := &Handler{evaluator: noStates{}, explainer: b}

	get := func(principal, query string) *httptest.ResponseRecorder {
		ctx, err := tenancy.WithTenant(context.Background(), tenant)
		if err != nil {
			t.Error(err)
		}
		ctx = authctx.WithCredential(ctx, credstore.Credential{ID: principal, TenantID: tenant})
		route := chi.NewRouteContext()
		route.URLParams.Add("id", uuid.NewString())
		ctx = context.WithValue(ctx, chi.RouteCtxKey, route)
		w := httptest.NewRecorder()
		h.State(w, httptest.NewRequest(http.MethodGet, "/state"+query, nil).WithContext(ctx))
		return w
	}

	done := make(chan int, 16)
	start := func(principal string) {
		go func() { done <- get(principal, "?include=explanation").Code }()
		<-b.entered
	}
	for range maxExplainInFlight {
		start("key-a")
	}
	over := get("key-a", "?include=explanation")
	if over.Code != http.StatusTooManyRequests || over.Header().Get("Retry-After") == "" {
		t.Errorf("over the cap = %d (Retry-After %q); want 429", over.Code, over.Header().Get("Retry-After"))
	}
	if w := get("key-a", ""); w.Code != http.StatusOK {
		t.Errorf("plain state read while capped = %d", w.Code)
	}
	start("key-b")
	close(b.release)
	for range maxExplainInFlight + 1 {
		if code := <-done; code != http.StatusOK {
			t.Errorf("admitted call = %d", code)
		}
	}
	if w := get("key-a", "?include=explanation"); w.Code != http.StatusOK {
		t.Errorf("after release = %d", w.Code)
	}
}
