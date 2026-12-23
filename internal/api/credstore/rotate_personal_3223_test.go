package credstore

import (
	"errors"
	"testing"
	"time"
)

// The gRPC rotate path goes through this store, not apikeystore (#3223).
func TestRotateRefusesPersonalKey(t *testing.T) {
	t.Parallel()
	s := New(time.Hour)
	cred, _, err := s.IssueOwner("t1", []string{"viewer"}, time.Hour)
	if err != nil {
		t.Fatalf("issue: %v", err)
	}
	s.byID[cred.ID].cred.Purpose = PurposeAPIAccess
	_, secret, _, err := s.Rotate(cred.ID)
	if !errors.Is(err, ErrPersonalKeyNotRotatable) || secret != "" {
		t.Errorf("Rotate err = %v; want ErrPersonalKeyNotRotatable and no secret", err)
	}
}
