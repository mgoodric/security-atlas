// Process refuses ProposalKeyPrefix; Check, which writes nothing, accepts
// it. Pool-free, like owned_kind_test.go.
package ingest

import (
	"context"
	"errors"
	"testing"

	"github.com/mgoodric/security-atlas/internal/api/credstore"
)

func TestReservedKey_ProcessRefuses(t *testing.T) {
	t.Parallel()
	rec := fixedFixture(t)
	rec.IdempotencyKey = ProposalKeyPrefix + "sample"
	cred := credstore.Credential{ID: "push-key", TenantID: "11111111-1111-1111-1111-111111111111"}

	_, decision, err := ownedKindFixture(t).Process(context.Background(), rec, cred)
	if !errors.Is(err, ErrReservedKey) || !errors.Is(err, ErrValidation) {
		t.Fatalf("err = %v, want ErrReservedKey wrapping ErrValidation", err)
	}
	if decision != DecisionRejectedValidation {
		t.Fatalf("decision = %s, want %s", decision, DecisionRejectedValidation)
	}
	var nilSvc *Service
	if err := nilSvc.RefuseReservedKey(context.Background(), rec, cred); !errors.Is(err, ErrReservedKey) {
		t.Fatalf("nil Service: err = %v, want ErrReservedKey", err)
	}
}

func TestReservedKey_CheckAccepts(t *testing.T) {
	t.Parallel()
	rec := fixedFixture(t)
	rec.IdempotencyKey = ProposalKeyPrefix + "sample"

	err := ownedKindFixture(t).Check(context.Background(), "11111111-1111-1111-1111-111111111111", rec)
	if errors.Is(err, ErrReservedKey) {
		t.Fatalf("Check refused a proposal key: %v", err)
	}
}
