package risks

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/mgoodric/security-atlas/internal/risk"
)

// #3243: the refusal body carries code "self_approval" only when the
// approver is the proposer.
func TestWriteTransitionErr_SelfApprovalCode(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		err  error
		code string
	}{
		{risk.ErrAcceptanceSelfApproval, "self_approval"},
		{risk.ErrAcceptanceApproverNotPerson, ""},
	} {
		w := httptest.NewRecorder()
		writeTransitionErr(w, httptest.NewRequest(http.MethodPatch, "/", nil), tc.err)
		var body map[string]string
		if err := json.Unmarshal(w.Body.Bytes(), &body); err != nil {
			t.Fatalf("%v: body %q: %v", tc.err, w.Body, err)
		}
		if w.Code != http.StatusForbidden || body["code"] != tc.code || body["error"] != tc.err.Error() {
			t.Errorf("%v: status %d body %v, want 403 code %q", tc.err, w.Code, body, tc.code)
		}
	}
}
