//go:build integration

package board_test

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/google/uuid"

	"github.com/mgoodric/security-atlas/internal/board"
	"github.com/mgoodric/security-atlas/internal/dbtest"
	"github.com/mgoodric/security-atlas/internal/freshness"
)

// #3360: Generate refreshes the freshness read model first. A control version
// with evidence but no read-model row yet counts as fresh in the stored rate.
func TestGenerator_Generate_RefreshesFreshnessFirst(t *testing.T) {
	admin := dbtest.NewMigratePool(t)
	app := dbtest.NewAppPool(t)
	tenant := dbtest.SeedTenant(t, admin, "board_briefs", "evidence_freshness", "evidence_records", "controls")
	ctx := ctxFor(t, tenant)

	control := uuid.New()
	if _, err := admin.Exec(context.Background(), `
		INSERT INTO controls (id, tenant_id, title, control_family, implementation_type, bundle_id, freshness_class)
		VALUES ($1, $2, 'brief refresh control', 'AAA', 'manual_attested', $3, 'monthly')
	`, control, tenant, "brief-refresh-"+control.String()); err != nil {
		t.Fatalf("seed control: %v", err)
	}
	if _, err := admin.Exec(context.Background(), `
		INSERT INTO evidence_records (id, tenant_id, control_id, control_ref, observed_at, ingested_at, provenance, result, payload, hash)
		VALUES ($1, $2, $3, $4, now(), now(), '{}'::jsonb, 'pass', '{}'::jsonb, $5)
	`, uuid.New(), tenant, control, control.String(), "hash-"+control.String()); err != nil {
		t.Fatalf("seed evidence: %v", err)
	}

	stored, err := board.NewGenerator(board.NewStore(app), freshness.NewStore(app), fixedDrift{}).
		Generate(ctx, "2026-04-30")
	if err != nil {
		t.Fatalf("Generate: %v", err)
	}
	if c := stored.Content.Coverage; c == nil || c.EvidenceFreshnessRatePct != 100 || c.FreshnessRefreshFailed {
		t.Errorf("coverage = %+v, want rate 100 and no refresh failure", c)
	}
}

// #3360: a failed refresh is stored on the brief, not hidden.
func TestGenerator_Generate_RefreshFailureIsStored(t *testing.T) {
	admin := dbtest.NewMigratePool(t)
	app := dbtest.NewAppPool(t)
	tenant := freshTenant(t, admin)
	ctx := ctxFor(t, tenant)

	store := board.NewStore(app)
	stored, err := board.NewGenerator(store,
		fixedFreshness{refreshErr: errors.New("boom")}, fixedDrift{}).Generate(ctx, "2026-04-30")
	if err != nil {
		t.Fatalf("Generate: %v", err)
	}
	read, err := store.Get(ctx, stored.ID)
	if err != nil {
		t.Fatalf("Get: %v", err)
	}
	if read.Content.Coverage == nil || !read.Content.Coverage.FreshnessRefreshFailed {
		t.Errorf("stored coverage = %+v, want the refresh failure recorded", read.Content.Coverage)
	}
	if !strings.Contains(read.NarrativeMd, "could not be refreshed") {
		t.Errorf("stored narrative does not say the refresh failed: %q", read.NarrativeMd)
	}
}
