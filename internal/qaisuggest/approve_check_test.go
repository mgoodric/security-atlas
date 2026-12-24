package qaisuggest

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/google/uuid"
)

func TestApprove_ChecksFinalText(t *testing.T) {
	t.Parallel()
	cited, unknown := uuid.New(), uuid.New()
	res := fakeResolver{owned: map[uuid.UUID]CandidateKind{cited: KindPolicy}}
	stored := []byte(`[{"kind":"policy","id":"` + cited.String() + `"}]`)
	cases := map[string]struct {
		narrative string
		citations []byte
		names     string // "" means approvable
		refused   bool
	}{
		"blank":            {" \n", stored, "empty", true},
		"no citation":      {"Yes.", []byte(`[]`), "no citation", true},
		"unknown in text":  {"Yes (" + unknown.String() + ").", stored, unknown.String(), true},
		"deleted citation": {"Yes.", []byte(`[{"kind":"policy","id":"` + unknown.String() + `"}]`), unknown.String(), true},
		"stored citation":  {"Yes.", stored, "", false},
		"cited in text":    {"Yes (" + cited.String() + ").", []byte(`[]`), "", false},
		"editor citation":  {"Yes.", []byte(`[{"type":"evidence","id":"11111111-1111-4111-8111-111111111111"}]`), "", false},
		"unknown editor":   {"Yes.", []byte(`[{"type":"controls","id":"` + unknown.String() + `"}]`), unknown.String(), true},
	}
	for name, tc := range cases {
		st := &fakeStore{citations: tc.citations}
		svc := newSvc(t, fakeRetriever{}, "x", res, st)
		_, err := svc.Approve(context.Background(), ApproveParams{AnswerID: uuid.New(), Narrative: tc.narrative, Approver: "key_grc"})
		var refused *UnapprovableError
		if errors.As(err, &refused) != tc.refused || (tc.refused && !strings.Contains(err.Error(), tc.names)) {
			t.Errorf("%s: err = %v", name, err)
		}
		if tc.refused && st.approveCalls != 0 {
			t.Errorf("%s: refused text reached the store", name)
		}
	}
}
