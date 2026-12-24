//go:build integration

// Issues #3254, #3373: every replacement of a control reports the owner, risk
// and exception links carry-forward would still move, across all superseded
// versions of the bundle.

package control_test

import (
	"context"
	"testing"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/mgoodric/security-atlas/internal/control"
	"github.com/mgoodric/security-atlas/internal/db/dbx"
	"github.com/mgoodric/security-atlas/internal/dbtest"
	"github.com/mgoodric/security-atlas/internal/tenancy"
)

func TestUploadReportsLinksLeftBehind(t *testing.T) {
	admin := dbtest.NewMigratePool(t)
	app := dbtest.NewAppPool(t)
	seeded, code := seedSCFAnchor(t, admin, "IAC-3254", "IAC")
	code += "@" + releaseOfAnchor(t, admin, seeded)
	tenant := dbtest.SeedTenant(t, admin,
		"incident_controls", "incidents",
		"decision_controls", "decisions", "action_plan_controls", "action_plans",
		"change_controls", "changes", "personnel_security_checklists",
		"control_manifest_revisions", "risk_control_links", "risks", "exceptions",
		"control_owner_assignments", "evidence_records", "controls",
	)
	store := control.NewStore(app)
	ctx := dbtest.WithTenantCtx(t, tenant)

	upload := func(title string) control.UploadResult {
		t.Helper()
		b, err := control.FinalizeBundleForHTTP(manifestWith("left-behind", code, title, "Left behind."))
		if err != nil {
			t.Fatalf("parse: %v", err)
		}
		res, err := store.Upload(ctx, b, "key_admin")
		if err != nil {
			t.Fatalf("upload: %v", err)
		}
		return res
	}

	v1 := upload("Access review v1")
	if v1.LinksLeftBehind != nil {
		t.Fatalf("initial upload left %+v", v1.LinksLeftBehind)
	}
	cfSeedAll(t, admin, tenant, v1.ControlID)

	v2 := upload("Access review v2")
	got := totals(*v2.LinksLeftBehind)
	if got.Owners == 0 || got.Risks == 0 || got.Exceptions == 0 {
		t.Fatalf("left behind = %+v, want every kind counted", got)
	}
	dry, err := store.CarryForward(ctx, v2.SupersededID, "key_admin", [16]byte{}, true)
	if err != nil {
		t.Fatalf("dry run: %v", err)
	}
	moved := map[string]int64{}
	for _, tb := range dry.Tables {
		moved[tb.Table] = tb.Moved
	}
	want := linkTotals{
		Owners:     moved["control_owner_assignments"],
		Risks:      moved["risk_control_links"],
		Exceptions: moved["exceptions"],
	}
	if got != want {
		t.Fatalf("left behind = %+v, carry-forward would move %+v", got, want)
	}
}

type linkTotals struct{ Owners, Risks, Exceptions int64 }

func totals(l control.LinksLeftBehind) linkTotals {
	return linkTotals{l.Owners, l.Risks, l.Exceptions}
}

// leftTables are the fixtures' tables, children first.
var leftTables = []string{
	"incident_controls", "incidents",
	"decision_controls", "decisions", "action_plan_controls", "action_plans",
	"change_controls", "changes", "personnel_security_checklists",
	"control_anchor_choice_audit_log", "control_manifest_revisions",
	"risk_control_links", "risks", "exceptions",
	"control_owner_assignments", "evidence_records", "controls",
}

// uploadAs uploads manifest into ctx's tenant.
func uploadAs(t *testing.T, ctx context.Context, store *control.Store, manifest []byte) control.UploadResult {
	t.Helper()
	b, err := control.FinalizeBundleForHTTP(manifest)
	if err != nil {
		t.Fatalf("parse: %v", err)
	}
	res, err := store.Upload(ctx, b, "key_admin")
	if err != nil {
		t.Fatalf("upload: %v", err)
	}
	return res
}

