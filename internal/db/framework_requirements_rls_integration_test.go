//go:build integration

// #3218 — requirements of organisation-owned frameworks are visible only to
// that organisation, enforced by the database (invariant 6). Asserts against a
// live Postgres:
//
//  1. Tenant A's private requirements, and their edges through
//     effective_fw_to_scf_edges, are invisible to tenant B and with no tenant.
//  2. They cannot be changed by B or with no tenant, and bundled requirements
//     cannot be changed by anyone as atlas_app: not directly, and not by
//     deleting or re-tenanting the framework or version above them.
//  3. A requirement cannot belong to a different tenant than its version.

package db_test

import (
	"context"
	"errors"
	"slices"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/mgoodric/security-atlas/internal/tenancy"
)

type reqFixture struct {
	tenantA, tenantB string

	privateFramework, privateVersion, privateReq, privateEdge string
	bundledFramework, bundledVersion, bundledReq, bundledEdge string
}

func seedRequirementFixture(t *testing.T) reqFixture {
	t.Helper()
	if adminPool == nil {
		t.Skip("DATABASE_URL not set")
	}
	f := reqFixture{
		tenantA: uuid.NewString(), tenantB: uuid.NewString(),
		privateFramework: uuid.NewString(), privateVersion: uuid.NewString(),
		privateReq: uuid.NewString(), privateEdge: uuid.NewString(),
		bundledFramework: uuid.NewString(), bundledVersion: uuid.NewString(),
		bundledReq: uuid.NewString(), bundledEdge: uuid.NewString(),
	}
	scfFramework, scfVersion, anchor := uuid.NewString(), uuid.NewString(), uuid.NewString()

	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	exec := func(sql string, args ...any) {
		t.Helper()
		if _, err := adminPool.Exec(ctx, sql, args...); err != nil {
			t.Fatalf("seed: %v\n%s", err, sql)
		}
	}
	t.Cleanup(func() {
		c, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer cancel()
		// An active overlay edge blocks the requirement delete (#2240).
		if _, err := adminPool.Exec(c, `DELETE FROM fw_to_scf_overlay_edges WHERE tenant_id = $1`, f.tenantA); err != nil {
			t.Errorf("cleanup: %v", err)
		}
		if _, err := adminPool.Exec(c, `DELETE FROM frameworks WHERE id = ANY($1::uuid[])`,
			[]string{f.privateFramework, f.bundledFramework, scfFramework}); err != nil {
			t.Errorf("cleanup: %v", err)
		}
	})

	for _, fw := range []struct {
		framework, version string
		tenant             any
	}{
		{f.privateFramework, f.privateVersion, f.tenantA},
		{f.bundledFramework, f.bundledVersion, nil},
		{scfFramework, scfVersion, nil},
	} {
		exec(`INSERT INTO frameworks (id, tenant_id, name, slug, issuer)
		      VALUES ($1, $2, 'rls-3218', $3, 'test')`, fw.framework, fw.tenant, "rls-3218-"+fw.framework)
		// 'legacy' so the fixture never becomes a current catalog version.
		exec(`INSERT INTO framework_versions (id, tenant_id, framework_id, version, status)
		      VALUES ($1, $2, $3, '1', 'legacy')`, fw.version, fw.tenant, fw.framework)
	}
	exec(`INSERT INTO scf_anchors (id, framework_version_id, scf_id, family, title)
	      VALUES ($1, $2, 'RLS-01', 'RLS', 'rls anchor')`, anchor, scfVersion)
	exec(`INSERT INTO framework_requirements (id, tenant_id, framework_version_id, code, title)
	      VALUES ($1, $2, $3, 'P-1', 'private')`, f.privateReq, f.tenantA, f.privateVersion)
	exec(`INSERT INTO framework_requirements (id, framework_version_id, code, title)
	      VALUES ($1, $2, 'B-1', 'bundled')`, f.bundledReq, f.bundledVersion)
	for edge, req := range map[string]string{f.privateEdge: f.privateReq, f.bundledEdge: f.bundledReq} {
		exec(`INSERT INTO fw_to_scf_edges
		        (id, framework_requirement_id, scf_anchor_id, relationship_type, strength, source_attribution, rationale)
		      VALUES ($1, $2, $3, 'equal', 1, 'org_internal', 'why')`, edge, req, anchor)
	}
	exec(`INSERT INTO fw_to_scf_overlay_edges
	        (tenant_id, framework_requirement_id, scf_anchor_id, relationship_type, strength, rationale, source_ref, created_by)
	      SELECT $1, $2, id, 'equal', 1, 'org mapping', 'ref', 'test' FROM scf_anchors WHERE id = $3`,
		f.tenantA, f.bundledReq, anchor)
	return f
}

