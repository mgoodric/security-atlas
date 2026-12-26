//go:build integration

// #3444: the board pack carries the board narrative approved for its period.

package board_test

import (
	"context"
	"encoding/json"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"

	board "github.com/mgoodric/security-atlas/internal/board"
	"github.com/mgoodric/security-atlas/internal/boardnarrative"
	"github.com/mgoodric/security-atlas/internal/db/dbx"
	"github.com/mgoodric/security-atlas/internal/dbtest"
)

const narrativePeriod = "2026-03-31"

// narrativeFixture drives the narrative through its own store, as the
// narrative page does.
type narrativeFixture struct {
	t     *testing.T
	admin *pgxpool.Pool
	app   *pgxpool.Pool
}

func (f narrativeFixture) tenant() string {
	tenant := freshPackTenant(f.t, f.admin)
	if _, err := f.admin.Exec(context.Background(),
		`INSERT INTO tenants (id, name) VALUES ($1, $2)`, tenant, "pack-3444-"+tenant); err != nil {
		f.t.Fatalf("seed tenant: %v", err)
	}
	f.t.Cleanup(func() {
		ctx := context.Background()
		for _, stmt := range []string{
			`DELETE FROM board_narrative_sections WHERE tenant_id = $1`,
			`DELETE FROM tenants WHERE id = $1`,
		} {
			_, _ = f.admin.Exec(ctx, stmt, tenant)
		}
	})
	return tenant
}

func (f narrativeFixture) draft(tenant, period string, key boardnarrative.SectionKey, text string) (uuid.UUID, string) {
	f.t.Helper()
	id, hash, err := boardnarrative.NewStore(f.app, nil).PersistDraft(ctxFor(f.t, tenant), key, period, text,
		[]byte("[]"), boardnarrative.Provenance{
			AuthoredBy: "author", PromptVersion: "test", ModelName: "stub-model",
			ModelVersion: "1", ModelProvider: "stub",
		})
	if err != nil {
		f.t.Fatalf("persist narrative draft: %v", err)
	}
	return uuid.MustParse(id), hash
}

func (f narrativeFixture) approved(tenant, period string, key boardnarrative.SectionKey, text string) {
	f.t.Helper()
	id, hash := f.draft(tenant, period, key, text)
	_, err := boardnarrative.NewStore(f.app, nil).Approve(ctxFor(f.t, tenant),
		boardnarrative.ApproveParams{RecordID: id, FinalText: text, Approver: "approver", ContentHash: hash},
		func(context.Context, dbx.BoardNarrativeSection, boardnarrative.CitationResolver) error { return nil })
	if err != nil {
		f.t.Fatalf("approve narrative: %v", err)
	}
}

// exports reads what the pack shows: its content and its Markdown export. The PDF
// source is checked in internal/board.
func (f narrativeFixture) exports(env testEnv, tenant, packID string) (content, md string) {
	f.t.Helper()
	sp, err := board.NewPackStore(f.app).Get(ctxFor(f.t, tenant), uuid.MustParse(packID))
	if err != nil {
		f.t.Fatalf("get pack: %v", err)
	}
	raw, err := json.Marshal(sp.Content)
	if err != nil {
		f.t.Fatalf("marshal: %v", err)
	}
	_, mdBytes := doRaw(f.t, env, "/v1/board-packs/"+packID+".md")
	return string(raw), string(mdBytes)
}

func publishPack(t *testing.T, env testEnv, packID string) (int, map[string]any) {
	t.Helper()
	resp, body := doJSON(t, env, http.MethodPost, "/v1/board-packs/"+packID+"/publish",
		map[string]any{"published_by": "sec-lead"})
	return resp.StatusCode, body
}

func packBody(t *testing.T, env testEnv, packID string) map[string]any {
	t.Helper()
	resp, body := doJSON(t, env, http.MethodGet, "/v1/board-packs/"+packID, nil)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("get pack = %d (%v)", resp.StatusCode, body)
	}
	return body
}

func newNarrativeFixture(t *testing.T) narrativeFixture {
	return narrativeFixture{t: t, admin: dbtest.NewMigratePool(t), app: dbtest.NewAppPool(t)}
}

