//go:build integration

// #3251 — the edges of an organisation's private requirements are isolated in
// fw_to_scf_edges itself, not only in the view, and atlas_app cannot create a
// framework or version every tenant sees. Also covers the up and down of
// 20261322000000 against existing rows.

package db_test

import (
	"context"
	"errors"
	"os"
	"slices"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/mgoodric/security-atlas/internal/crosswalktier"
)

const visibleEdges = `SELECT id::text FROM fw_to_scf_edges
                      WHERE id = ANY($1::uuid[]) AND rationale = 'why'`

func TestFwToScfEdgesRLS_PrivateVisibleOnlyToOwner(t *testing.T) {
	f := seedRequirementFixture(t)
	both := []string{f.privateEdge, f.bundledEdge}
	all := slices.Sorted(slices.Values(both))

	for _, tc := range []struct {
		name, tenant string
		want         []string
	}{
		{"owner", f.tenantA, all},
		{"other tenant", f.tenantB, []string{f.bundledEdge}},
		{"no tenant", "", []string{f.bundledEdge}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			appTx(t, tc.tenant, func(ctx context.Context, tx pgx.Tx) {
				if got := visibleIDs(ctx, t, tx, visibleEdges, both...); !slices.Equal(got, tc.want) {
					t.Errorf("got %v, want %v", got, tc.want)
				}
			})
		})
	}
}

func TestFwToScfEdgesRLS_AppRoleCannotChangePrivate(t *testing.T) {
	f := seedRequirementFixture(t)
	const retier = `UPDATE fw_to_scf_edges SET mapping_tier = 'under_review' WHERE id = $1`

	for _, tenant := range []string{f.tenantB, ""} {
		appTx(t, tenant, func(ctx context.Context, tx pgx.Tx) {
			affectsNothing(ctx, t, tx, retier, f.privateEdge)
		})
	}
	// Bundled edges stay writable with no tenant: the tier route sets none.
	for _, tc := range []struct{ tenant, edge string }{{"", f.bundledEdge}, {f.tenantA, f.privateEdge}} {
		appTx(t, tc.tenant, func(ctx context.Context, tx pgx.Tx) {
			tag, err := tx.Exec(ctx, retier, tc.edge)
			if err != nil || tag.RowsAffected() != 1 {
				t.Errorf("tenant %q: retier = %v, %v; want 1 row", tc.tenant, tag, err)
			}
		})
	}
}

func TestCrosswalkTierStore_CannotReachPrivateEdge(t *testing.T) {
	f := seedRequirementFixture(t)
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	store := crosswalktier.NewStore(appPool)
	move := func(edge string) error {
		_, err := store.Transition(ctx, crosswalktier.TransitionInput{
			EdgeID: uuid.MustParse(edge), ToTier: crosswalktier.TierUnderReview, ReviewerID: uuid.New(),
		})
		return err
	}
	if err := move(f.privateEdge); !errors.Is(err, crosswalktier.ErrEdgeNotFound) {
		t.Errorf("private edge: got %v, want ErrEdgeNotFound", err)
	}
	if err := move(f.bundledEdge); err != nil {
		t.Errorf("bundled edge: %v", err)
	}
}

// #3220: a transition row follows its edge, so a private edge's history is its
// organisation's alone.
func TestEdgeTierTransitionsRLS_FollowTheEdge(t *testing.T) {
	f := seedRequirementFixture(t)
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	for _, edge := range []string{f.privateEdge, f.bundledEdge} {
		if _, err := adminPool.Exec(ctx, `
			INSERT INTO fw_to_scf_edge_tier_transitions (edge_id, reviewer_id, from_tier, to_tier, note)
			VALUES ($1, gen_random_uuid(), 'draft', 'under_review', 'why')`, edge); err != nil {
			t.Fatalf("seed transition: %v", err)
		}
	}
	const (
		visible = `SELECT edge_id::text FROM fw_to_scf_edge_tier_transitions
		           WHERE edge_id = ANY($1::uuid[])`
		insert = `INSERT INTO fw_to_scf_edge_tier_transitions (edge_id, reviewer_id, from_tier, to_tier, note)
		          VALUES ($1, gen_random_uuid(), 'draft', 'under_review', 'x')`
	)
	all := slices.Sorted(slices.Values([]string{f.privateEdge, f.bundledEdge}))
	for _, tc := range []struct {
		name, tenant string
		want         []string
	}{
		{"owner", f.tenantA, all},
		{"other tenant", f.tenantB, []string{f.bundledEdge}},
		{"no tenant", "", []string{f.bundledEdge}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			appTx(t, tc.tenant, func(ctx context.Context, tx pgx.Tx) {
				if got := visibleIDs(ctx, t, tx, visible, f.privateEdge, f.bundledEdge); !slices.Equal(got, tc.want) {
					t.Errorf("got %v, want %v", got, tc.want)
				}
				if tc.tenant != f.tenantA {
					refused(ctx, t, tx, "42501", insert, f.privateEdge)
				}
				// The tier route sets no tenant and writes bundled rows.
				if _, err := tx.Exec(ctx, insert, f.bundledEdge); err != nil {
					t.Errorf("bundled transition: %v", err)
				}
			})
		})
	}
}

