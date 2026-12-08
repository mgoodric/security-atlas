//go:build integration

package soc2import_test

// #3189: the ledger snapshot's foreign-key branch. A ledger table that is not
// a closure member, with a SET NULL key into one, is reached only through the
// key; the snapshot keeps its rows that point into the closure and no others.
// No such table exists in the schema today, so the test makes one in the
// planning transaction, which is rolled back.

import (
	"context"
	"testing"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/mgoodric/security-atlas/internal/tenantpurge"
)

func TestClosure_LedgerSnapshotFollowsASetNullKeyFromANonMember(t *testing.T) {
	pool := safetySetup(t)
	ctx := context.Background()
	ids := seedStray(t, pool)

	tx, err := pool.BeginTx(ctx, pgx.TxOptions{})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	// No RLS policy allows DELETE (the table has none at all), so the table is
	// classified a ledger. That is the signal that applies here; atlas_app's
	// grants are not what makes it one.
	for _, ddl := range []string{
		`CREATE TABLE public.t3189_ledger (id uuid PRIMARY KEY, tenant_id uuid,
			version_id uuid REFERENCES framework_versions (id) ON DELETE SET NULL)`,
		`REVOKE ALL ON public.t3189_ledger FROM PUBLIC`,
	} {
		if _, err := tx.Exec(ctx, ddl); err != nil {
			t.Fatalf("%s: %v", ddl, err)
		}
	}
	inside, outside := uuid.New(), uuid.New()
	for id, version := range map[uuid.UUID]string{inside: ids.versionID, outside: ids.sampleVersionID} {
		if _, err := tx.Exec(ctx, `INSERT INTO public.t3189_ledger (id, tenant_id, version_id) VALUES ($1, $2, $3)`, id, ids.tenant, version); err != nil {
			t.Fatal(err)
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
	var snap []string
	rows, err := tx.Query(ctx, `SELECT pk[1] FROM _tenantpurge_ledger WHERE tbl = 't3189_ledger'`)
	if err != nil {
		t.Fatal(err)
	}
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			t.Fatal(err)
		}
		snap = append(snap, id)
	}
	rows.Close()
	if len(snap) != 1 || snap[0] != inside.String() {
		t.Fatalf("snapshot = %v, want only the row pointing into the closure (%s)", snap, inside)
	}
	var listed bool
	for _, b := range closure.Plan().Blockers() {
		if b.Table == "t3189_ledger.version_id (set to NULL)" {
			listed = true
		}
	}
	if !listed {
		t.Fatalf("Blockers = %+v, want the nulled ledger column", closure.Plan().Blockers())
	}
}
