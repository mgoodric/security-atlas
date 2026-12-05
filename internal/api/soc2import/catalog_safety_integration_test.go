//go:build integration

package soc2import_test

// #3147: an import must never clobber a stored framework version, and a
// stray framework has one supported way out.

import (
	"context"
	"strings"
	"testing"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/mgoodric/security-atlas/internal/api/soc2import"
	"github.com/mgoodric/security-atlas/internal/dbtest"
)

const safetySlug = "safety-3147"

func safetyCrosswalk(version, releaseDate string, reqs ...soc2import.Requirement) *soc2import.Crosswalk {
	if len(reqs) == 0 {
		reqs = []soc2import.Requirement{{Code: "R-1", Title: "First", Body: "Fixture."}}
	}
	cw := &soc2import.Crosswalk{
		SchemaVersion:     "1",
		FrameworkSlug:     safetySlug,
		FrameworkName:     "Safety fixture (#3147)",
		FrameworkIssuer:   "security-atlas tests",
		FrameworkVersion:  version,
		ReleaseDate:       releaseDate,
		SourceAttribution: "community_draft",
		Source:            "yaml:safety-3147.yaml",
		SCFRelease:        sampleSCFRelease,
		Requirements:      reqs,
	}
	for _, r := range reqs {
		cw.Mappings = append(cw.Mappings, soc2import.Mapping{
			RequirementCode: r.Code, SCFAnchor: "AST-01", RelationshipType: "intersects_with", Strength: 0.7, Rationale: r.Code,
		})
	}
	return cw
}

func safetySetup(t *testing.T) *pgxpool.Pool {
	t.Helper()
	pool := dbtest.NewMigratePool(t)
	resetFrameworkCatalog(t, pool, safetySlug)
	t.Cleanup(func() { resetFrameworkCatalog(t, pool, safetySlug) })
	ensureSCFLoaded(t, pool)
	return pool
}

func versionRow(t *testing.T, pool *pgxpool.Pool, version string) (effectiveFrom, status string) {
	t.Helper()
	err := pool.QueryRow(context.Background(), `
		SELECT coalesce(fv.effective_from::text, 'NULL'), fv.status::text
		FROM framework_versions fv JOIN frameworks f ON f.id = fv.framework_id
		WHERE f.slug = $1 AND f.tenant_id IS NULL AND fv.version = $2`, safetySlug, version).Scan(&effectiveFrom, &status)
	if err != nil {
		t.Fatalf("read version %s: %v", version, err)
	}
	return effectiveFrom, status
}

func latestVersion(t *testing.T, pool *pgxpool.Pool) string {
	t.Helper()
	var v string
	err := pool.QueryRow(context.Background(), `
		SELECT fv.version FROM frameworks f JOIN framework_versions fv ON fv.id = f.latest_version_id
		WHERE f.slug = $1 AND f.tenant_id IS NULL`, safetySlug).Scan(&v)
	if err != nil {
		t.Fatalf("read latest version: %v", err)
	}
	return v
}

// An import with no release date keeps the stored one.
func TestImport_NoReleaseDateKeepsStoredEffectiveFrom(t *testing.T) {
	pool := safetySetup(t)
	ctx := context.Background()
	if _, err := soc2import.Import(ctx, pool, safetyCrosswalk("1", "2020-01-02")); err != nil {
		t.Fatalf("first import: %v", err)
	}
	if _, err := soc2import.Import(ctx, pool, safetyCrosswalk("1", "")); err != nil {
		t.Fatalf("dateless re-import: %v", err)
	}
	if from, _ := versionRow(t, pool, "1"); from != "2020-01-02" {
		t.Fatalf("effective_from after a dateless re-import = %q, want 2020-01-02", from)
	}
	// An explicit new date still wins.
	if _, err := soc2import.Import(ctx, pool, safetyCrosswalk("1", "2021-03-04")); err != nil {
		t.Fatalf("re-import with a date: %v", err)
	}
	if from, _ := versionRow(t, pool, "1"); from != "2021-03-04" {
		t.Fatalf("effective_from after a dated re-import = %q, want 2021-03-04", from)
	}
}

// A malformed release date is refused and nothing is written.
func TestImport_MalformedReleaseDateIsRefused(t *testing.T) {
	pool := safetySetup(t)
	ctx := context.Background()
	if _, err := soc2import.Import(ctx, pool, safetyCrosswalk("1", "2020-01-02")); err != nil {
		t.Fatalf("first import: %v", err)
	}
	for _, bad := range []string{"2020/01/02", "Jan 2 2020", "2020-13-01", "2020-01"} {
		if _, err := soc2import.Import(ctx, pool, safetyCrosswalk("1", bad)); err == nil || !strings.Contains(err.Error(), "YYYY-MM-DD") {
			t.Fatalf("release date %q: err = %v, want a YYYY-MM-DD refusal", bad, err)
		}
	}
	if from, _ := versionRow(t, pool, "1"); from != "2020-01-02" {
		t.Fatalf("effective_from after refused imports = %q, want 2020-01-02", from)
	}
}

