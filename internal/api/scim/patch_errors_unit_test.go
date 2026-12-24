package scim

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"

	"github.com/mgoodric/security-atlas/internal/scim"
)

type failingPatch struct {
	provisioner
	err error
}

func (f failingPatch) Patch(context.Context, uuid.UUID, string, uuid.UUID, []scim.PatchOperation) (scim.DomainUser, error) {
	return scim.DomainUser{}, f.err
}

// A bad PatchOp is the caller's 400; any other failure is a 500 that does not
// repeat the error.
func TestPatchUser_ErrorStatus(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name string
		err  error
		want int
	}{
		{"bad value", fmt.Errorf("%w: `active` must be boolean", scim.ErrInvalidPatch), http.StatusBadRequest},
		{"store failure", errors.New("dial tcp db.internal:5432: refused"), http.StatusInternalServerError},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			r := chi.NewRouter()
			h := NewHandler(failingPatch{err: tc.err})
			r.Patch("/scim/v2/Users/{id}", h.PatchUser)
			req := httptest.NewRequest(http.MethodPatch, "/scim/v2/Users/"+uuid.NewString(),
				strings.NewReader(`{"Operations":[{"op":"replace","path":"active","value":false}]}`))
			req = req.WithContext(context.WithValue(req.Context(), ctxKey{},
				credentialContext{credentialID: uuid.New(), tenantID: uuid.NewString()}))
			rec := httptest.NewRecorder()
			r.ServeHTTP(rec, req)
			if rec.Code != tc.want {
				t.Errorf("status = %d %s, want %d", rec.Code, rec.Body, tc.want)
			}
			if strings.Contains(rec.Body.String(), "db.internal") {
				t.Errorf("internal error text in the response: %s", rec.Body)
			}
		})
	}
}
