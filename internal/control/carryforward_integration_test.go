//go:build integration

// Issue #3161: CarryForward re-points a superseded control's links to its
// successor, leaves the append-only and frozen-period rows alone, is
// idempotent, and is tenant-scoped.

package control_test

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/mgoodric/security-atlas/internal/audit/period"
	"github.com/mgoodric/security-atlas/internal/audit/walkthrough"
	"github.com/mgoodric/security-atlas/internal/control"
	"github.com/mgoodric/security-atlas/internal/dbtest"
)

// cfCount reads one count as the owner (no RLS), so a test sees every row.
func cfCount(t *testing.T, admin *pgxpool.Pool, q string, args ...any) int {
	t.Helper()
	var n int
	if err := admin.QueryRow(context.Background(), q, args...).Scan(&n); err != nil {
		t.Fatalf("count: %v\n%s", err, q)
	}
	return n
}

// cfSeed attaches one row to controlID in every table CarryForward moves,
// plus the evidence record and the risk link, and returns the ids the test
// re-reads.
type cfSeeded struct{ riskID, incidentID, decisionID uuid.UUID }

func cfSeedAll(t *testing.T, admin *pgxpool.Pool, tenant string, controlID uuid.UUID) cfSeeded {
	t.Helper()
	ctx := context.Background()
	now := time.Now().UTC()
	s := cfSeeded{riskID: uuid.New(), incidentID: uuid.New(), decisionID: uuid.New()}
	planID, changeID := uuid.New(), uuid.New()
	user := uuid.New()
	// action_plans.owner_id and the *_by link columns reference users.
	if _, err := admin.Exec(ctx, `INSERT INTO users (id, tenant_id, email) VALUES ($1, $2, $3)`,
		user, tenant, "carry-"+user.String()[:8]+"@example.test"); err != nil {
		t.Fatalf("seed user: %v", err)
	}
	t.Cleanup(func() { _, _ = admin.Exec(context.Background(), `DELETE FROM users WHERE id = $1`, user) })
	exec := func(sql string, args ...any) {
		t.Helper()
		if _, err := admin.Exec(ctx, sql, args...); err != nil {
			t.Fatalf("seed: %v\n%s", err, sql)
		}
	}
	seedControlLinks(t, admin, tenant, controlID) // owner, evidence, exception
	exec(`INSERT INTO risks (id, tenant_id, title, category_id)
	      VALUES ($1, $2, 'Carry risk', risk_category_id($2, 'operational'))`, s.riskID, tenant)
	exec(`INSERT INTO risk_control_links (risk_id, control_id, tenant_id) VALUES ($1, $2, $3)`, s.riskID, controlID, tenant)
	exec(`INSERT INTO incidents (id, tenant_id, title, operator_severity, severity, detected_by)
	      VALUES ($1, $2, 'Carry incident', 'p3', 'p3', 'tester')`, s.incidentID, tenant)
	exec(`INSERT INTO incident_controls (incident_id, control_id, tenant_id, linked_by) VALUES ($1, $2, $3, $4)`,
		s.incidentID, controlID, tenant, user)
	exec(`INSERT INTO decisions (id, tenant_id, decision_id, title, decision_maker, decided_at)
	      VALUES ($1, $2, 'D-3161', 'Carry decision', 'maker', $3)`, s.decisionID, tenant, now)
	exec(`INSERT INTO decision_controls (decision_id, target_id, tenant_id) VALUES ($1, $2, $3)`, s.decisionID, controlID, tenant)
	exec(`INSERT INTO action_plans (id, tenant_id, title, owner_id) VALUES ($1, $2, 'Carry plan', $3)`, planID, tenant, user)
	exec(`INSERT INTO action_plan_controls (action_plan_id, control_id, tenant_id, linked_by) VALUES ($1, $2, $3, $4)`,
		planID, controlID, tenant, user)
	exec(`INSERT INTO changes (id, tenant_id, title, proposed_by) VALUES ($1, $2, 'Carry change', $3)`, changeID, tenant, user)
	exec(`INSERT INTO change_controls (change_id, control_id, tenant_id, linked_by) VALUES ($1, $2, $3, $4)`,
		changeID, controlID, tenant, user)
	exec(`INSERT INTO personnel_security_checklists (tenant_id, control_id, workflow_kind, source, person_external_id, due_at)
	      VALUES ($1, $2, 'onboarding', 'manual', 'p-1', $3)`, tenant, controlID, now)
	return s
}