func readLeft(t *testing.T, app *pgxpool.Pool, tenant string, id uuid.UUID) control.LinksLeftBehind {
	t.Helper()
	ctx := dbtest.WithTenantCtx(t, tenant)
	tx, err := app.Begin(ctx)
	if err != nil {
		t.Fatalf("begin: %v", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	if err := tenancy.ApplyTenant(ctx, tx); err != nil {
		t.Fatalf("apply tenant: %v", err)
	}
	out, err := control.ReadLinksLeftBehind(ctx, dbx.New(tx), uuid.MustParse(tenant), id)
	if err != nil {
		t.Fatalf("read links left behind: %v", err)
	}
	return out
}

func seedOwner(t *testing.T, admin *pgxpool.Pool, tenant string, controlID uuid.UUID) uuid.UUID {
	t.Helper()
	owner := uuid.New()
	if _, err := admin.Exec(context.Background(), `
		INSERT INTO control_owner_assignments (tenant_id, control_id, owner_user_id, assigned_by)
		VALUES ($1, $2, $3, $3)`, tenant, controlID, owner); err != nil {
		t.Fatalf("seed owner: %v", err)
	}
	return owner
}

func seedRisk(t *testing.T, admin *pgxpool.Pool, tenant string) uuid.UUID {
	t.Helper()
	id := uuid.New()
	if _, err := admin.Exec(context.Background(), `
		INSERT INTO risks (id, tenant_id, title, category_id)
		VALUES ($1, $2, 'Left risk', risk_category_id($2, 'operational'))`, id, tenant); err != nil {
		t.Fatalf("seed risk: %v", err)
	}
	return id
}

func linkRisk(t *testing.T, admin *pgxpool.Pool, tenant string, riskID, controlID uuid.UUID) {
	t.Helper()
	if _, err := admin.Exec(context.Background(),
		`INSERT INTO risk_control_links (risk_id, control_id, tenant_id) VALUES ($1, $2, $3)`,
		riskID, controlID, tenant); err != nil {
		t.Fatalf("link risk: %v", err)
	}
}

func carry(t *testing.T, store *control.Store, ctx context.Context, path string, l control.LinksLeftBehind) {
	t.Helper()
	for _, v := range l.Versions {
		if v.CarryForwardPath == path {
			if _, err := store.CarryForward(ctx, v.ControlID, "key_admin", uuid.New(), false); err != nil {
				t.Fatalf("carry forward %s: %v", v.ControlID, err)
			}
			return
		}
	}
	t.Fatalf("no version with path %s in %+v", path, l)
}

// v1's links were never carried forward, so v3 still names them and v1. A
// second tenant with the same bundle_id sees none of it.
func TestLinksLeftBehind_ChainOfThreeVersions(t *testing.T) {
	admin := dbtest.NewMigratePool(t)
	app := dbtest.NewAppPool(t)
	seeded, code := seedSCFAnchor(t, admin, "IAC-3373", "IAC")
	code += "@" + releaseOfAnchor(t, admin, seeded)
	tenant := dbtest.SeedTenant(t, admin, leftTables...)
	other := dbtest.SeedTenant(t, admin, leftTables...)
	store := control.NewStore(app)
	ctx := dbtest.WithTenantCtx(t, tenant)
	manifest := func(title string) []byte { return manifestWith("left-chain", code, title, "Chain.") }

	v1 := uploadAs(t, ctx, store, manifest("v1"))
	seedOwner(t, admin, tenant, v1.ControlID)
	linkRisk(t, admin, tenant, seedRisk(t, admin, tenant), v1.ControlID)
	v2 := uploadAs(t, ctx, store, manifest("v2"))
	v3 := uploadAs(t, ctx, store, manifest("v3"))

	got := *v3.LinksLeftBehind
	v1Path := "/v1/controls/" + v1.ControlID.String() + "/carry-forward"
	if totals(got) != (linkTotals{Owners: 1, Risks: 1}) || got.CarryForwardPath != v1Path ||
		len(got.Versions) != 1 || got.Versions[0].ControlID != v1.ControlID || got.Versions[0].Version != 1 {
		t.Fatalf("v3 upload = %+v, want v1's links under v1", got)
	}
	// Any version of the bundle reads the same.
	for _, id := range []uuid.UUID{v1.ControlID, v2.ControlID, v3.ControlID} {
		if l := readLeft(t, app, tenant, id); totals(l) != totals(got) {
			t.Fatalf("read via %s = %+v", id, l)
		}
	}

	otherCtx := dbtest.WithTenantCtx(t, other)
	uploadAs(t, otherCtx, store, manifest("v1"))
	b2 := uploadAs(t, otherCtx, store, manifest("v2"))
	if l := *b2.LinksLeftBehind; totals(l) != (linkTotals{}) || len(l.Versions) != 0 {
		t.Fatalf("second tenant sees %+v", l)
	}
	if l := readLeft(t, app, other, v3.ControlID); totals(l) != (linkTotals{}) || l.CarryForwardPath != "" {
		t.Fatalf("second tenant reads the first's control: %+v", l)
	}

	carry(t, store, ctx, v1Path, got)
	if l := readLeft(t, app, tenant, v3.ControlID); totals(l) != (linkTotals{}) || len(l.Versions) != 0 {
		t.Fatalf("after carry-forward = %+v", l)
	}
}

// The same risk and an owner on two superseded versions count once, on the
// newer, and nothing is left once that one is carried: what stays on v1 is
// what carry-forward cannot move.
func TestLinksLeftBehind_CountsOnlyWhatCanMove(t *testing.T) {
	admin := dbtest.NewMigratePool(t)
	app := dbtest.NewAppPool(t)
	seeded, code := seedSCFAnchor(t, admin, "IAC-3374", "IAC")
	code += "@" + releaseOfAnchor(t, admin, seeded)
	tenant := dbtest.SeedTenant(t, admin, leftTables...)
	store := control.NewStore(app)
	ctx := dbtest.WithTenantCtx(t, tenant)
	manifest := func(title string) []byte { return manifestWith("left-collide", code, title, "Collide.") }

	v1 := uploadAs(t, ctx, store, manifest("v1"))
	risk := seedRisk(t, admin, tenant)
	seedOwner(t, admin, tenant, v1.ControlID)
	linkRisk(t, admin, tenant, risk, v1.ControlID)
	v2 := uploadAs(t, ctx, store, manifest("v2"))
	newerOwner := seedOwner(t, admin, tenant, v2.ControlID)
	linkRisk(t, admin, tenant, risk, v2.ControlID)
	v3 := uploadAs(t, ctx, store, manifest("v3"))

	got := *v3.LinksLeftBehind
	if totals(got) != (linkTotals{Owners: 1, Risks: 1}) || len(got.Versions) != 1 || got.Versions[0].ControlID != v2.ControlID {
		t.Fatalf("v3 upload = %+v, want one of each under v2", got)
	}
	carry(t, store, ctx, got.CarryForwardPath, got)
	if l := readLeft(t, app, tenant, v3.ControlID); totals(l) != (linkTotals{}) || len(l.Versions) != 0 {
		t.Fatalf("after carrying v2 = %+v", l)
	}
	var owner uuid.UUID
	if err := admin.QueryRow(context.Background(),
		`SELECT owner_user_id FROM control_owner_assignments WHERE tenant_id = $1 AND control_id = $2`,
		tenant, v3.ControlID).Scan(&owner); err != nil || owner != newerOwner {
		t.Fatalf("active owner = %s (%v), want the newer %s", owner, err, newerOwner)
	}
}

// Two versions holding links are both listed, newest first, and summed.
func TestLinksLeftBehind_TwoVersionsListed(t *testing.T) {
	admin := dbtest.NewMigratePool(t)
	app := dbtest.NewAppPool(t)
	seeded, code := seedSCFAnchor(t, admin, "IAC-3376", "IAC")
	code += "@" + releaseOfAnchor(t, admin, seeded)
	tenant := dbtest.SeedTenant(t, admin, leftTables...)
	store := control.NewStore(app)
	ctx := dbtest.WithTenantCtx(t, tenant)
	manifest := func(title string) []byte { return manifestWith("left-two", code, title, "Two.") }
	seedException := func(controlID uuid.UUID) {
		t.Helper()
		if _, err := admin.Exec(context.Background(), `
			INSERT INTO exceptions (id, tenant_id, control_id, scope_cell_predicate, justification, requested_by, expires_at)
			VALUES (gen_random_uuid(), $1, $2, '{"op":"true"}'::jsonb, 'left behind', 'tester', now() + interval '30 days')`,
			tenant, controlID); err != nil {
			t.Fatalf("seed exception: %v", err)
		}
	}

	v1 := uploadAs(t, ctx, store, manifest("v1"))
	seedOwner(t, admin, tenant, v1.ControlID)
	seedException(v1.ControlID)
	v2 := uploadAs(t, ctx, store, manifest("v2"))
	linkRisk(t, admin, tenant, seedRisk(t, admin, tenant), v2.ControlID)
	seedException(v2.ControlID)
	v3 := uploadAs(t, ctx, store, manifest("v3"))

	got := *v3.LinksLeftBehind
	if totals(got) != (linkTotals{Owners: 1, Risks: 1, Exceptions: 2}) || len(got.Versions) != 2 ||
		got.Versions[0].ControlID != v2.ControlID || got.Versions[1].ControlID != v1.ControlID ||
		got.CarryForwardPath != got.Versions[0].CarryForwardPath {
		t.Fatalf("v3 upload = %+v, want v2 then v1, summed", got)
	}
}

// Choosing an anchor and confirming no fit report the counts too.
func TestLinksLeftBehind_SettleReportsThem(t *testing.T) {
	admin := dbtest.NewMigratePool(t)
	app := dbtest.NewAppPool(t)
	seeded, code := seedSCFAnchor(t, admin, "IAC-3375", "IAC")
	release := releaseOfAnchor(t, admin, seeded)
	tenant := dbtest.SeedTenant(t, admin, leftTables...)
	store := control.NewStore(app)
	ctx := dbtest.WithTenantCtx(t, tenant)

	unmapped := func(bundleID string) uuid.UUID {
		res := uploadAs(t, ctx, store, []byte(`bundle_schema_version: "1"
bundle_id: `+bundleID+`
title: "Not mapped"
anchor_fit: not_mapped_yet
implementation_type: manual_attested
`))
		seedOwner(t, admin, tenant, res.ControlID)
		return res.ControlID
	}
	check := func(name string, old uuid.UUID, r control.SettleResult, err error) {
		t.Helper()
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		l := r.LinksLeftBehind
		if totals(l) != (linkTotals{Owners: 1}) || l.CarryForwardPath != "/v1/controls/"+old.String()+"/carry-forward" {
			t.Fatalf("%s: links left behind = %+v", name, l)
		}
	}

	mapped := unmapped("left-settle-anchor")
	r, err := store.MapToAnchor(ctx, mapped, code, release, control.AnchorFitExact, "", "key_admin")
	check("anchor", mapped, r, err)

	noFit := unmapped("left-settle-no-fit")
	r, err = store.ConfirmNoFit(ctx, noFit, "nothing in SCF covers it", "key_admin")
	check("no fit", noFit, r, err)
}
