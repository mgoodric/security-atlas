//go:build integration

package boardnarrative_test

import (
	"errors"
	"strings"
	"testing"

	"github.com/google/uuid"

	"github.com/mgoodric/security-atlas/internal/approvalreset"
	"github.com/mgoodric/security-atlas/internal/boardnarrative"
	"github.com/mgoodric/security-atlas/internal/dbtest"
)

// Load, edit, approve: an approval for text that has since changed, or that
// names none, is refused.
func TestIntegration_ApprovalRefusesContentNotShown(t *testing.T) {
	app := dbtest.NewAppPool(t)
	admin := dbtest.NewMigratePool(t)
	tenant := freshTenant(t, admin)
	ctx := tenantCtx(t, tenant)

	ctrlID, _ := seedControlWithEvidence(t, admin, tenant, "Access reviews")
	draft := validStubDraft(ctrlID)
	svc, store := newService(t, app, fixedRollup("2026-05-31", ctrlID), draft)
	out, err := svc.Generate(ctx, boardnarrative.GenerateParams{PeriodEnd: "2026-05-31", AuthoredBy: "u1"})
	if err != nil || out.Suppressed {
		t.Fatalf("generate: err=%v reason=%q", err, out.Reason)
	}
	recID := uuid.MustParse(out.RecordID)
	loaded := out.ContentHash
	if loaded != shownHash(t, store, ctx, recID) {
		t.Fatal("generate's hash does not match the stored row")
	}

	other := strings.Replace(draft, "for the period", "this period", 1)
	approve := func(text, hash string) (boardnarrative.ApprovedSection, error) {
		return svc.Approve(ctx, boardnarrative.ApproveParams{RecordID: recID, FinalText: text, Approver: "alice", ContentHash: hash})
	}
	if _, err := approve(draft, ""); !errors.Is(err, approvalreset.ErrContentChanged) {
		t.Errorf("no hash: %v", err)
	}
	first, err := approve(other, loaded)
	if err != nil {
		t.Fatalf("approve: %v", err)
	}
	// The second page still holds what it loaded before the first approval.
	if _, err := approve(draft, loaded); !errors.Is(err, approvalreset.ErrContentChanged) {
		t.Errorf("stale: %v", err)
	}
	if _, err := approve(other, first.ContentHash); err != nil {
		t.Errorf("approve with the returned hash: %v", err)
	}
}