// visibleIDs returns which of ids the query returns under tx.
func visibleIDs(ctx context.Context, t *testing.T, tx pgx.Tx, sql string, ids ...string) []string {
	t.Helper()
	rows, err := tx.Query(ctx, sql, ids)
	if err != nil {
		t.Fatalf("query: %v\n%s", err, sql)
	}
	got, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		t.Fatalf("collect: %v", err)
	}
	slices.Sort(got)
	return got
}

// appTx runs fn as atlas_app in a rolled-back transaction, with tenant set
// unless it is empty.
func appTx(t *testing.T, tenant string, fn func(context.Context, pgx.Tx)) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	tx, err := appPool.Begin(ctx)
	if err != nil {
		t.Fatalf("Begin: %v", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	if tenant != "" {
		tctx, err := tenancy.WithTenant(ctx, tenant)
		if err != nil {
			t.Fatalf("WithTenant: %v", err)
		}
		if err := tenancy.ApplyTenant(tctx, tx); err != nil {
			t.Fatalf("ApplyTenant: %v", err)
		}
	}
	fn(ctx, tx)
}

// refused runs sql under a savepoint and requires it to fail with code.
func refused(ctx context.Context, t *testing.T, tx pgx.Tx, code, sql string, args ...any) {
	t.Helper()
	sp, err := tx.Begin(ctx)
	if err != nil {
		t.Fatalf("savepoint: %v", err)
	}
	defer func() { _ = sp.Rollback(ctx) }()
	_, err = sp.Exec(ctx, sql, args...)
	var pgErr *pgconn.PgError
	if !errors.As(err, &pgErr) || pgErr.Code != code {
		t.Errorf("want SQLSTATE %s, got %v\n%s", code, err, sql)
	}
}

func affectsNothing(ctx context.Context, t *testing.T, tx pgx.Tx, sql string, args ...any) {
	t.Helper()
	tag, err := tx.Exec(ctx, sql, args...)
	if err != nil {
		t.Errorf("exec: %v\n%s", err, sql)
		return
	}
	if n := tag.RowsAffected(); n != 0 {
		t.Errorf("affected %d row(s), want 0\n%s", n, sql)
	}
}

const (
	visibleReqs = `SELECT id::text FROM framework_requirements WHERE id = ANY($1::uuid[])`
	// Catalog and overlay arms of the view, without joining requirements.
	visibleViewReqs = `SELECT DISTINCT framework_requirement_id::text FROM effective_fw_to_scf_edges
	                   WHERE framework_requirement_id = ANY($1::uuid[])`
	visibleOverlayReqs = `SELECT r.id::text FROM fw_to_scf_overlay_edges o
	                      JOIN framework_requirements r ON r.id = o.framework_requirement_id
	                      WHERE r.id = ANY($1::uuid[])`
	// The join coverage queries make.
	visibleCoverage = `SELECT DISTINCT r.id::text
	                   FROM framework_versions v
	                   JOIN framework_requirements r ON r.framework_version_id = v.id
	                   JOIN effective_fw_to_scf_edges e ON e.framework_requirement_id = r.id
	                   WHERE r.id = ANY($1::uuid[])`
)

func TestFrameworkRequirementsRLS_PrivateVisibleOnlyToOwner(t *testing.T) {
	f := seedRequirementFixture(t)
	both := []string{f.privateReq, f.bundledReq}
	all := slices.Sorted(slices.Values(both))

	for _, tc := range []struct {
		name, tenant string
		want         []string
		overlay      []string
	}{
		{"owner", f.tenantA, all, []string{f.bundledReq}},
		{"other tenant", f.tenantB, []string{f.bundledReq}, []string{}},
		{"no tenant", "", []string{f.bundledReq}, []string{}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			appTx(t, tc.tenant, func(ctx context.Context, tx pgx.Tx) {
				for name, sql := range map[string]string{
					"table": visibleReqs, "view": visibleViewReqs, "coverage": visibleCoverage,
				} {
					if got := visibleIDs(ctx, t, tx, sql, both...); !slices.Equal(got, tc.want) {
						t.Errorf("%s: got %v, want %v", name, got, tc.want)
					}
				}
				if got := visibleIDs(ctx, t, tx, visibleOverlayReqs, both...); !slices.Equal(got, tc.overlay) {
					t.Errorf("overlay mappings: got %v, want %v", got, tc.overlay)
				}
			})
		})
	}
}

