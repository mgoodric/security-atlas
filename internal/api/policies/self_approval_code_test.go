package policies

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/mgoodric/security-atlas/internal/policy"
)

// #3210: the refusal body carries code "self_approval" only when the
// approver is the requester or an author of the draft.
func TestWriteTransitionErr_SelfApprovalCode(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		err  error
		code string
	}{
		{policy.ErrSelfApproval, "self_approval"},
		{policy.ErrEditorApproval, "self_approval"},
		{policy.ErrEditorNotPerson, ""},
		{policy.ErrApproverNotPerson, ""},
	} {
		w := httptest.NewRecorder()
		(&Handler{}).writeTransitionErr(w, httptest.NewRequest(http.MethodPatch, "/", nil), tc.err)
		var body map[string]string
		if err := json.Unmarshal(w.Body.Bytes(), &body); err != nil {
			t.Fatalf("%v: body %q: %v", tc.err, w.Body, err)
		}
		if w.Code != http.StatusForbidden || body["code"] != tc.code || body["error"] != tc.err.Error() {
			t.Errorf("%v: status %d body %v, want 403 code %q", tc.err, w.Code, body, tc.code)
		}
	}
}
