//go:build integration

// #3344: the export carries the control's own ID in its own column.

package exceptions

import (
	"context"
	"slices"
	"testing"

	"github.com/google/uuid"

	"github.com/mgoodric/security-atlas/internal/dbtest"
)

func TestExportCarriesOwnControlID(t *testing.T) {
	admin := dbtest.NewMigratePool(t)
	app := dbtest.NewAppPool(t)
	ctx := context.Background()
	tenant := dbtest.SeedTenant(t, admin, "exceptions", "controls")

	exec := func(sql string, args ...any) {
		t.Helper()
		if _, err := admin.Exec(ctx, sql, args...); err != nil {
			t.Fatalf("seed: %v", err)
		}
	}
	own, plain := uuid.New(), uuid.New()
	for id, refs := range map[uuid.UUID]string{own: `[{"system":"organisation","kind":"reference","id":"ACME-21"}]`, plain: `[]`} {
		exec(`INSERT INTO controls (id, tenant_id, title, control_family, implementation_type, bundle_id, external_refs)
			VALUES ($1, $2, 'export control', 'AAA', 'automated', $3, $4::jsonb)`, id, tenant, "b-3344-"+id.String(), refs)
	}
	want := map[uuid.UUID]string{own: "ACME-21", plain: ""}
	for id := range want {
		exec(`INSERT INTO exceptions (id, tenant_id, control_id, scope_cell_predicate, justification, requested_by, requested_at, expires_at, status)
			VALUES ($1, $2, $3, '{}'::jsonb, 'j', 'tester', now(), now() + interval '10 days', 'requested')`, uuid.New(), tenant, id)
	}

	rows, _, err := NewExportHandler(app).listExceptionsDirect(dbtest.WithTenantCtx(t, tenant), 100)
	if err != nil {
		t.Fatalf("list: %v", err)
	}
	if len(rows) != len(want) {
		t.Fatalf("rows = %d; want %d", len(rows), len(want))
	}
	for _, r := range rows {
		if r.OrgControlID != want[r.ControlID] {
			t.Errorf("control %s: org_control_id = %q; want %q", r.ControlID, r.OrgControlID, want[r.ControlID])
		}
	}
	col := slices.Index(exceptionsExportHeader(), "org_control_id")
	var cells []string
	for row := range exceptionsToRowIter(rows) {
		cells = append(cells, row[col])
	}
	slices.Sort(cells)
	if !slices.Equal(cells, []string{"", "ACME-21"}) {
		t.Errorf("org_control_id cells = %q", cells)
	}
}
