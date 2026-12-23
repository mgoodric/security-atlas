package exception_test

import (
	"errors"
	"testing"

	"github.com/mgoodric/security-atlas/internal/approval"
	"github.com/mgoodric/security-atlas/internal/exception"
)

// #3210: only the refusal that Allow self-approval would lift is
// ErrSelfApprovalOff; both are still ErrSegregationOfDuties.
func TestCheckApprover_SelfApprovalOff(t *testing.T) {
	t.Parallel()
	me := approval.Approver{UserID: "user-1", CredentialID: "jwt:token-1"}
	cases := []struct {
		name      string
		requester string
		liftable  bool
	}{
		{"requester by person", "user-1", true},
		{"requester by session", "jwt:token-1", false},
	}
	for _, tc := range cases {
		_, err := exception.CheckApprover(tc.requester, me, false)
		if !errors.Is(err, exception.ErrSegregationOfDuties) {
			t.Fatalf("%s: err = %v, want ErrSegregationOfDuties", tc.name, err)
		}
		if got := errors.Is(err, exception.ErrSelfApprovalOff); got != tc.liftable {
			t.Errorf("%s: ErrSelfApprovalOff = %v, want %v", tc.name, got, tc.liftable)
		}
	}
}