// cfMovable is the number of rows that reference id in the tables
// CarryForward moves (one per table; evidence is counted apart).
func cfMovable(t *testing.T, admin *pgxpool.Pool, tenant string, id uuid.UUID) int {
	t.Helper()
	total := 0
	for _, q := range []string{
		`SELECT count(*) FROM control_owner_assignments WHERE tenant_id=$1 AND control_id=$2`,
		`SELECT count(*) FROM risk_control_links WHERE tenant_id=$1 AND control_id=$2`,
		`SELECT count(*) FROM decision_controls WHERE tenant_id=$1 AND target_id=$2`,
		`SELECT count(*) FROM action_plan_controls WHERE tenant_id=$1 AND control_id=$2`,
		`SELECT count(*) FROM change_controls WHERE tenant_id=$1 AND control_id=$2`,
		`SELECT count(*) FROM exceptions WHERE tenant_id=$1 AND control_id=$2`,
		`SELECT count(*) FROM personnel_security_checklists WHERE tenant_id=$1 AND control_id=$2`,
		`SELECT count(*) FROM incident_controls WHERE tenant_id=$1 AND control_id=$2`,
	} {
		total += cfCount(t, admin, q, tenant, id)
	}
	return total
}

// cfAuditRows counts the rows a carry-forward writes into the three
// per-record audit tables (#3179) for this tenant.
func cfAuditRows(t *testing.T, admin *pgxpool.Pool, tenant string) (risk, owner, exception int) {
	t.Helper()
	risk = cfCount(t, admin, `SELECT count(*) FROM risk_audit_log WHERE tenant_id=$1 AND action_type IN ('control_linked','control_unlinked')`, tenant)
	owner = cfCount(t, admin, `SELECT count(*) FROM control_owner_assignment_audit_log WHERE tenant_id=$1`, tenant)
	exception = cfCount(t, admin, `SELECT count(*) FROM exception_audit_log WHERE tenant_id=$1 AND action=$2`, tenant, control.ActionExceptionCarriedForward)
	return risk, owner, exception
}

func cfMoved(res control.CarryForwardResult) (moved int64) {
	for _, tb := range res.Tables {
		moved += tb.Moved
	}
	return moved
}

