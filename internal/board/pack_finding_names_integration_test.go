//go:build integration

// #3510: the open findings of a board pack name their controls and scopes.

package board_test

import (
	"context"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/mgoodric/security-atlas/internal/board"
	"github.com/mgoodric/security-atlas/internal/boardnarrative"
	"github.com/mgoodric/security-atlas/internal/db/dbx"
	"github.com/mgoodric/security-atlas/internal/dbtest"
)

var anyUUID = regexp.MustCompile(`(?i)[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}`)

func findingTenant(t *testing.T, admin *pgxpool.Pool) string {
	t.Helper()
	tenant := freshTenant(t, admin)
	if _, err := admin.Exec(context.Background(),
		`INSERT INTO tenants (id, name) VALUES ($1, $2)`, tenant, "pack-3510-"+tenant); err != nil {
		t.Fatalf("seed tenant: %v", err)
	}
	// Cleanups run last-in first-out: what references scope cells goes first.
	t.Cleanup(func() {
		for _, stmt := range []string{
			`DELETE FROM board_narrative_sections WHERE tenant_id = $1`,
			`DELETE FROM control_evaluations WHERE tenant_id = $1`,
			`DELETE FROM scope_cells WHERE tenant_id = $1`,
			`DELETE FROM tenants WHERE id = $1`,
		} {
			if _, err := admin.Exec(context.Background(), stmt, tenant); err != nil {
				t.Logf("cleanup %s: %v", stmt, err)
			}
		}
	})
	return tenant
}

func namedControl(t *testing.T, admin *pgxpool.Pool, tenant, ownID, title string) uuid.UUID {
	t.Helper()
	id := seedControl(t, admin, tenant)
	if _, err := admin.Exec(context.Background(), `
		UPDATE controls SET title = $2,
		       external_refs = CASE WHEN $3 = '' THEN '[]'::jsonb
		           ELSE jsonb_build_array(jsonb_build_object('system', 'organisation', 'kind', 'reference', 'id', $3::text)) END
		WHERE id = $1`, id, title, ownID); err != nil {
		t.Fatalf("name control: %v", err)
	}
	return id
}

func scopeCell(t *testing.T, admin *pgxpool.Pool, tenant, label, dimensions string) uuid.UUID {
	t.Helper()
	id := uuid.New()
	if _, err := admin.Exec(context.Background(), `
		INSERT INTO scope_cells (id, tenant_id, label, dimensions, dimensions_hash)
		VALUES ($1, $2, $3, $4::jsonb, $5)`, id, tenant, label, dimensions, "h-3510-"+id.String()); err != nil {
		t.Fatalf("seed scope cell: %v", err)
	}
	return id
}

func failInCells(t *testing.T, admin *pgxpool.Pool, tenant string, control uuid.UUID, at time.Time, cells ...*uuid.UUID) {
	t.Helper()
	run := uuid.New()
	for _, cell := range cells {
		if _, err := admin.Exec(context.Background(), `
			INSERT INTO control_evaluations
			  (id, tenant_id, control_id, scope_cell_id, eval_run_id, evaluated_at,
			   result, freshness_status, evidence_count_in_window, trigger)
			VALUES ($1, $2, $3, $4, $5, $6, 'fail', 'stale', 0, 'manual')`,
			uuid.New(), tenant, control, cell, run, at); err != nil {
			t.Fatalf("seed failing evaluation: %v", err)
		}
	}
}

