//go:build integration

package board_test

import (
	"errors"
	"testing"
	"time"

	"github.com/mgoodric/security-atlas/internal/board"
	"github.com/mgoodric/security-atlas/internal/dbtest"
)

// A section's approval covers the content that was approved: changing it
// afterwards asks for approval again and blocks publication.
func TestPackStore_ContentChangeNeedsNewApproval(t *testing.T) {
	admin := dbtest.NewMigratePool(t)
	app := dbtest.NewAppPool(t)
	ctx := ctxFor(t, freshTenant(t, admin))
	store := board.NewPackStore(app)
	pack, err := store.Insert(ctx, newSeededDraftPack("2026-06-30"), "narrative", time.Now().UTC())
	if err != nil {
		t.Fatalf("Insert: %v", err)
	}
	for _, key := range board.SectionKeys {
		if _, err := store.UpdateSection(ctx, pack.ID, approveEdit(pack, key)); err != nil {
			t.Fatalf("approve %s: %v", key, err)
		}
	}
	text := "Invented replacement text."
	got, err := store.UpdateSection(ctx, pack.ID, board.SectionEdit{SectionKey: board.SectionAsks, OverrideText: &text})
	if err != nil {
		t.Fatalf("edit: %v", err)
	}
	if got.Content.Sections[board.SectionAsks].Approved {
		t.Error("edited section still reads approved")
	}
	if _, err := store.Publish(ctx, pack.ID, "reviewer@example.com"); !errors.Is(err, board.ErrPackNotReady) {
		t.Errorf("Publish after edit err = %v, want ErrPackNotReady", err)
	}
}

// Repeating a section keeps its approval; a change to one operator input also
// withdraws the section derived from it; a generated pack's untouched
// sections keep theirs; each withdrawal is audited.
func TestPackStore_ApprovalFollowsContent(t *testing.T) {
	admin := dbtest.NewMigratePool(t)
	app := dbtest.NewAppPool(t)
	tenant := freshTenant(t, admin)
	ctx := ctxFor(t, tenant)
	seedFramework(t, admin, tenant, "approval-"+tenant[:8], "Invented Framework")
	store := board.NewPackStore(app)
	gen := board.NewPackGenerator(store, nil)
	pack, err := gen.Generate(ctx, "2026-06-30")
	if err != nil {
		t.Fatalf("Generate: %v", err)
	}
	edit := func(e board.SectionEdit) board.StoredPack {
		t.Helper()
		e.Actor = "user:invented"
		got, err := store.UpdateSection(ctx, pack.ID, e)
		if err != nil {
			t.Fatalf("UpdateSection(%s): %v", e.SectionKey, err)
		}
		return got
	}
	resets := func() (n int) {
		t.Helper()
		if err := admin.QueryRow(ctx, `SELECT count(*) FROM decision_audit_log
			WHERE tenant_id = $1 AND action = 'approval_reset' AND user_id = 'user:invented'`, tenant).Scan(&n); err != nil {
			t.Fatalf("count audit: %v", err)
		}
		return n
	}
	approveAll := func() (got board.StoredPack) {
		t.Helper()
		for key := range pack.Content.Sections {
			current, err := store.Get(ctx, pack.ID)
			if err != nil {
				t.Fatalf("Get: %v", err)
			}
			got = edit(approveEdit(current, key))
		}
		return got
	}
	unapproved := func(p board.StoredPack) map[string]bool {
		out := map[string]bool{}
		for key, s := range p.Content.Sections {
			if !s.Approved {
				out[key] = true
			}
		}
		return out
	}

	spend, text, yes := 1000, "Invented ask.", true
	edit(board.SectionEdit{SectionKey: board.SectionAsks, OverrideText: &text})
	edit(board.SectionEdit{SectionKey: board.SectionInvestment, Inputs: &board.SectionInputs{SpendUSD: &spend}})
	before := approveAll()

	same := edit(board.SectionEdit{SectionKey: board.SectionAsks, OverrideText: &text})
	edit(board.SectionEdit{SectionKey: board.SectionInvestment, Inputs: &board.SectionInputs{SpendUSD: &spend}})
	if len(unapproved(same)) != 0 || !same.UpdatedAt.Equal(before.UpdatedAt) || resets() != 0 {
		t.Fatalf("repeat save: unapproved=%v resets=%d", unapproved(same), resets())
	}

	other := "Another invented ask."
	got := edit(board.SectionEdit{SectionKey: board.SectionAsks, OverrideText: &other, Approved: &yes, ContentHash: board.SectionHash(before.Content.Sections[board.SectionAsks])})
	if u := unapproved(got); len(u) != 1 || !u[board.SectionAsks] || resets() != 1 {
		t.Fatalf("edit+approve: unapproved=%v resets=%d", u, resets())
	}

	approveAll()
	baseline := 41
	got = edit(board.SectionEdit{SectionKey: board.SectionCoverageTrend, Inputs: &board.SectionInputs{BaselineCoveragePct: &baseline}})
	if u := unapproved(got); len(u) != 2 || !u[board.SectionCoverageTrend] || !u[board.SectionInvestment] || resets() != 3 {
		t.Fatalf("baseline edit: unapproved=%v resets=%d", u, resets())
	}
}

func approveEdit(p board.StoredPack, key string) board.SectionEdit {
	yes := true
	return board.SectionEdit{SectionKey: key, Approved: &yes, ContentHash: board.SectionHash(p.Content.Sections[key])}
}
