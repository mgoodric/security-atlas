package mcpwriteproposals

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/mgoodric/security-atlas/internal/risk"
)

// #3261: a confirm refused by the approval rule keeps code
// "approval_refused"; only the self-approval refusal adds
// reason "self_approval".
func TestWriteTransitionErr_ApprovalRefusalReason(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		err    error
		reason string
	}{
		{risk.ErrAcceptanceSelfApproval, "self_approval"},
		{risk.ErrAcceptanceApproverNotPerson, ""},
		{risk.ErrAcceptanceProposerNotPerson, ""},
	} {
		// The applier wraps the risk error.
		err := fmt.Errorf("apply: %w", tc.err)
		w := httptest.NewRecorder()
		(&Handler{}).writeTransitionErr(w, httptest.NewRequest(http.MethodPost, "/", nil), err)
		var body map[string]string
		if uerr := json.Unmarshal(w.Body.Bytes(), &body); uerr != nil {
			t.Fatalf("%v: body %q: %v", tc.err, w.Body, uerr)
		}
		reason, present := body["reason"]
		if w.Code != http.StatusForbidden || body["code"] != "approval_refused" ||
			body["error"] != err.Error() || reason != tc.reason || present != (tc.reason != "") {
			t.Errorf("%v: status %d body %v, want 403 approval_refused reason %q", tc.err, w.Code, body, tc.reason)
		}
	}
}