func TestPackOpenFindings_ExportsNameControlsAndScopesAndCarryNoUUID(t *testing.T) {
	admin, app := dbtest.NewMigratePool(t), dbtest.NewAppPool(t)
	tenant := findingTenant(t, admin)
	ctx := ctxFor(t, tenant)
	at := time.Date(2026, 6, 20, 8, 0, 0, 0, time.UTC)

	// Every generated section gets data, so the UUID search below covers it.
	seedPostureFramework(t, admin, tenant, postureFramework{
		name: "Invented Framework", reqs: 2, coveredNow: 1, coveredThen: 1, activate: true,
	})
	seedRisk(t, admin, tenant, "Invented risk", `{"score": 12}`, `{"likelihood": 3, "impact": 4}`, at, 5)
	owned := namedControl(t, admin, tenant, "ACME-21", "Access <review> & \"sign-off\"\nquarterly")
	plain := namedControl(t, admin, tenant, "", "Backup restore test")
	labelled := scopeCell(t, admin, tenant, "Prod <EU>\n& 'US'", `{"environment":"prod"}`)
	unlabelled := scopeCell(t, admin, tenant, "", `{"geo":"us","environment":"staging"}`)
	failInCells(t, admin, tenant, owned, at, &labelled, &unlabelled)
	failInCells(t, admin, tenant, plain, at, nil)

	// An approved narrative section cites a control by id.
	narratives := boardnarrative.NewStore(app, nil)
	text := "Backups failed [" + plain.String() + "]."
	record, hash, err := narratives.PersistDraft(ctx, boardnarrative.SectionControlCoverage, "2026-06-30", text,
		[]byte("[]"), boardnarrative.Provenance{
			AuthoredBy: "author", PromptVersion: "test", ModelName: "stub-model",
			ModelVersion: "1", ModelProvider: "stub",
		})
	if err != nil {
		t.Fatalf("persist narrative: %v", err)
	}
	if _, err := narratives.Approve(ctx,
		boardnarrative.ApproveParams{RecordID: uuid.MustParse(record), FinalText: text, Approver: "approver", ContentHash: hash},
		func(context.Context, dbx.BoardNarrativeSection, boardnarrative.CitationResolver) error { return nil },
	); err != nil {
		t.Fatalf("approve narrative: %v", err)
	}

	store := board.NewPackStore(app)
	generated, err := board.NewPackGenerator(store,
		fixedVendorBurndown{out: board.VendorBurndownReadout{Total: 4, OnTime: 3, PastDue: 1}},
	).Generate(ctx, "2026-06-30")
	if err != nil {
		t.Fatalf("Generate: %v", err)
	}

	// Renaming afterwards changes nothing in the pack.
	if _, err := admin.Exec(context.Background(), `UPDATE controls SET title = 'RENAMED' WHERE tenant_id = $1`, tenant); err != nil {
		t.Fatalf("rename controls: %v", err)
	}
	if _, err := admin.Exec(context.Background(), `UPDATE scope_cells SET label = 'RENAMED' WHERE tenant_id = $1`, tenant); err != nil {
		t.Fatalf("rename cells: %v", err)
	}
	sp, err := store.Get(ctx, generated.ID)
	if err != nil {
		t.Fatalf("Get: %v", err)
	}

	md, pdf := sp.NarrativeMd, board.BuildPackHTML(sp)
	for name, c := range map[string]struct {
		out  string
		want []string
	}{
		"markdown": {md, []string{
			"- ACME-21 Access <review> & \"sign-off\" quarterly, Prod <EU> & 'US' (evaluated 2026-06-20T08:00:00Z, stale)\n",
			"- ACME-21 Access <review> & \"sign-off\" quarterly, environment=staging / geo=us (evaluated",
			"- Backup restore test, Whole organization (evaluated",
			"- [1] Backup restore test",
			"Invented Framework 2026 at 50% coverage",
			"Control coverage averages 50%",
			"3 of 4 high-criticality vendors (75%)",
		}},
		"pdf": {pdf, []string{
			"<td>ACME-21 Access &lt;review&gt; &amp; &#34;sign-off&#34; quarterly</td><td>Prod &lt;EU&gt; &amp; &#39;US&#39;</td>",
			"<td>environment=staging / geo=us</td>",
			"<td>Backup restore test</td><td>Whole organization</td>",
			`<div class="label">Invented Framework 2026</div><div class="pct">50%</div>`,
			"Coverage 50% · baseline 50%",
			`<div class="pct">3</div><div class="muted">75% of total</div>`,
		}},
	} {
		for _, want := range c.want {
			if !strings.Contains(c.out, want) {
				t.Errorf("%s is missing %q:\n%s", name, want, c.out)
			}
		}
		if got := anyUUID.FindAllString(c.out, -1); got != nil {
			t.Errorf("%s prints raw ids %v", name, got)
		}
		if strings.Contains(c.out, "RENAMED") {
			t.Errorf("%s took a later name", name)
		}
	}
}

func TestPackOpenFindings_NamesResolveOnlyInTheTenant(t *testing.T) {
	admin, app := dbtest.NewMigratePool(t), dbtest.NewAppPool(t)
	tenant, other := findingTenant(t, admin), findingTenant(t, admin)
	theirControl := namedControl(t, admin, other, "", "OTHER-TENANT control")
	theirCell := scopeCell(t, admin, other, "OTHER-TENANT cell", `{}`)
	blankControl := namedControl(t, admin, tenant, "", " ")
	blankCell := scopeCell(t, admin, tenant, "", `{}`)

	spacesCell := scopeCell(t, admin, tenant, "   ", `{"geo":"us"}`)

	findings := []board.Finding{
		{ControlID: theirControl.String(), ScopeCellID: theirCell.String()},
		{ControlID: uuid.NewString(), ScopeCellID: uuid.NewString()},
		{ControlID: blankControl.String(), ScopeCellID: blankCell.String()},
		{ControlID: blankControl.String(), ScopeCellID: spacesCell.String()},
	}
	if err := board.NameFindings(ctxFor(t, tenant), board.NewPackStore(app), findings); err != nil {
		t.Fatalf("NameFindings: %v", err)
	}
	const gone = "source no longer available"
	for i, want := range [][2]string{
		{gone, gone}, {gone, gone}, {"Untitled control", "Unnamed scope cell"},
		{"Untitled control", "geo=us"},
	} {
		if got := [2]string{findings[i].ControlName, findings[i].ScopeName}; got != want {
			t.Errorf("finding %d = %q, want %q", i, got, want)
		}
	}
}
