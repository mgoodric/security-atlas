//go:build integration

// Issue #3254: a control with no catalogue anchor is not in the coverage
// numbers, so the board narrative is never offered it to cite.

package boardnarrative

import (
	"context"
	"testing"

	"github.com/google/uuid"

	"github.com/mgoodric/security-atlas/internal/dbtest"
)

func TestCitableExcerptsNeedACatalogueAnchor(t *testing.T) {
	admin := dbtest.NewMigratePool(t)
	app := dbtest.NewAppPool(t)
	exec := func(sql string, args ...any) {
		t.Helper()
		if _, err := admin.Exec(context.Background(), sql, args...); err != nil {
			t.Fatalf("seed: %v\n%s", err, sql)
		}
	}
	// A retired release keeps this anchor clear of other tests' current one.
	releaseID, anchorID := uuid.New(), uuid.New()
	exec(`INSERT INTO framework_versions (id, tenant_id, framework_id, version, status)
	      VALUES ($1, NULL, $2, $3, 'legacy')`, releaseID, dbtest.SCFFrameworkID(t, admin), "test-3254-"+releaseID.String()[:8])
	exec(`INSERT INTO scf_anchors (id, framework_version_id, scf_id, family, title)
	      VALUES ($1, $2, 'IAC-3254', 'IAC', 'Test anchor')`, anchorID, releaseID)
	t.Cleanup(func() {
		_, _ = admin.Exec(context.Background(), `DELETE FROM scf_anchors WHERE id = $1`, anchorID)
		_, _ = admin.Exec(context.Background(), `DELETE FROM framework_versions WHERE id = $1`, releaseID)
	})
	// Registered after the anchor's cleanup, so the controls go first.
	tenant := dbtest.SeedTenant(t, admin, "evidence_records", "controls")

	seed := func(title, fit string, anchor *uuid.UUID) string {
		t.Helper()
		id := uuid.NewString()
		var note *string
		if fit == "none" {
			n := "nothing fits"
			note = &n
		}
		exec(`INSERT INTO controls (id, tenant_id, title, control_family, implementation_type, bundle_id, scf_anchor_id, anchor_fit, anchor_fit_note)
		      VALUES ($1, $2, $3, 'IAC', 'automated', $4, $5, $6, $7)`,
			id, tenant, title, "b3254-"+id, anchor, fit, note)
		exec(`INSERT INTO evidence_records (id, tenant_id, control_id, control_ref, observed_at, provenance, result, hash)
		      VALUES ($1, $2, $3, $4, now(), '{}'::jsonb, 'pass', $5)`,
			uuid.New(), tenant, id, id, "h-"+id)
		return id
	}
	anchored := seed("Anchored", "exact", &anchorID)
	seed("A no fit", "none", nil)
	seed("B not mapped yet", "not_mapped_yet", nil)

	// An anchored version with passing evidence, replaced by a `none` one.
	replaced := seed("Replaced", "exact", &anchorID)
	successor := seed("Replaced, no fit", "none", nil)
	exec(`UPDATE controls SET superseded_by = $1 WHERE id = $2`, successor, replaced)

	got, err := NewStore(app, nil).citableExcerpts(dbtest.WithTenantCtx(t, tenant))
	if err != nil {
		t.Fatalf("citableExcerpts: %v", err)
	}
	if len(got) != 1 || got[0].ID != anchored {
		t.Fatalf("excerpts = %+v, want only the anchored control %s", got, anchored)
	}
}