// Re-importing a legacy version neither promotes it nor repoints the
// framework's latest version.
func TestImport_ReimportDoesNotPromoteLegacy(t *testing.T) {
	pool := safetySetup(t)
	ctx := context.Background()
	for _, v := range []string{"1", "2"} {
		if _, err := soc2import.Import(ctx, pool, safetyCrosswalk(v, "")); err != nil {
			t.Fatalf("import v%s: %v", v, err)
		}
	}
	if _, st := versionRow(t, pool, "1"); st != "legacy" {
		t.Fatalf("v1 status after v2 = %q, want legacy", st)
	}
	if _, err := soc2import.Import(ctx, pool, safetyCrosswalk("1", "")); err != nil {
		t.Fatalf("re-import v1: %v", err)
	}
	if _, st := versionRow(t, pool, "1"); st != "legacy" {
		t.Fatalf("v1 status after re-import = %q, want legacy", st)
	}
	if _, st := versionRow(t, pool, "2"); st != "current" {
		t.Fatalf("v2 status after v1 re-import = %q, want current", st)
	}
	if got := latestVersion(t, pool); got != "2" {
		t.Fatalf("latest_version after v1 re-import = %q, want 2", got)
	}
}

// A requirement titled with only its code (--allow-code-titles) cannot join
// a version that already exists; a titled one can, and a new version takes
// code-only titles.
func TestImport_CodeTitledRequirementRefusedOnExistingVersion(t *testing.T) {
	pool := safetySetup(t)
	ctx := context.Background()
	if _, err := soc2import.Import(ctx, pool, safetyCrosswalk("1", "")); err != nil {
		t.Fatalf("first import: %v", err)
	}
	codeOnly := soc2import.Requirement{Code: "R-2", Title: "R-2"}
	_, err := soc2import.Import(ctx, pool, safetyCrosswalk("1", "", soc2import.Requirement{Code: "R-1", Title: "First", Body: "Fixture."}, codeOnly))
	if err == nil || !strings.Contains(err.Error(), "--framework-version") {
		t.Fatalf("code-titled requirement on an existing version: err = %v, want a refusal naming --framework-version", err)
	}
	var n int
	if err := pool.QueryRow(ctx, `SELECT count(*) FROM framework_requirements fr JOIN framework_versions fv ON fv.id = fr.framework_version_id JOIN frameworks f ON f.id = fv.framework_id WHERE f.slug = $1 AND fr.code = 'R-2'`, safetySlug).Scan(&n); err != nil || n != 0 {
		t.Fatalf("refused import left %d R-2 rows (err %v)", n, err)
	}
	if _, err := soc2import.Import(ctx, pool, safetyCrosswalk("1", "", soc2import.Requirement{Code: "R-1", Title: "First", Body: "Fixture."}, soc2import.Requirement{Code: "R-2", Title: "Second"})); err != nil {
		t.Fatalf("titled requirement on an existing version: %v", err)
	}
	if _, err := soc2import.Import(ctx, pool, safetyCrosswalk("2", "", codeOnly)); err != nil {
		t.Fatalf("code-titled requirement on a new version: %v", err)
	}
}

