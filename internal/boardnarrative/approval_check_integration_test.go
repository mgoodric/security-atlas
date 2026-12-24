//go:build integration

package boardnarrative_test

import (
	"errors"
	"strings"
	"testing"

	"github.com/google/uuid"

	"github.com/mgoodric/security-atlas/internal/boardnarrative"
	"github.com/mgoodric/security-atlas/internal/dbtest"
)

// The text being approved passes the citation and numeric checks generation
// ran, and is not blank. The refusal names what does not resolve.
func TestIntegration_ApprovalChecksFinalText(t *testing.T) {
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
	unknown := uuid.NewString()

	for name, tc := range map[string]struct{ text, names string }{
		"blank":            {" \n", ""},
		"no citation":      {strings.Replace(draft, ctrlID, "", 1), ""},
		"unknown citation": {strings.Replace(draft, ctrlID, unknown, 1), unknown},
		"changed number":   {strings.Replace(draft, "84%", "97%", 1), "97"},
		"dropped item":     {strings.Replace(draft, "2. Evidence", "Evidence", 1), "numbered items"},
	} {
		_, err := svc.Approve(ctx, boardnarrative.ApproveParams{RecordID: recID, ContentHash: shownHash(t, store, ctx, recID), FinalText: tc.text, Approver: "alice"})
		var refused *boardnarrative.UnapprovableError
		if !errors.As(err, &refused) || !strings.Contains(refused.Error(), tc.names) {
			t.Errorf("%s: err = %v, want a refusal naming %q", name, err, tc.names)
		}
	}
	rec, err := store.GetSection(ctx, recID)
	if err != nil || rec.HumanApproved {
		t.Fatalf("refused text was approved: err=%v approved=%v", err, rec.HumanApproved)
	}

	reworded := strings.Replace(draft, "for the period", "this period", 1)
	if _, err := svc.Approve(ctx, boardnarrative.ApproveParams{RecordID: recID, ContentHash: shownHash(t, store, ctx, recID), FinalText: reworded, Approver: "alice"}); err != nil {
		t.Fatalf("approve reworded text: %v", err)
	}

	// Approving other text over that approval is audited.
	replaced := strings.Replace(draft, "for the period", "in this period", 1)
	if _, err := svc.Approve(ctx, boardnarrative.ApproveParams{RecordID: recID, ContentHash: shownHash(t, store, ctx, recID), FinalText: replaced, Approver: "bob"}); err != nil {
		t.Fatalf("approve replacement: %v", err)
	}

	// Drafting the section again clears the approval, with an audit row.
	if again, err := svc.Generate(ctx, boardnarrative.GenerateParams{PeriodEnd: "2026-05-31", AuthoredBy: "u1"}); err != nil || again.Suppressed {
		t.Fatalf("regenerate: err=%v reason=%q", err, again.Reason)
	}
	var resets int
	if err := admin.QueryRow(ctx, `SELECT count(*) FROM decision_audit_log
		WHERE tenant_id = $1 AND action = 'approval_reset' AND resource_id = $2`, tenant, out.RecordID).Scan(&resets); err != nil {
		t.Fatalf("count audit: %v", err)
	}
	if rec, err = store.GetSection(ctx, recID); err != nil || rec.HumanApproved || resets != 2 {
		t.Fatalf("after redraft: err=%v approved=%v resets=%d", err, rec.HumanApproved, resets)
	}
}