func TestPackNarrative_OnlyApprovedTextOfThisPeriodAndTenant(t *testing.T) {
	f := newNarrativeFixture(t)
	tenant, other := f.tenant(), f.tenant()
	f.approved(tenant, narrativePeriod, boardnarrative.SectionControlCoverage,
		"## Control coverage summary\n\n1. APPROVED-HERE <b>x</b>\n2. second line")
	f.draft(tenant, narrativePeriod, boardnarrative.SectionDriftActivity, "UNAPPROVED-DRAFT")
	f.approved(tenant, "2025-12-31", boardnarrative.SectionExceptionStatus, "OTHER-PERIOD")
	f.approved(other, narrativePeriod, boardnarrative.SectionExceptionStatus, "OTHER-TENANT")

	env := testServer(t, f.app, tenant)
	packID := generateDraftPack(t, env, narrativePeriod)
	content, md := f.exports(env, tenant, packID)

	for name, out := range map[string]string{"content": content, "markdown": md} {
		for _, absent := range []string{"UNAPPROVED-DRAFT", "OTHER-PERIOD", "OTHER-TENANT"} {
			if strings.Contains(out, absent) {
				t.Errorf("%s carries %s", name, absent)
			}
		}
		if !strings.Contains(out, "APPROVED-HERE") {
			t.Errorf("%s is missing the approved text: %s", name, out)
		}
	}
	const attribution = "AI-assisted draft (stub-model 1, stub), approved by a person."
	note := "Figures as of " + time.Now().UTC().Format("2006-01-02") +
		". They can differ from the pack's own."
	if !strings.Contains(md, "## Board narrative\n\n### Control coverage summary\n\n_"+attribution+
		"_\n\n_"+note+"_\n\n1. APPROVED-HERE <b>x</b>\n2. second line\n") {
		t.Errorf("markdown block:\n%s", md)
	}
}

func TestPackNarrative_PublishedPackNeverChanges(t *testing.T) {
	f := newNarrativeFixture(t)
	tenant := f.tenant()
	f.approved(tenant, narrativePeriod, boardnarrative.SectionControlCoverage, "FIRST-TEXT")
	env := testServer(t, f.app, tenant)
	packID := generateDraftPack(t, env, narrativePeriod)
	approveAllSections(t, env, packID)
	// Approved after generation: not in this pack, and not a reason to refuse it.
	f.approved(tenant, narrativePeriod, boardnarrative.SectionDriftActivity, "LATER-SECTION")
	if code, body := publishPack(t, env, packID); code != http.StatusOK {
		t.Fatalf("publish = %d (%v)", code, body)
	}
	content, md := f.exports(env, tenant, packID)

	f.draft(tenant, narrativePeriod, boardnarrative.SectionControlCoverage, "REGENERATED")
	f.approved(tenant, narrativePeriod, boardnarrative.SectionControlCoverage, "SECOND-TEXT")

	content2, md2 := f.exports(env, tenant, packID)
	if content2 != content || md2 != md {
		t.Fatalf("published pack changed:\n%s\n---\n%s", md, md2)
	}
	if !strings.Contains(md2, "FIRST-TEXT") || strings.Contains(md2, "LATER-SECTION") {
		t.Fatalf("published markdown:\n%s", md2)
	}
	if stale, ok := packBody(t, env, packID)["stale_narrative"]; ok {
		t.Fatalf("published pack reports stale_narrative = %v", stale)
	}
}

func TestPackNarrative_PublishRefusesAWithdrawnOrReplacedApproval(t *testing.T) {
	f := newNarrativeFixture(t)
	key := boardnarrative.SectionControlCoverage
	for name, change := range map[string]func(tenant string){
		"regenerated":             func(tenant string) { f.draft(tenant, narrativePeriod, key, "NEW-DRAFT") },
		"approved_different_text": func(tenant string) { f.approved(tenant, narrativePeriod, key, "NEW-TEXT") },
	} {
		tenant := f.tenant()
		f.approved(tenant, narrativePeriod, key, "HELD-TEXT")
		env := testServer(t, f.app, tenant)
		packID := generateDraftPack(t, env, narrativePeriod)
		approveAllSections(t, env, packID)
		if stale, ok := packBody(t, env, packID)["stale_narrative"]; ok {
			t.Fatalf("%s: fresh draft reports stale_narrative = %v", name, stale)
		}
		change(tenant)

		body := packBody(t, env, packID)
		stale, _ := body["stale_narrative"].([]any)
		if len(stale) != 1 || stale[0] != string(key) {
			t.Fatalf("%s: stale_narrative = %v", name, body["stale_narrative"])
		}
		// An edit keeps the held text and the warning.
		resp, edited := doJSON(t, env, http.MethodPut, "/v1/board-packs/"+packID+"/sections/asks",
			map[string]any{"override_text": "Budget."})
		if resp.StatusCode != http.StatusOK || edited["stale_narrative"] == nil {
			t.Fatalf("%s: edit = %d, stale_narrative = %v", name, resp.StatusCode, edited["stale_narrative"])
		}
		approveAllSections(t, env, packID)
		code, refused := publishPack(t, env, packID)
		msg, _ := refused["error"].(string)
		if code != http.StatusConflict || !strings.Contains(msg, "out of date: Control coverage summary") {
			t.Fatalf("%s: publish = %d (%v)", name, code, refused)
		}
		_, md := f.exports(env, tenant, packID)
		if !strings.Contains(md, "HELD-TEXT") || !strings.Contains(md, "Status: draft") {
			t.Fatalf("%s: draft markdown:\n%s", name, md)
		}
	}
}

