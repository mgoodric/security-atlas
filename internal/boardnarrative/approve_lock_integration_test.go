//go:build integration

package boardnarrative_test

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/mgoodric/security-atlas/internal/approvalreset"
	"github.com/mgoodric/security-atlas/internal/boardnarrative"
	"github.com/mgoodric/security-atlas/internal/dbtest"
)

// whileRowHeld runs blocked while an uncommitted write holds the row, then
// commits the write.
func whileRowHeld(t *testing.T, admin *pgxpool.Pool, sql string, id uuid.UUID, blocked func() error) error {
	t.Helper()
	ctx := context.Background()
	tx, err := admin.Begin(ctx)
	if err != nil {
		t.Fatalf("begin: %v", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	if _, err := tx.Exec(ctx, sql, id); err != nil {
		t.Fatalf("write: %v", err)
	}
	done := make(chan error, 1)
	go func() { done <- blocked() }()
	for deadline := time.Now().Add(10 * time.Second); ; time.Sleep(10 * time.Millisecond) {
		var n int
		if err := admin.QueryRow(ctx, `SELECT count(*) FROM pg_stat_activity
			WHERE datname = current_database() AND wait_event_type = 'Lock'`).Scan(&n); err != nil {
			t.Fatalf("pg_stat_activity: %v", err)
		}
		if n > 0 {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("nothing blocked on the lock")
		}
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatalf("commit: %v", err)
	}
	return <-done
}

// A write that commits while an approval or a redraft is waiting on the row is
// seen by it.
func TestIntegration_ApprovalAndRedraftSeeConcurrentWrites(t *testing.T) {
	app := dbtest.NewAppPool(t)
	admin := dbtest.NewMigratePool(t)
	tenant := freshTenant(t, admin)
	ctx := tenantCtx(t, tenant)

	ctrlID, _ := seedControlWithEvidence(t, admin, tenant, "Access reviews")
	draft := validStubDraft(ctrlID)
	svc, store := newService(t, app, fixedRollup("2026-05-31", ctrlID), draft)
	params := boardnarrative.GenerateParams{PeriodEnd: "2026-05-31", AuthoredBy: "u1"}
	out, err := svc.Generate(ctx, params)
	if err != nil || out.Suppressed {
		t.Fatalf("generate: err=%v reason=%q", err, out.Reason)
	}
	recID := uuid.MustParse(out.RecordID)

	err = whileRowHeld(t, admin, `UPDATE board_narrative_sections SET citations = '[]' WHERE id = $1`, recID, func() error {
		_, err := svc.Approve(ctx, boardnarrative.ApproveParams{RecordID: recID, FinalText: draft, Approver: "alice", ContentHash: out.ContentHash})
		return err
	})
	if !errors.Is(err, approvalreset.ErrContentChanged) {
		t.Fatalf("approve during edit: %v", err)
	}

	err = whileRowHeld(t, admin, `UPDATE board_narrative_sections
		SET human_approved = TRUE, human_approver = 'key_other' WHERE id = $1`, recID, func() error {
		_, err := svc.Generate(ctx, params)
		return err
	})
	if err != nil {
		t.Fatalf("redraft during approval: %v", err)
	}
	var resets int
	if err := admin.QueryRow(ctx, `SELECT count(*) FROM decision_audit_log
		WHERE tenant_id = $1 AND action = 'approval_reset' AND resource_id = $2`, tenant, out.RecordID).Scan(&resets); err != nil || resets != 1 {
		t.Fatalf("audit rows=%d err=%v", resets, err)
	}
	if rec, err := store.GetSection(ctx, recID); err != nil || rec.HumanApproved {
		t.Fatalf("approved=%v err=%v", rec.HumanApproved, err)
	}
}
