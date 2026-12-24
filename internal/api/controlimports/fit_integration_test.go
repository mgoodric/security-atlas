//go:build integration

// #3319 — an import approval states how well the anchor fits, and the release
// an anchor was picked from stays current until the choice is written.

package controlimports_test

import (
	"context"
	"errors"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgconn"

	"github.com/mgoodric/security-atlas/internal/controlimport"
	"github.com/mgoodric/security-atlas/internal/dbtest"
)

func TestImportApprovalNeedsAStatedFit(t *testing.T) {
	admin := dbtest.NewMigratePool(t)
	app := dbtest.NewAppPool(t)
	cat := seedCatalog(t, admin)
	tenant := freshTenant(t, admin)
	env := decisionServer(t, app, tenant)
	b := stageClear(t, env.testEnv, cat.framework)
	clr01, clr02 := rowByOrgID(t, b, "CLR-01"), rowByOrgID(t, b, "CLR-02")
	part := rowByOrgID(t, b, "PART-01")

	for _, body := range []map[string]any{
		{"candidate_rank": 1},
		{"scf_id": cat.anchors["mfa"]},
		{"candidate_rank": 1, "anchor_fit": "none"},
		{"candidate_rank": 1, "anchor_fit": "partial"},
		{"candidate_rank": 1, "anchor_fit": "partial", "anchor_fit_note": "  "},
		{"candidate_rank": 1, "anchor_fit": "partial", "anchor_fit_note": strings.Repeat("x", 2001)},
		{"candidate_rank": 1, "anchor_fit": "exact", "anchor_fit_note": "dropped?"},
		{"not_mapped": true, "anchor_fit": "exact"},
	} {
		status, raw := doPost(t, env.testEnv, env.bearer, decisionPath(b.ID, clr01.ID, "approve"), body)
		if status != http.StatusBadRequest || !strings.Contains(string(raw), "anchor_fit") &&
			!strings.Contains(string(raw), "the note exceeds") {
			t.Errorf("approve %v = %d %s, want 400 about the fit", body, status, raw)
		}
	}

	// The bulk route refuses the whole request, with no row approved, when any
	// answer is incomplete, and when there is none.
	clearPath := "/v1/controls/imports/" + b.ID + "/approve-clear"
	good := controlimport.ClearAnswer{RowID: clr01.ID, SCFID: cat.anchors["mfa"], AnchorFit: "exact"}
	for _, body := range []map[string]any{
		{},
		{"answers": []controlimport.ClearAnswer{}},
		{"answers": []controlimport.ClearAnswer{good, {RowID: clr02.ID, SCFID: cat.anchors["review"]}}},
		{"answers": []controlimport.ClearAnswer{good, {RowID: clr02.ID, AnchorFit: "exact"}}},
		{"answers": []controlimport.ClearAnswer{good, good}},
	} {
		status, raw := doPost(t, env.testEnv, env.bearer, clearPath, body)
		if status != http.StatusBadRequest {
			t.Errorf("approve-clear %v = %d %s, want 400", body, status, raw)
		}
	}
	for id, s := range rowStatuses(t, admin, b.ID) {
		if s != "pending" {
			t.Errorf("%s status = %s after refused approvals, want pending", id, s)
		}
	}

	// A row that is not clear, and an anchor that is not the top candidate,
	// are skipped; the answered partial is recorded; the unanswered row waits.
	status, raw := doPost(t, env.testEnv, env.bearer, clearPath, map[string]any{"answers": []controlimport.ClearAnswer{
		{RowID: part.ID, SCFID: part.Candidates[0].SCFID, AnchorFit: "exact"},
		{RowID: clr01.ID, SCFID: cat.anchors["review"], AnchorFit: "exact"},
		{RowID: clr02.ID, SCFID: cat.anchors["review"], AnchorFit: "partial", AnchorFitNote: "no quarterly cadence"},
	}})
	if status != http.StatusOK {
		t.Fatalf("approve-clear = %d %s", status, raw)
	}
	res := decodeClear(t, raw)
	if res.ApprovedCount != 1 || len(res.Skipped) != 2 ||
		!strings.Contains(res.Skipped[0].Reason, "no longer clear") ||
		!strings.Contains(res.Skipped[1].Reason, "top candidate is now") {
		t.Fatalf("result = %+v", res)
	}
	got := rowStatuses(t, admin, b.ID)
	if got["CLR-01"] != "pending" || got["PART-01"] != "pending" || got["CLR-02"] != "approved" {
		t.Errorf("statuses = %v", got)
	}

	// The control and its bundle record what was said; exact is written out.
	status, raw = doPost(t, env.testEnv, env.bearer, decisionPath(b.ID, clr01.ID, "approve"),
		byRank1(clr01))
	if status != http.StatusOK {
		t.Fatalf("approve = %d %s", status, raw)
	}
	for bundle, want := range map[string][3]string{
		"clr-01": {"exact", "", "anchor_fit: exact"},
		"clr-02": {"partial", "no quarterly cadence", "anchor_fit: partial"},
	} {
		var fit, note, manifest string
		if err := admin.QueryRow(context.Background(), `
			SELECT anchor_fit, COALESCE(anchor_fit_note, ''), bundle_manifest_yaml
			FROM controls WHERE tenant_id = $1 AND bundle_id = $2`, tenant, bundle).Scan(&fit, &note, &manifest); err != nil {
			t.Fatalf("read %s: %v", bundle, err)
		}
		if fit != want[0] || note != want[1] || !strings.Contains(manifest, want[2]) {
			t.Errorf("%s = %q %q\n%s", bundle, fit, note, manifest)
		}
	}
}