func TestFrameworkRequirementsRLS_AppRoleCannotChange(t *testing.T) {
	f := seedRequirementFixture(t)

	// atlas_app holds SELECT only.
	for _, tenant := range []string{f.tenantA, f.tenantB, ""} {
		appTx(t, tenant, func(ctx context.Context, tx pgx.Tx) {
			for _, id := range []string{f.privateReq, f.bundledReq} {
				refused(ctx, t, tx, "42501", `UPDATE framework_requirements SET title = 'x' WHERE id = $1`, id)
				refused(ctx, t, tx, "42501", `DELETE FROM framework_requirements WHERE id = $1`, id)
			}
		})
	}

	// The parents: a delete would cascade to the requirements, and a
	// re-tenant or re-parent would make a bundled row deletable.
	for _, tenant := range []string{f.tenantA, f.tenantB, ""} {
		appTx(t, tenant, func(ctx context.Context, tx pgx.Tx) {
			affectsNothing(ctx, t, tx, `DELETE FROM framework_versions WHERE id = $1`, f.bundledVersion)
			affectsNothing(ctx, t, tx, `DELETE FROM frameworks WHERE id = $1`, f.bundledFramework)
			if tenant != f.tenantA {
				affectsNothing(ctx, t, tx, `DELETE FROM framework_versions WHERE id = $1`, f.privateVersion)
				affectsNothing(ctx, t, tx, `DELETE FROM frameworks WHERE id = $1`, f.privateFramework)
			}
			refused(ctx, t, tx, "42501", `UPDATE framework_versions SET tenant_id = $1 WHERE id = $2`, f.tenantB, f.bundledVersion)
			refused(ctx, t, tx, "42501", `UPDATE framework_versions SET framework_id = $1 WHERE id = $2`, f.privateFramework, f.bundledVersion)
			refused(ctx, t, tx, "42501", `UPDATE frameworks SET tenant_id = $1 WHERE id = $2`, f.tenantB, f.bundledFramework)
		})
	}
}

// The grants above refuse before RLS is consulted, so grant the writes inside
// a rolled-back transaction and check the policies on their own.
func TestFrameworkRequirementsRLS_PoliciesHoldWithWriteGrants(t *testing.T) {
	f := seedRequirementFixture(t)
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()

	for _, tenant := range []string{f.tenantB, ""} {
		func() {
			tx, err := adminPool.Begin(ctx)
			if err != nil {
				t.Fatalf("Begin: %v", err)
			}
			defer func() { _ = tx.Rollback(ctx) }()
			if _, err := tx.Exec(ctx, `GRANT INSERT, UPDATE, DELETE ON framework_requirements TO atlas_app`); err != nil {
				t.Fatalf("grant: %v", err)
			}
			if _, err := tx.Exec(ctx, `SET LOCAL ROLE atlas_app`); err != nil {
				t.Fatalf("set role: %v", err)
			}
			if _, err := tx.Exec(ctx, `SELECT set_config('app.current_tenant', $1, true)`, tenant); err != nil {
				t.Fatalf("set tenant: %v", err)
			}
			for _, id := range []string{f.privateReq, f.bundledReq} {
				affectsNothing(ctx, t, tx, `UPDATE framework_requirements SET title = 'x' WHERE id = $1`, id)
				affectsNothing(ctx, t, tx, `DELETE FROM framework_requirements WHERE id = $1`, id)
			}
			insert := `INSERT INTO framework_requirements (id, tenant_id, framework_version_id, code, title)
			           VALUES (gen_random_uuid(), $1, $2, 'X-1', 'x')`
			refused(ctx, t, tx, "42501", insert, f.tenantA, f.privateVersion)
			refused(ctx, t, tx, "42501", insert, nil, f.bundledVersion)
		}()
	}
}

func TestFrameworkRequirementsRLS_TenantMustMatchVersion(t *testing.T) {
	f := seedRequirementFixture(t)
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	tx, err := adminPool.Begin(ctx)
	if err != nil {
		t.Fatalf("Begin: %v", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()

	// The owner role bypasses RLS, so these are refused by the triggers.
	insert := `INSERT INTO framework_requirements (id, tenant_id, framework_version_id, code, title)
	           VALUES (gen_random_uuid(), $1, $2, 'X-1', 'x')`
	refused(ctx, t, tx, "23514", insert, nil, f.privateVersion)
	refused(ctx, t, tx, "23514", insert, f.tenantB, f.privateVersion)
	refused(ctx, t, tx, "23514", insert, f.tenantA, f.bundledVersion)
	refused(ctx, t, tx, "23514", `UPDATE framework_requirements SET framework_version_id = $1 WHERE id = $2`,
		f.bundledVersion, f.privateReq)
	refused(ctx, t, tx, "23514", `UPDATE framework_versions SET tenant_id = $1 WHERE id = $2`, f.tenantB, f.privateVersion)
	refused(ctx, t, tx, "23514", `UPDATE framework_versions SET tenant_id = NULL WHERE id = $1`, f.privateVersion)
	refused(ctx, t, tx, "23514", `UPDATE framework_versions SET tenant_id = $1 WHERE id = $2`, f.tenantA, f.bundledVersion)
}
