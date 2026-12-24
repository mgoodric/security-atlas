package boardnarrative

import (
	"context"
	"net/http"
	"testing"

	"github.com/google/uuid"

	"github.com/mgoodric/security-atlas/internal/api/credstore"
	"github.com/mgoodric/security-atlas/internal/approvalreset"
	"github.com/mgoodric/security-atlas/internal/boardnarrative"
	"github.com/mgoodric/security-atlas/internal/db/dbx"
)

// refusingStore answers Approve with err; its other methods are not reached.
type refusingStore struct {
	boardnarrative.DraftStore
	err error
}

func (refusingStore) GetSection(context.Context, uuid.UUID) (dbx.BoardNarrativeSection, error) {
	return dbx.BoardNarrativeSection{RawDraft: "Invented."}, nil
}

func (s refusingStore) Approve(context.Context, boardnarrative.ApproveParams, boardnarrative.ApprovalCheck) (boardnarrative.ApprovedSection, error) {
	return boardnarrative.ApprovedSection{}, s.err
}

func TestApprove_RefusalStatuses(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		err  error
		want int
	}{
		{approvalreset.ErrContentChanged, http.StatusConflict},
		{&boardnarrative.UnapprovableError{Problems: []string{"it is blank"}}, http.StatusUnprocessableEntity},
		{boardnarrative.ErrRecordNotFound, http.StatusNotFound},
	} {
		h := New(boardnarrative.NewService(nil, nil, nil, nil, refusingStore{err: tc.err}))
		body := `{"record_id":"` + uuid.NewString() + `","final_text":"Invented."}`
		w := run(h.Approve, reqWith(t, "POST", "/x", body, testTenant, approverCred()))
		if w.Code != tc.want {
			t.Errorf("%v: got %d, want %d (%s)", tc.err, w.Code, tc.want, w.Body.String())
		}
	}
}

type capturingStore struct {
	refusingStore
	approver string
}

func (s *capturingStore) Approve(_ context.Context, p boardnarrative.ApproveParams, _ boardnarrative.ApprovalCheck) (boardnarrative.ApprovedSection, error) {
	s.approver = p.Approver
	return boardnarrative.ApprovedSection{}, nil
}

// A web session's credential id is per token; the approval records the person.
func TestApprove_RecordsThePrincipal(t *testing.T) {
	t.Parallel()
	user := uuid.NewString()
	cred := &credstore.Credential{ID: "jwt:" + uuid.NewString(), UserID: "user:" + user, TenantID: testTenant, IsAdmin: true}
	store := &capturingStore{}
	h := New(boardnarrative.NewService(nil, nil, nil, nil, store))
	body := `{"record_id":"` + uuid.NewString() + `","final_text":"Invented."}`
	w := run(h.Approve, reqWith(t, "POST", "/x", body, testTenant, cred))
	if w.Code != http.StatusOK || store.approver != user {
		t.Fatalf("code=%d approver=%q, want %q", w.Code, store.approver, user)
	}
}