// The release check locks the release row until the write. The audit log is
// the choice's last write, so holding it open shows the lock still held.
func TestSettleHoldsTheSCFReleaseUntilTheWrite(t *testing.T) {
	admin := dbtest.NewMigratePool(t)
	app := dbtest.NewAppPool(t)
	cat := seedCatalog(t, admin)
	env := decisionServer(t, app, freshTenant(t, admin))
	b := stageFixture(t, env.testEnv, cat.framework)
	id := approveNotMapped(t, env.testEnv, b, "ORG-AC-01")

	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	block, err := admin.Begin(ctx)
	if err != nil {
		t.Fatalf("begin: %v", err)
	}
	defer func() { _ = block.Rollback(context.Background()) }()
	if _, err := block.Exec(ctx, `LOCK TABLE control_anchor_choice_audit_log IN EXCLUSIVE MODE`); err != nil {
		t.Fatalf("lock audit log: %v", err)
	}

	done := make(chan int, 1)
	go func() {
		status, _ := doPost(t, env.testEnv, env.bearer, "/v1/controls/"+id+"/anchor", map[string]any{
			"scf_id": cat.anchors["mfa"], "scf_release": cat.scfRelease, "anchor_fit": "exact",
		})
		done <- status
	}()
	for waiting := false; !waiting; {
		if err := admin.QueryRow(ctx, `
			SELECT EXISTS (SELECT 1 FROM pg_locks
			WHERE relation = 'control_anchor_choice_audit_log'::regclass AND NOT granted)`).Scan(&waiting); err != nil {
			t.Fatalf("watch locks: %v", err)
		}
		time.Sleep(20 * time.Millisecond)
	}

	// What an import does to make a newer release current.
	_, err = admin.Exec(ctx, `
		SELECT 1 FROM framework_versions fv JOIN frameworks f ON f.id = fv.framework_id
		WHERE f.slug = 'scf' AND f.tenant_id IS NULL AND fv.version = $1
		FOR UPDATE OF fv NOWAIT`, cat.scfRelease)
	var pgErr *pgconn.PgError
	if !errors.As(err, &pgErr) || pgErr.Code != "55P03" {
		t.Errorf("locking the release during the write = %v, want lock_not_available", err)
	}

	if err := block.Rollback(ctx); err != nil {
		t.Fatalf("release audit log: %v", err)
	}
	if status := <-done; status != http.StatusOK {
		t.Errorf("map = %d, want 200", status)
	}
}

// Review round 1 on #3386: a rank that no longer names the code shown, row ids
// in other forms uuid.Parse takes, and an oversized body.
func TestImportApprovalRefusesWhatWasNotShown(t *testing.T) {
	admin := dbtest.NewMigratePool(t)
	app := dbtest.NewAppPool(t)
	cat := seedCatalog(t, admin)
	tenant := freshTenant(t, admin)
	env := decisionServer(t, app, tenant)
	b := stageClear(t, env.testEnv, cat.framework)
	clr01, clr02 := rowByOrgID(t, b, "CLR-01"), rowByOrgID(t, b, "CLR-02")

	body := byRank1(clr01)
	body["expected_scf_id"] = "NOPE-99"
	status, raw := doPost(t, env.testEnv, env.bearer, decisionPath(b.ID, clr01.ID, "approve"), body)
	if status != http.StatusConflict || !strings.Contains(string(raw), "not NOPE-99") {
		t.Fatalf("approve of a changed candidate = %d %s, want 409", status, raw)
	}

	clearPath := "/v1/controls/imports/" + b.ID + "/approve-clear"
	answer := func(rowID string, row controlimport.BatchControl) controlimport.ClearAnswer {
		return controlimport.ClearAnswer{RowID: rowID, SCFID: row.Candidates[0].SCFID, AnchorFit: "exact"}
	}
	status, raw = doPost(t, env.testEnv, env.bearer, clearPath, map[string]any{"answers": []controlimport.ClearAnswer{
		answer(clr01.ID, clr01), answer("urn:uuid:"+clr01.ID, clr01),
	}})
	if status != http.StatusBadRequest {
		t.Fatalf("one row answered twice in two forms = %d %s, want 400", status, raw)
	}
	status, raw = doPost(t, env.testEnv, env.bearer, clearPath, map[string]any{"answers": []controlimport.ClearAnswer{
		answer("urn:uuid:"+clr01.ID, clr01), answer(strings.ReplaceAll(clr02.ID, "-", ""), clr02),
	}})
	if status != http.StatusOK || decodeClear(t, raw).ApprovedCount != 2 {
		t.Fatalf("approve-clear with other uuid forms = %d %s, want 2 approved", status, raw)
	}

	status, raw = doPost(t, env.testEnv, env.bearer, clearPath,
		map[string]any{"answers": []controlimport.ClearAnswer{{AnchorFitNote: strings.Repeat("x", 16<<20)}}})
	if status != http.StatusRequestEntityTooLarge || !strings.Contains(string(raw), "fewer answers") {
		t.Fatalf("oversized body = %d %.200s, want 413", status, raw)
	}
	status, raw = doPost(t, env.testEnv, env.bearer, clearPath,
		map[string]any{"answers": make([]struct{}, controlimport.MaxClearAnswers+1)})
	if status != http.StatusBadRequest || !strings.Contains(string(raw), "at most 1000 answers") {
		t.Fatalf("1001 empty answers = %d %.200s, want 400", status, raw)
	}
	for _, verb := range []string{"approve", "reject"} {
		status, raw = doPost(t, env.testEnv, env.bearer, decisionPath(b.ID, clr01.ID, verb),
			map[string]any{"reason": strings.Repeat("x", 16<<10)})
		if status != http.StatusRequestEntityTooLarge || !strings.Contains(string(raw), "shorten the note or reason") {
			t.Fatalf("oversized %s = %d %.200s, want 413", verb, status, raw)
		}
	}
}