// A regeneration in flight while publish runs must be waited for, not read
// past: publish takes a share lock on the approvals it freezes.
func TestPackNarrative_PublishWaitsForAConcurrentChange(t *testing.T) {
	f := newNarrativeFixture(t)
	tenant := f.tenant()
	f.approved(tenant, narrativePeriod, boardnarrative.SectionControlCoverage, "HELD-TEXT")
	env := testServer(t, f.app, tenant)
	packID := generateDraftPack(t, env, narrativePeriod)
	approveAllSections(t, env, packID)

	ctx := context.Background()
	tx, err := f.admin.Begin(ctx)
	if err != nil {
		t.Fatalf("begin: %v", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	if _, err := tx.Exec(ctx, `UPDATE board_narrative_sections
		SET human_approved = FALSE, human_approver = NULL WHERE tenant_id = $1`, tenant); err != nil {
		t.Fatalf("withdraw: %v", err)
	}
	done := make(chan error, 1)
	go func() {
		_, err := board.NewPackStore(f.app).Publish(ctxFor(t, tenant), uuid.MustParse(packID), "sec-lead")
		done <- err
	}()
	select {
	case err := <-done:
		t.Fatalf("publish did not wait for the change: err = %v", err)
	case <-time.After(2 * time.Second):
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatalf("commit: %v", err)
	}
	select {
	case err := <-done:
		if err == nil || !strings.Contains(err.Error(), "out of date") {
			t.Fatalf("publish err = %v, want the stale-narrative refusal", err)
		}
	case <-time.After(30 * time.Second):
		t.Fatal("publish never returned")
	}
}

func TestPackNarrative_RiskModuleOffLeavesOutRiskPosture(t *testing.T) {
	f := newNarrativeFixture(t)
	tenant := f.tenant()
	enableFeatureFlag(t, f.admin, tenant, "risk.enabled", "risk")
	if _, err := f.admin.Exec(context.Background(),
		`UPDATE feature_flags SET enabled = FALSE WHERE tenant_id = $1 AND flag_key = 'risk.enabled'`, tenant); err != nil {
		t.Fatalf("switch risk off: %v", err)
	}
	f.approved(tenant, narrativePeriod, boardnarrative.SectionRiskPosture, "RISK-TEXT")
	f.approved(tenant, narrativePeriod, boardnarrative.SectionControlCoverage, "COVERAGE-TEXT")
	env := testServer(t, f.app, tenant)
	_, md := f.exports(env, tenant, generateDraftPack(t, env, narrativePeriod))
	if strings.Contains(md, "RISK-TEXT") || !strings.Contains(md, "COVERAGE-TEXT") {
		t.Fatalf("markdown:\n%s", md)
	}
}

// Approved text cites ids; a pack prints the names they had when it was
// generated, and an id from another tenant is not named.
func TestPackNarrative_CitedIDsBecomeNamedSources(t *testing.T) {
	f := newNarrativeFixture(t)
	tenant, other := f.tenant(), f.tenant()
	control := seedControl(t, f.admin, tenant, "monthly")
	theirs := seedControl(t, f.admin, other, "monthly")
	seedEvidence(t, f.admin, tenant, control, time.Date(2026, 3, 1, 12, 0, 0, 0, time.UTC))
	var evidence string
	if err := f.admin.QueryRow(context.Background(),
		`SELECT id::text FROM evidence_records WHERE tenant_id = $1`, tenant).Scan(&evidence); err != nil {
		t.Fatalf("read evidence: %v", err)
	}
	// Evidence on no control is still named.
	loose := uuid.NewString()
	if _, err := f.admin.Exec(context.Background(), `
		INSERT INTO evidence_records (id, tenant_id, control_id, observed_at, provenance, result, hash, control_ref)
		VALUES ($1, $2, NULL, '2026-02-01T12:00:00Z', '{}', 'pass', 'h-3444', 'scf:IAC-06')`, loose, tenant); err != nil {
		t.Fatalf("seed evidence without a control: %v", err)
	}
	f.approved(tenant, narrativePeriod, boardnarrative.SectionControlCoverage,
		"## Control coverage summary\n\n1. Coverage is steady ("+control.String()+").\n"+
			"2. Freshness holds ["+evidence+"], as before ("+control.String()+").\n"+
			"3. Unknown ("+theirs.String()+").\n4. Loose ("+loose+").")
	env := testServer(t, f.app, tenant)
	packID := generateDraftPack(t, env, narrativePeriod)
	if _, err := f.admin.Exec(context.Background(),
		`UPDATE controls SET title = 'Renamed later' WHERE tenant_id = $1`, tenant); err != nil {
		t.Fatalf("rename: %v", err)
	}
	content, md := f.exports(env, tenant, packID)

	want := "1. Coverage is steady ([1]).\n2. Freshness holds [2], as before ([1]).\n3. Unknown ([3]).\n4. Loose ([4]).\n\n" +
		"Sources:\n\n- [1] slice 031 board test control\n" +
		"- [2] Evidence for slice 031 board test control, observed 2026-03-01\n" +
		"- [3] source no longer available\n" +
		"- [4] Evidence, observed 2026-02-01\n"
	if !strings.Contains(md, want) {
		t.Fatalf("markdown:\n%s", md)
	}
	for _, id := range []string{control.String(), evidence, theirs.String()} {
		if strings.Contains(md, id) || strings.Contains(content[strings.Index(content, `"narrative"`):], id) {
			t.Errorf("the pack carries the id %s", id)
		}
	}
	// Neither the rewrite nor the rename makes the held text out of date.
	if stale, ok := packBody(t, env, packID)["stale_narrative"]; ok {
		t.Fatalf("stale_narrative = %v", stale)
	}
}

func TestPackNarrative_PublishCopiesTheCurrentApprover(t *testing.T) {
	f := newNarrativeFixture(t)
	tenant := f.tenant()
	f.approved(tenant, narrativePeriod, boardnarrative.SectionControlCoverage, "SAME-TEXT")
	// The date shown is the generation's, not the approval's.
	if _, err := f.admin.Exec(context.Background(), `
		INSERT INTO ai_generations (tenant_id, surface, prompt_version, model_name, model_version,
			model_provider, system_prompt, raw_draft, surface_subject, created_at)
		VALUES ($1, 'board_narrative', 'test', 'stub-model', '1', 'stub', 'p', 'SAME-TEXT', $2, '2026-01-05T12:00:00Z')`,
		tenant, narrativePeriod+":"+string(boardnarrative.SectionControlCoverage)); err != nil {
		t.Fatalf("seed generation: %v", err)
	}
	env := testServer(t, f.app, tenant)
	packID := generateDraftPack(t, env, narrativePeriod)
	approveAllSections(t, env, packID)
	if _, err := f.admin.Exec(context.Background(),
		`UPDATE board_narrative_sections SET human_approver = 'second' WHERE tenant_id = $1`, tenant); err != nil {
		t.Fatalf("change approver: %v", err)
	}
	if code, body := publishPack(t, env, packID); code != http.StatusOK {
		t.Fatalf("publish = %d (%v)", code, body)
	}
	content, _ := f.exports(env, tenant, packID)
	if !strings.Contains(content, `"approver":"second"`) || !strings.Contains(content, `"prompt_version":"test"`) ||
		!strings.Contains(content, `"figures_as_of":"2026-01-05"`) {
		t.Fatalf("content: %s", content)
	}
}

// Approval checks edited text's numbers against that day's figures, so the
// date shown for it is the approval's, not the draft's.
func TestPackNarrative_EditedTextIsDatedByItsApproval(t *testing.T) {
	f := newNarrativeFixture(t)
	tenant := f.tenant()
	key := boardnarrative.SectionControlCoverage
	f.approved(tenant, narrativePeriod, key, "EDITED-TEXT")
	if _, err := f.admin.Exec(context.Background(), `UPDATE board_narrative_sections
		SET raw_draft = 'AS-DRAFTED', created_at = '2026-01-05T12:00:00Z', updated_at = '2026-02-09T12:00:00Z'
		WHERE tenant_id = $1`, tenant); err != nil {
		t.Fatalf("date the section: %v", err)
	}
	env := testServer(t, f.app, tenant)
	_, md := f.exports(env, tenant, generateDraftPack(t, env, narrativePeriod))
	if !strings.Contains(md, "_Figures as of 2026-02-09. They can differ from the pack's own._") {
		t.Fatalf("markdown:\n%s", md)
	}
}