func frameworkCount(t *testing.T, pool *pgxpool.Pool) int {
	t.Helper()
	var n int
	if err := pool.QueryRow(context.Background(), `SELECT count(*) FROM frameworks WHERE slug = $1 AND tenant_id IS NULL`, safetySlug).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

func TestDeleteFramework_DryRunThenDelete(t *testing.T) {
	pool := safetySetup(t)
	ctx := context.Background()
	if _, err := soc2import.Import(ctx, pool, safetyCrosswalk("1", "")); err != nil {
		t.Fatal(err)
	}
	plan, err := soc2import.DeleteFramework(ctx, pool, safetySlug, soc2import.DeleteFrameworkOptions{})
	if err != nil {
		t.Fatalf("dry run: %v", err)
	}
	if plan.Deleted || plan.Versions != 1 || plan.Requirements != 1 || plan.Edges != 1 {
		t.Fatalf("dry-run plan = %+v, want 1 version, 1 requirement, 1 edge, not deleted", plan)
	}
	if frameworkCount(t, pool) != 1 {
		t.Fatal("a dry run removed the framework")
	}
	plan, err = soc2import.DeleteFramework(ctx, pool, safetySlug, soc2import.DeleteFrameworkOptions{Execute: true})
	if err != nil || !plan.Deleted {
		t.Fatalf("delete: plan %+v, err %v", plan, err)
	}
	var left int
	if err := pool.QueryRow(ctx, `SELECT (SELECT count(*) FROM frameworks WHERE slug = $1) + (SELECT count(*) FROM framework_versions WHERE framework_id IN (SELECT id FROM frameworks WHERE slug = $1)) + (SELECT count(*) FROM framework_requirements WHERE code = 'R-1' AND framework_version_id NOT IN (SELECT id FROM framework_versions))`, safetySlug).Scan(&left); err != nil || left != 0 {
		t.Fatalf("rows left after delete: %d (err %v)", left, err)
	}
	var edges int
	if err := pool.QueryRow(ctx, `SELECT count(*) FROM fw_to_scf_edges WHERE framework_requirement_id NOT IN (SELECT id FROM framework_requirements)`).Scan(&edges); err != nil || edges != 0 {
		t.Fatalf("orphan edges after delete: %d (err %v)", edges, err)
	}
	if _, err := soc2import.DeleteFramework(ctx, pool, safetySlug, soc2import.DeleteFrameworkOptions{Execute: true}); err == nil || !strings.Contains(err.Error(), "no global framework") {
		t.Fatalf("second delete: err = %v, want a not-found refusal", err)
	}
}

func TestDeleteFramework_RefusesAnSCFCatalog(t *testing.T) {
	pool := dbtest.NewMigratePool(t)
	ensureSCFLoaded(t, pool)
	var slug string
	if err := pool.QueryRow(context.Background(), `
		SELECT f.slug FROM frameworks f JOIN framework_versions fv ON fv.framework_id = f.id
		JOIN scf_anchors a ON a.framework_version_id = fv.id
		WHERE f.tenant_id IS NULL LIMIT 1`).Scan(&slug); err != nil {
		t.Fatal(err)
	}
	if _, err := soc2import.DeleteFramework(context.Background(), pool, slug, soc2import.DeleteFrameworkOptions{Execute: true}); err == nil {
		t.Fatalf("delete of SCF-anchor-owning framework %q was not refused", slug)
	}
	var n int
	if err := pool.QueryRow(context.Background(), `SELECT count(*) FROM scf_anchors`).Scan(&n); err != nil || n == 0 {
		t.Fatalf("scf_anchors after a refused delete: %d (err %v)", n, err)
	}
}

// A tenant framework scope on the stray refuses the delete with a readable
// message (atlas_migrate bypasses RLS, so the count sees every tenant); the
// opt-in removes it, and an audit period never goes.
func TestDeleteFramework_TenantReferences(t *testing.T) {
	pool := safetySetup(t)
	ctx := context.Background()
	if _, err := soc2import.Import(ctx, pool, safetyCrosswalk("1", "")); err != nil {
		t.Fatal(err)
	}
	tenant := dbtest.SeedTenant(t, pool, "audit_periods", "framework_scopes")
	var versionID string
	if err := pool.QueryRow(ctx, `SELECT fv.id::text FROM framework_versions fv JOIN frameworks f ON f.id = fv.framework_id WHERE f.slug = $1 AND f.tenant_id IS NULL`, safetySlug).Scan(&versionID); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, `INSERT INTO framework_scopes (id, tenant_id, framework_version_id, name, state, predicate, predicate_hash) VALUES ($1, $2, $3, 'stray scope', 'draft', '{"op":"true"}'::jsonb, 'h')`,
		uuid.NewString(), tenant, versionID); err != nil {
		t.Fatalf("seed framework_scope: %v", err)
	}

	_, err := soc2import.DeleteFramework(ctx, pool, safetySlug, soc2import.DeleteFrameworkOptions{Execute: true})
	if err == nil || !strings.Contains(err.Error(), "framework_scopes.framework_version_id: 1") || !strings.Contains(err.Error(), "--delete-tenant-data") {
		t.Fatalf("delete with a tenant scope: err = %v, want a refusal naming the scope count and --delete-tenant-data", err)
	}
	if frameworkCount(t, pool) != 1 {
		t.Fatal("a refused delete removed the framework")
	}

	periodID := uuid.NewString()
	if _, err := pool.Exec(ctx, `INSERT INTO audit_periods (id, tenant_id, name, framework_version_id, period_start, period_end, created_by) VALUES ($1, $2, 'p', $3, '2025-01-01', '2025-12-31', 'test')`,
		periodID, tenant, versionID); err != nil {
		t.Fatalf("seed audit_period: %v", err)
	}
	_, err = soc2import.DeleteFramework(ctx, pool, safetySlug, soc2import.DeleteFrameworkOptions{Execute: true, DeleteTenantData: true})
	if err == nil || !strings.Contains(err.Error(), "audit_periods.framework_version_id: 1") {
		t.Fatalf("delete with an audit period: err = %v, want an audit_periods refusal even with --delete-tenant-data", err)
	}
	if err := dbtest.DeleteAuditPeriods(ctx, pool, `id = $1`, periodID); err != nil {
		t.Fatal(err)
	}

	plan, err := soc2import.DeleteFramework(ctx, pool, safetySlug, soc2import.DeleteFrameworkOptions{Execute: true, DeleteTenantData: true})
	if err != nil || !plan.Deleted {
		t.Fatalf("delete with --delete-tenant-data: plan %+v, err %v", plan, err)
	}
	var scopes int
	if err := pool.QueryRow(ctx, `SELECT count(*) FROM framework_scopes WHERE tenant_id = $1`, tenant).Scan(&scopes); err != nil || scopes != 0 {
		t.Fatalf("scopes after delete: %d (err %v)", scopes, err)
	}
}
