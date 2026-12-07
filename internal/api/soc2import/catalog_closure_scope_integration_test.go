//go:build integration

package soc2import_test

// #3189: the framework-delete dry run names user triggers on the tables it
// touches, and the ledger snapshot holds only rows the delete can reach.

import (
	"context"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/mgoodric/security-atlas/internal/tenantpurge"
)

// A dry run names a user trigger on a table the delete touches: its body can
// write to a ledger the proof cannot see (#3189 item 1). The trigger is made in
// the planning transaction, which is rolled back.
func TestClosure_PlanListsUserTriggers(t *testing.T) {
	pool := safetySetup(t)
	ctx := context.Background()
	seedStray(t, pool)

	tx, err := pool.BeginTx(ctx, pgx.TxOptions{})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	for _, ddl := range []string{
		`CREATE FUNCTION public.t3189_fn() RETURNS trigger LANGUAGE plpgsql AS $$ BEGIN RETURN OLD; END $$`,
		`CREATE TRIGGER t3189_probe BEFORE DELETE OR UPDATE ON framework_versions FOR EACH ROW EXECUTE FUNCTION public.t3189_fn()`,
	} {
		if _, err := tx.Exec(ctx, ddl); err != nil {
			t.Fatalf("%s: %v", ddl, err)
		}
	}
	closure, err := tenantpurge.PlanClosure(ctx, tx, tenantpurge.Root{
		Table: tenantpurge.TableRef{Schema: "public", Name: "frameworks"},
		Where: "slug = $1 AND tenant_id IS NULL",
		Args:  []any{safetySlug},
	})
	if err != nil {
		t.Fatalf("plan: %v", err)
	}
	var got *tenantpurge.UserTrigger
	for i, tg := range closure.Plan().Triggers {
		if tg.Trigger == "t3189_probe" {
			got = &closure.Plan().Triggers[i]
		}
		if strings.HasPrefix(tg.Trigger, "RI_ConstraintTrigger") {
			t.Errorf("an internal foreign-key trigger is listed: %+v", tg)
		}
	}
	if got == nil || got.Table != "framework_versions" || got.Events != "DELETE,UPDATE" || !got.DeleteGuard {
		t.Fatalf("Triggers = %+v, want t3189_probe on framework_versions firing on DELETE,UPDATE as a delete guard", closure.Plan().Triggers)
	}
}

// The ledger snapshot holds only rows the delete can reach, not the whole
// table (#3189 item 2): a tenant row on an unrelated framework version is not
// copied.
func TestClosure_LedgerSnapshotIsBoundedToReferencingRows(t *testing.T) {
	pool := safetySetup(t)
	ctx := context.Background()
	ids := seedStray(t, pool)
	mustExec(t, pool, postureTargetSQL, ids.tenant, ids.versionID, "stray")
	mustExec(t, pool, postureTargetSQL, ids.tenant, ids.sampleVersionID, "unrelated")
	t.Cleanup(func() {
		_, _ = pool.Exec(context.Background(), `DELETE FROM framework_posture_targets WHERE tenant_id = $1 AND updated_by IN ('stray', 'unrelated')`, ids.tenant)
	})

	tx, err := pool.BeginTx(ctx, pgx.TxOptions{})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	if _, err := tenantpurge.PlanClosure(ctx, tx, tenantpurge.Root{
		Table: tenantpurge.TableRef{Schema: "public", Name: "frameworks"},
		Where: "slug = $1 AND tenant_id IS NULL",
		Args:  []any{safetySlug},
	}); err != nil {
		t.Fatalf("plan: %v", err)
	}
	var snap, whole int64
	if err := tx.QueryRow(ctx, `SELECT count(*) FROM _tenantpurge_ledger WHERE tbl = 'framework_posture_targets'`).Scan(&snap); err != nil {
		t.Fatal(err)
	}
	if err := tx.QueryRow(ctx, `SELECT count(*) FROM framework_posture_targets WHERE tenant_id IS NOT NULL`).Scan(&whole); err != nil {
		t.Fatal(err)
	}
	if snap != 1 || whole < 2 {
		t.Fatalf("snapshot holds %d row(s) of %d tenant rows, want exactly the 1 that references the closure", snap, whole)
	}
}
