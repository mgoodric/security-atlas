//go:build integration

// #3344: the export carries the control's own ID in its own column.

package audit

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
	tenant := dbtest.SeedTenant(t, admin, "samples", "populations", "controls")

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
		pop := uuid.New()
		exec(`INSERT INTO populations (id, tenant_id, control_id, scope_predicate, time_window_start, time_window_end, created_by)
			VALUES ($1, $2, $3, '{}'::jsonb, now() - interval '1 day', now(), 'tester')`, pop, tenant, id)
		exec(`INSERT INTO samples (id, tenant_id, population_id, n, seed, created_by) VALUES ($1, $2, $3, 1, 's', 'tester')`, uuid.New(), tenant, pop)
	}

	rows, _, err := NewSamplesExportHandler(app).listSamplesDirect(dbtest.WithTenantCtx(t, tenant), 100)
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
	col := slices.Index(samplesExportHeader(), "org_control_id")
	var cells []string
	for row := range samplesToRowIter(rows) {
		cells = append(cells, row[col])
	}
	slices.Sort(cells)
	if !slices.Equal(cells, []string{"", "ACME-21"}) {
		t.Errorf("org_control_id cells = %q", cells)
	}
}