func TestCarryForward(t *testing.T) {
	admin := dbtest.NewMigratePool(t)
	app := dbtest.NewAppPool(t)
	seeded, code := seedSCFAnchor(t, admin, "IAC-3161", "IAC")
	code += "@" + releaseOfAnchor(t, admin, seeded)
	tenant := dbtest.SeedTenant(t, admin,
		"incident_controls", "incidents",
		"decision_controls", "decisions", "action_plan_controls", "action_plans",
		"change_controls", "changes", "walkthrough_audit_log", "walkthrough_attachments", "walkthroughs", "audit_periods", "personnel_security_checklists",
		"control_manifest_revisions", "risk_control_links", "risks", "exceptions",
		"control_owner_assignments", "evidence_records", "controls",
	)
	otherTenant := dbtest.SeedTenant(t, admin, "control_manifest_revisions", "controls")
	store := control.NewStore(app)
	ctx := dbtest.WithTenantCtx(t, tenant)
	ctxB := dbtest.WithTenantCtx(t, otherTenant)

	upload := func(c context.Context, bundle, title string) control.UploadResult {
		t.Helper()
		b, err := control.FinalizeBundleForHTTP(manifestWith(bundle, code, title, "Carry forward."))
		if err != nil {
			t.Fatalf("parse: %v", err)
		}
		res, err := store.Upload(c, b, "key_admin")
		if err != nil {
			t.Fatalf("upload: %v", err)
		}
		return res
	}

	v1 := upload(ctx, "carry", "Access review v1")
	links := cfSeedAll(t, admin, tenant, v1.ControlID)

	// A real walkthrough: its canonical_hash covers control_id, so moving it
	// would make Get report tampering. Carry-forward must leave it alone.
	wts := walkthrough.NewStore(walkthrough.Config{Pool: app})
	wt, err := wts.Create(ctx, walkthrough.CreateInput{ControlID: v1.ControlID, Narrative: "Walked the access review.", CreatedBy: "tester"})
	if err != nil {
		t.Fatalf("create walkthrough: %v", err)
	}

	// A frozen audit period records the control set as it stands now: v1.
	fwID := seedFrameworkVersionForCarry(t, admin)
	ps := period.NewStore(app)
	start := time.Date(2026, 4, 1, 0, 0, 0, 0, time.UTC)
	p, err := ps.Create(ctx, period.CreateInput{
		Name: "#3161 period", FrameworkVersionID: fwID,
		PeriodStart: start, PeriodEnd: start.Add(72 * time.Hour), CreatedBy: "key_test",
	})
	if err != nil {
		t.Fatalf("create period: %v", err)
	}
	if _, err := ps.Freeze(ctx, p.ID, "key_test", start.Add(10*time.Hour)); err != nil {
		t.Fatalf("freeze period: %v", err)
	}
	frozenBefore := cfCount(t, admin,
		`SELECT count(*) FROM audit_period_frozen_controls WHERE tenant_id=$1 AND $2 = ANY(control_ids)`, tenant, v1.ControlID)
	if frozenBefore != 1 {
		t.Fatalf("frozen set should name v1: %d", frozenBefore)
	}

	// A walkthrough and an action plan's control link recorded under the
	// frozen period belong to its record: carry-forward must leave them on v1.
	// (atlas_app cannot UPDATE audit_period_frozen_controls, so that table
	// alone cannot show the exclusion.)
	frozenPlan := uuid.New()
	var planOwner uuid.UUID
	if err := admin.QueryRow(context.Background(), `SELECT id FROM users WHERE tenant_id = $1`, tenant).Scan(&planOwner); err != nil {
		t.Fatalf("read seeded user: %v", err)
	}
	for _, s := range []struct {
		sql  string
		args []any
	}{
		{`INSERT INTO action_plans (id, tenant_id, title, owner_id, audit_period_id) VALUES ($1, $2, 'Frozen plan', $3, $4)`,
			[]any{frozenPlan, tenant, planOwner, p.ID}},
		{`INSERT INTO action_plan_controls (action_plan_id, control_id, tenant_id, linked_by) VALUES ($1, $2, $3, $4)`,
			[]any{frozenPlan, v1.ControlID, tenant, planOwner}},
	} {
		if _, err := admin.Exec(context.Background(), s.sql, s.args...); err != nil {
			t.Fatalf("seed frozen-period row: %v\n%s", err, s.sql)
		}
	}

	// The active version has no successor.
	if _, err := store.CarryForward(ctx, v1.ControlID, "tester", uuid.Nil, false); !errors.Is(err, control.ErrNoSuccessor) {
		t.Fatalf("active control: err = %v, want ErrNoSuccessor", err)
	}

	// Supersede twice: v1 -> v2 -> v3. The successor of v1 is v3, not v2.
	v2 := upload(ctx, "carry", "Access review v2")
	v3 := upload(ctx, "carry", "Access review v3")
	if v2.SupersededID != v1.ControlID || v3.SupersededID != v2.ControlID {
		t.Fatalf("expected a v1 -> v2 -> v3 chain, got %+v %+v", v2, v3)
	}
	// The successor already holds a link to the same risk and an owner: those
	// rows must stay on v1 rather than collide, and the owner must not change.
	if _, err := admin.Exec(context.Background(), `INSERT INTO risk_control_links (risk_id, control_id, tenant_id) VALUES ($1, $2, $3)`,
		links.riskID, v3.ControlID, tenant); err != nil {
		t.Fatalf("seed successor risk link: %v", err)
	}
	var keptOwner uuid.UUID
	if _, err := admin.Exec(context.Background(), `INSERT INTO control_owner_assignments (tenant_id, control_id, owner_user_id, assigned_by)
		VALUES ($1, $2, $3, $3)`, tenant, v3.ControlID, uuid.New()); err != nil {
		t.Fatalf("seed successor owner: %v", err)
	}
	if err := admin.QueryRow(context.Background(), `SELECT owner_user_id FROM control_owner_assignments WHERE tenant_id=$1 AND control_id=$2`,
		tenant, v3.ControlID).Scan(&keptOwner); err != nil {
		t.Fatalf("read successor owner: %v", err)
	}
	evidenceBefore := cfCount(t, admin, `SELECT count(*) FROM evidence_records WHERE tenant_id=$1 AND control_id=$2`, tenant, v1.ControlID)

	// Tenant B cannot carry tenant A's control forward, and nothing changes.
	if _, err := store.CarryForward(ctxB, v1.ControlID, "tester", uuid.Nil, false); !errors.Is(err, control.ErrControlNotFound) {
		t.Fatalf("cross-tenant: err = %v, want ErrControlNotFound", err)
	}
	if got := cfMovable(t, admin, tenant, v1.ControlID); got != 10 {
		t.Fatalf("tenant B's call changed tenant A's rows: %d on v1, want 10", got)
	}

	// Dry run: exact counts, no write, no audit row.
	dry, err := store.CarryForward(ctx, v1.ControlID, "tester", uuid.Nil, true)
	if err != nil {
		t.Fatalf("dry run: %v", err)
	}
	if !dry.DryRun || dry.NewControlID != v3.ControlID {
		t.Fatalf("dry run result: %+v, want successor %s", dry, v3.ControlID)
	}
	if got := cfMovable(t, admin, tenant, v1.ControlID); got != 10 {
		t.Fatalf("dry run moved rows: %d on v1, want 10", got)
	}
	if n := cfCount(t, admin, `SELECT count(*) FROM control_carry_forward_audit_log WHERE tenant_id=$1`, tenant); n != 0 {
		t.Fatalf("dry run wrote %d audit rows", n)
	}
	if r, o, e := cfAuditRows(t, admin, tenant); r+o+e != 0 {
		t.Fatalf("dry run left per-record audit rows: risk=%d owner=%d exception=%d", r, o, e)
	}

	// Real run. 10 movable rows on v1 (two risk links: one from
	// seedControlLinks, one on links.riskID). The owner and the risk link on
	// links.riskID collide with the successor's and stay; the other 7 move,
	// the incident link as a copy.
	res, err := store.CarryForward(ctx, v1.ControlID, "tester", uuid.Nil, false)
	if err != nil {
		t.Fatalf("carry forward: %v", err)
	}
	if res.NewControlID != v3.ControlID {
		t.Fatalf("successor = %s, want v3 %s", res.NewControlID, v3.ControlID)
	}
	if got := cfMoved(res); got != 7 || cfMoved(dry) != 7 {
		t.Fatalf("moved %d (dry run said %d), want 7: %+v", got, cfMoved(dry), res.Tables)
	}
	// Every moved table now points at v3; the colliding owner and risk link,
	// and the insert-only incident link, are the ones left on v1.
	if got := cfMovable(t, admin, tenant, v1.ControlID); got != 4 {
		t.Fatalf("rows left on v1 = %d, want 4 (owner, risk link, incident link, and the frozen-period plan link)", got)
	}
	for table, q := range map[string]string{
		"exceptions":                    `SELECT count(*) FROM exceptions WHERE tenant_id=$1 AND control_id=$2`,
		"decision_controls":             `SELECT count(*) FROM decision_controls WHERE tenant_id=$1 AND target_id=$2`,
		"action_plan_controls":          `SELECT count(*) FROM action_plan_controls WHERE tenant_id=$1 AND control_id=$2`,
		"change_controls":               `SELECT count(*) FROM change_controls WHERE tenant_id=$1 AND control_id=$2`,
		"personnel_security_checklists": `SELECT count(*) FROM personnel_security_checklists WHERE tenant_id=$1 AND control_id=$2`,
		"incident_controls":             `SELECT count(*) FROM incident_controls WHERE tenant_id=$1 AND control_id=$2`,
	} {
		if n := cfCount(t, admin, q, tenant, v3.ControlID); n != 1 {
			t.Errorf("%s: %d rows on the successor, want 1", table, n)
		}
	}
	var ownerNow uuid.UUID
	if err := admin.QueryRow(context.Background(), `SELECT owner_user_id FROM control_owner_assignments WHERE tenant_id=$1 AND control_id=$2`,
		tenant, v3.ControlID).Scan(&ownerNow); err != nil || ownerNow != keptOwner {
		t.Fatalf("the successor's own owner was replaced: %v %v", ownerNow, err)
	}

	// Kept: evidence stays on v1 (append-only ledger), and the frozen
	// period's control set still names v1 and not v3.
	if n := cfCount(t, admin, `SELECT count(*) FROM evidence_records WHERE tenant_id=$1 AND control_id=$2`, tenant, v1.ControlID); n != evidenceBefore {
		t.Fatalf("evidence on v1: %d, want %d (unchanged)", n, evidenceBefore)
	}
	if n := cfCount(t, admin, `SELECT count(*) FROM audit_period_frozen_controls WHERE tenant_id=$1 AND $2 = ANY(control_ids)`, tenant, v1.ControlID); n != 1 {
		t.Fatalf("frozen control set no longer names v1")
	}
	if n := cfCount(t, admin, `SELECT count(*) FROM audit_period_frozen_controls WHERE tenant_id=$1 AND $2 = ANY(control_ids)`, tenant, v3.ControlID); n != 0 {
		t.Fatalf("frozen control set was rewritten to name v3")
	}

	gotWT, err := wts.Get(ctx, wt.ID)
	if err != nil {
		t.Fatalf("get walkthrough: %v", err)
	}
	if gotWT.TamperDetected || gotWT.ControlID != v1.ControlID {
		t.Fatalf("walkthrough after carry-forward: tamper=%v control=%s, want no tamper on v1 %s", gotWT.TamperDetected, gotWT.ControlID, v1.ControlID)
	}

	for table, q := range map[string]string{
		"action_plan_controls": `SELECT count(*) FROM action_plan_controls WHERE tenant_id=$1 AND control_id=$2 AND action_plan_id IN (SELECT id FROM action_plans WHERE audit_period_id IS NOT NULL)`,
	} {
		if n := cfCount(t, admin, q, tenant, v1.ControlID); n != 1 {
			t.Errorf("%s: %d frozen-period rows left on v1, want 1", table, n)
		}
		if n := cfCount(t, admin, q, tenant, v3.ControlID); n != 0 {
			t.Errorf("%s: %d frozen-period rows moved to v3, want 0", table, n)
		}
	}

	// Per-record audit rows (#3179): the one risk link that moved wrote a
	// control_unlinked on v1 and a control_linked on v3; the link that
	// collided with the successor's wrote nothing. The one exception that
	// moved wrote one row carrying its state. The owner collided, so no
	// owner row.
	if r, o, e := cfAuditRows(t, admin, tenant); r != 2 || o != 0 || e != 1 {
		t.Fatalf("per-record audit rows: risk=%d owner=%d exception=%d, want 2, 0, 1", r, o, e)
	}
	if n := cfCount(t, admin, `SELECT count(*) FROM risk_audit_log WHERE tenant_id=$1 AND actor='tester'
		AND action_type='control_unlinked' AND before_state->>'control_id'=$2 AND after_state->'control_id' = 'null'::jsonb`,
		tenant, v1.ControlID.String()); n != 1 {
		t.Fatalf("control_unlinked rows on v1: %d, want 1", n)
	}
	if n := cfCount(t, admin, `SELECT count(*) FROM risk_audit_log WHERE tenant_id=$1 AND actor='tester'
		AND action_type='control_linked' AND after_state->>'control_id'=$2 AND before_state->'control_id' = 'null'::jsonb`,
		tenant, v3.ControlID.String()); n != 1 {
		t.Fatalf("control_linked rows on v3: %d, want 1", n)
	}
	if n := cfCount(t, admin, `SELECT count(*) FROM exception_audit_log l JOIN exceptions x ON x.tenant_id=l.tenant_id AND x.id=l.exception_id
		WHERE l.tenant_id=$1 AND l.action=$2 AND l.actor='tester' AND x.control_id=$3
		  AND l.from_state=x.status AND l.to_state=x.status AND l.reason LIKE '%' || $4 || '%' || $3::text || '%'`,
		tenant, control.ActionExceptionCarriedForward, v3.ControlID, v1.ControlID.String()); n != 1 {
		t.Fatalf("exception audit rows: %d, want 1 naming v1 -> v3 at the exception's state", n)
	}

	// One audit row for the real run, naming both ids and the counts.
	if n := cfCount(t, admin, `SELECT count(*) FROM control_carry_forward_audit_log
		WHERE tenant_id=$1 AND old_control_id=$2 AND new_control_id=$3 AND counts->'exceptions'->>'moved' = '1'`,
		tenant, v1.ControlID, v3.ControlID); n != 1 {
		t.Fatalf("audit rows naming v1 -> v3 with counts: %d, want 1", n)
	}

	// Second call moves nothing.
	again, err := store.CarryForward(ctx, v1.ControlID, "tester", uuid.Nil, false)
	if err != nil {
		t.Fatalf("second carry forward: %v", err)
	}
	if got := cfMoved(again); got != 0 {
		t.Fatalf("second call moved %d rows, want 0: %+v", got, again.Tables)
	}
	if got := cfMovable(t, admin, tenant, v1.ControlID); got != 4 {
		t.Fatalf("rows on v1 after the second call = %d, want 4", got)
	}
	if r, o, e := cfAuditRows(t, admin, tenant); r != 2 || o != 0 || e != 1 {
		t.Fatalf("second call wrote per-record audit rows: risk=%d owner=%d exception=%d, want 2, 0, 1", r, o, e)
	}
}

