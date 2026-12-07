package controls

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"

	"github.com/mgoodric/security-atlas/internal/api/authctx"
	"github.com/mgoodric/security-atlas/internal/api/credstore"
	"github.com/mgoodric/security-atlas/internal/control"
)

type fakeCarry struct {
	res    control.CarryForwardResult
	err    error
	called bool
	dryRun bool
	actor  string
	owner  uuid.UUID
}

func (f *fakeCarry) CarryForward(_ context.Context, id uuid.UUID, actor string, ownerActor uuid.UUID, dryRun bool) (control.CarryForwardResult, error) {
	f.called, f.dryRun, f.actor, f.owner = true, dryRun, actor, ownerActor
	f.res.OldControlID = id
	return f.res, f.err
}

func serveCarry(f *fakeCarry, cred *credstore.Credential, id, query string) *httptest.ResponseRecorder {
	r := chi.NewRouter()
	r.Post("/v1/controls/{id}/carry-forward", NewCarryForwardHandler(f).Carry)
	req := httptest.NewRequest(http.MethodPost, "/v1/controls/"+id+"/carry-forward"+query, nil)
	if cred != nil {
		req = req.WithContext(authctx.WithCredential(req.Context(), *cred))
	}
	rr := httptest.NewRecorder()
	r.ServeHTTP(rr, req)
	return rr
}

// The route resolves to write-on-controls at the authz middleware, which also
// admits grc_engineer and control_owner, so the handler is the admin gate.
func TestCarryForward_TenantAdminOnly(t *testing.T) {
	t.Parallel()
	const tenant = "00000000-0000-0000-0000-000000003161"
	const user = "11111111-1111-1111-1111-111111113161"
	id := uuid.NewString()
	for _, c := range []struct {
		name string
		cred *credstore.Credential
		want int
	}{
		{"no credential", nil, http.StatusUnauthorized},
		{"live tenant admin", &credstore.Credential{ID: "jwt:a", TenantID: tenant, UserID: user, TenantRoles: []string{"admin"}}, http.StatusOK},
		{"admin flag", &credstore.Credential{ID: "key_a", TenantID: tenant, IsAdmin: true}, http.StatusOK},
		{"live grc_engineer", &credstore.Credential{ID: "jwt:g", TenantID: tenant, UserID: user, TenantRoles: []string{"grc_engineer"}}, http.StatusForbidden},
		{"live control_owner", &credstore.Credential{ID: "jwt:o", TenantID: tenant, UserID: user, TenantRoles: []string{"control_owner"}}, http.StatusForbidden},
		{"jwt role claim only", &credstore.Credential{ID: "jwt:c", TenantID: tenant, UserID: user, OwnerRoles: []string{"admin"}}, http.StatusForbidden},
	} {
		f := &fakeCarry{}
		rr := serveCarry(f, c.cred, id, "")
		if rr.Code != c.want {
			t.Errorf("%s: status %d, want %d (%s)", c.name, rr.Code, c.want, rr.Body.String())
		}
		if c.want != http.StatusOK && f.called {
			t.Errorf("%s: the store was called for a refused caller", c.name)
		}
	}
}

// #3179: the store gets the principal the other ledgers record (the bare
// users(id) for a person, even behind a "user:" prefix) and, for the owner
// ledger, the users(id) itself; a machine credential gets uuid.Nil.
func TestCarryForward_ActorFormat(t *testing.T) {
	t.Parallel()
	const tenant = "00000000-0000-0000-0000-000000003179"
	const user = "11111111-1111-1111-1111-111111113179"
	id := uuid.NewString()
	for _, c := range []struct {
		name      string
		cred      credstore.Credential
		wantActor string
		wantOwner uuid.UUID
	}{
		{"bare user id", credstore.Credential{ID: "jwt:a", TenantID: tenant, UserID: user, TenantRoles: []string{"admin"}}, user, uuid.MustParse(user)},
		{"user: prefixed", credstore.Credential{ID: "jwt:b", TenantID: tenant, UserID: "user:" + user, TenantRoles: []string{"admin"}}, user, uuid.MustParse(user)},
		{"machine key", credstore.Credential{ID: "key_m", TenantID: tenant, IsAdmin: true}, "key_m", uuid.Nil},
	} {
		f := &fakeCarry{}
		cred := c.cred
		if rr := serveCarry(f, &cred, id, ""); rr.Code != http.StatusOK {
			t.Fatalf("%s: status %d (%s)", c.name, rr.Code, rr.Body.String())
		}
		if f.actor != c.wantActor || f.owner != c.wantOwner {
			t.Errorf("%s: store got actor %q owner %s, want %q and %s", c.name, f.actor, f.owner, c.wantActor, c.wantOwner)
		}
	}
}

func TestCarryForward_StatusMappingAndDryRun(t *testing.T) {
	t.Parallel()
	admin := &credstore.Credential{ID: "key_a", TenantID: "00000000-0000-0000-0000-000000003161", IsAdmin: true}
	id := uuid.NewString()
	for _, c := range []struct {
		name  string
		err   error
		id    string
		query string
		want  int
	}{
		{"no successor is 409", control.ErrNoSuccessor, id, "", http.StatusConflict},
		{"unknown control is 404", control.ErrControlNotFound, id, "", http.StatusNotFound},
		{"owner carried by a non-user is 403", control.ErrActorNotUser, id, "", http.StatusForbidden},
		{"store failure is 500", errors.New("boom"), id, "", http.StatusInternalServerError},
		{"bad id is 400", nil, "not-a-uuid", "", http.StatusBadRequest},
		{"bad dry_run is 400", nil, id, "?dry_run=maybe", http.StatusBadRequest},
	} {
		f := &fakeCarry{err: c.err}
		rr := serveCarry(f, admin, c.id, c.query)
		if rr.Code != c.want {
			t.Errorf("%s: status %d, want %d (%s)", c.name, rr.Code, c.want, rr.Body.String())
		}
	}

	f := &fakeCarry{res: control.CarryForwardResult{Tables: []control.CarryForwardTable{{Table: "risk_control_links", Moved: 2}}}}
	rr := serveCarry(f, admin, id, "?dry_run=true")
	if rr.Code != http.StatusOK || !f.dryRun {
		t.Fatalf("dry_run=true: status %d, dryRun %v", rr.Code, f.dryRun)
	}
	var got control.CarryForwardResult
	if err := json.Unmarshal(rr.Body.Bytes(), &got); err != nil || len(got.Tables) != 1 || got.Tables[0].Moved != 2 {
		t.Fatalf("body: %v %s", err, rr.Body.String())
	}
	if f.actor != "key_a" {
		t.Errorf("actor = %q, want the credential id when it has no user", f.actor)
	}
}