func TestFrameworksRLS_AppRoleCannotInsertCatalogRows(t *testing.T) {
	f := seedRequirementFixture(t)
	const (
		insertFramework = `INSERT INTO frameworks (id, tenant_id, name, slug, issuer)
		                   VALUES (gen_random_uuid(), $1, 'x', 'x-3251-' || gen_random_uuid(), 'x')`
		insertVersion = `INSERT INTO framework_versions (id, tenant_id, framework_id, version)
		                 VALUES (gen_random_uuid(), $1, $2, 'x-3251')`
	)
	for _, tenant := range []string{f.tenantA, ""} {
		appTx(t, tenant, func(ctx context.Context, tx pgx.Tx) {
			refused(ctx, t, tx, "42501", insertFramework, nil)
			refused(ctx, t, tx, "42501", insertVersion, nil, f.bundledFramework)
			refused(ctx, t, tx, "42501", insertFramework, f.tenantB)
			refused(ctx, t, tx, "42501", insertVersion, f.tenantB, f.privateFramework)
		})
	}
	appTx(t, f.tenantA, func(ctx context.Context, tx pgx.Tx) {
		if _, err := tx.Exec(ctx, insertFramework, f.tenantA); err != nil {
			t.Errorf("own framework: %v", err)
		}
		if _, err := tx.Exec(ctx, insertVersion, f.tenantA, f.privateFramework); err != nil {
			t.Errorf("own version: %v", err)
		}
	})
}

const (
	requirementRLSUp   = "../../migrations/sql/20261322000000_framework_requirements_tenant_rls.sql"
	requirementRLSDown = "../../migrations/sql/20261322000000_framework_requirements_tenant_rls.down.sql"
	edgeRLSUp          = "../../migrations/sql/20261327000000_fw_to_scf_edges_tenant_rls.sql"
	edgeRLSDown        = "../../migrations/sql/20261327000000_fw_to_scf_edges_tenant_rls.down.sql"
)

// The test runs in one atlas_migrate transaction that is rolled back.
func TestFrameworkRequirementsTenantMigration(t *testing.T) {
	f := seedRequirementFixture(t)
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	tx, err := adminPool.Begin(ctx)
	if err != nil {
		t.Fatalf("admin Begin: %v", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()

	apply := func(path string) {
		t.Helper()
		sql, err := os.ReadFile(path)
		if err != nil {
			t.Fatalf("read %s: %v", path, err)
		}
		if _, err := tx.Exec(ctx, string(sql)); err != nil {
			t.Fatalf("apply %s: %v", path, err)
		}
	}
	// hasColumn and owners read as the migrate role, which sees every row.
	hasColumn := func() (ok bool) {
		t.Helper()
		if err := tx.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM information_schema.columns
			WHERE table_name = 'framework_requirements' AND column_name = 'tenant_id')`).Scan(&ok); err != nil {
			t.Fatalf("column: %v", err)
		}
		return ok
	}
	count := func(sql string, ids ...string) (n int) {
		t.Helper()
		if err := tx.QueryRow(ctx, sql, ids).Scan(&n); err != nil {
			t.Fatalf("count: %v", err)
		}
		return n
	}

	apply(edgeRLSDown)
	apply(requirementRLSDown)
	if hasColumn() {
		t.Fatal("down migration left framework_requirements.tenant_id")
	}
	if n := count(`SELECT count(*) FROM framework_requirements WHERE id = ANY($1::uuid[])`,
		f.privateReq, f.bundledReq); n != 2 {
		t.Fatalf("after down: %d requirements, want 2", n)
	}

	apply(requirementRLSUp)
	for id, want := range map[string]string{f.privateReq: f.tenantA, f.bundledReq: ""} {
		var got string
		if err := tx.QueryRow(ctx, `SELECT COALESCE(tenant_id::text, '') FROM framework_requirements WHERE id = $1`,
			id).Scan(&got); err != nil {
			t.Fatalf("tenant of %s: %v", id, err)
		}
		if got != want {
			t.Errorf("after up: requirement %s tenant = %q, want %q", id, got, want)
		}
	}

	apply(edgeRLSUp)
	if _, err := tx.Exec(ctx, `SET LOCAL ROLE atlas_app`); err != nil {
		t.Fatalf("set role: %v", err)
	}
	if _, err := tx.Exec(ctx, `SELECT set_config('app.current_tenant', $1, true)`, f.tenantB); err != nil {
		t.Fatalf("set tenant: %v", err)
	}
	if got := visibleIDs(ctx, t, tx, visibleEdges, f.privateEdge, f.bundledEdge); !slices.Equal(got, []string{f.bundledEdge}) {
		t.Errorf("after up: other tenant sees edges %v, want only the bundled one", got)
	}
}