// TestCarryForwardOwnerAudit (#3179): an owner assignment that moves writes
// one control_owner_assignment_audit_log row on the successor, attributed to
// the calling user. A caller that is not a user is refused before anything
// moves, because the ledger records a users.id.
func TestCarryForwardOwnerAudit(t *testing.T) {
	admin := dbtest.NewMigratePool(t)
	app := dbtest.NewAppPool(t)
	seeded, code := seedSCFAnchor(t, admin, "IAC-3179", "IAC")
	code += "@" + releaseOfAnchor(t, admin, seeded)
	tenant := dbtest.SeedTenant(t, admin,
		"control_owner_assignments", "control_manifest_revisions", "controls",
	)
	store := control.NewStore(app)
	ctx := dbtest.WithTenantCtx(t, tenant)

	upload := func(title string) control.UploadResult {
		t.Helper()
		b, err := control.FinalizeBundleForHTTP(manifestWith("carry-owner", code, title, "Carry owner."))
		if err != nil {
			t.Fatalf("parse: %v", err)
		}
		res, err := store.Upload(ctx, b, "key_admin")
		if err != nil {
			t.Fatalf("upload: %v", err)
		}
		return res
	}
	v1 := upload("Owner v1")
	owner := uuid.New()
	if _, err := admin.Exec(context.Background(),
		`INSERT INTO control_owner_assignments (tenant_id, control_id, owner_user_id, assigned_by) VALUES ($1, $2, $3, $4)`,
		tenant, v1.ControlID, owner, uuid.New()); err != nil {
		t.Fatalf("seed owner: %v", err)
	}
	v2 := upload("Owner v2")

	// A non-user caller is refused; nothing moves and nothing is written.
	if _, err := store.CarryForward(ctx, v1.ControlID, "key_admin", uuid.Nil, false); !errors.Is(err, control.ErrActorNotUser) {
		t.Fatalf("machine caller: err = %v, want ErrActorNotUser", err)
	}
	if n := cfCount(t, admin, `SELECT count(*) FROM control_owner_assignments WHERE tenant_id=$1 AND control_id=$2`, tenant, v1.ControlID); n != 1 {
		t.Fatalf("owner left v1 on a refused call: %d rows on v1, want 1", n)
	}
	if _, o, _ := cfAuditRows(t, admin, tenant); o != 0 {
		t.Fatalf("refused call wrote %d owner audit rows", o)
	}

	// A dry run needs no user: a machine credential can preview the counts.
	dry, err := store.CarryForward(ctx, v1.ControlID, "key_admin", uuid.Nil, true)
	if err != nil {
		t.Fatalf("machine dry run: %v", err)
	}
	if cfMoved(dry) != 1 {
		t.Fatalf("machine dry run moved %d, want the owner row counted: %+v", cfMoved(dry), dry.Tables)
	}
	if _, o, _ := cfAuditRows(t, admin, tenant); o != 0 {
		t.Fatalf("dry run wrote %d owner audit rows", o)
	}

	actor := uuid.New()
	if _, err := store.CarryForward(ctx, v1.ControlID, actor.String(), actor, false); err != nil {
		t.Fatalf("carry forward: %v", err)
	}
	if n := cfCount(t, admin, `SELECT count(*) FROM control_owner_assignment_audit_log
		WHERE tenant_id=$1 AND actor_user_id=$2 AND owner_user_id=$3 AND control_ids = ARRAY[$4]::uuid[] AND NOT is_bulk`,
		tenant, actor, owner, v2.ControlID); n != 1 {
		t.Fatalf("owner audit rows for the successor: %d, want 1", n)
	}
	if _, o, _ := cfAuditRows(t, admin, tenant); o != 1 {
		t.Fatalf("owner audit rows = %d, want 1", o)
	}
}

func seedFrameworkVersionForCarry(t *testing.T, admin *pgxpool.Pool) uuid.UUID {
	t.Helper()
	fwID, versionID := uuid.New(), uuid.New()
	if _, err := admin.Exec(context.Background(), `
		INSERT INTO frameworks (id, tenant_id, name, slug, issuer)
		VALUES ($1, NULL, 'Carry-forward test framework', $2, 'test')`, fwID, "cf3161-"+fwID.String()[:8]); err != nil {
		t.Fatalf("seed framework: %v", err)
	}
	if _, err := admin.Exec(context.Background(), `
		INSERT INTO framework_versions (id, tenant_id, framework_id, version) VALUES ($1, NULL, $2, '1.0')`, versionID, fwID); err != nil {
		t.Fatalf("seed framework_version: %v", err)
	}
	return versionID
}
