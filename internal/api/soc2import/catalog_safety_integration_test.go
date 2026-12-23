//go:build integration

package soc2import_test

// #3147: an import must never clobber a stored framework version, and a
// stray framework has one supported way out.

import (
	"context"
	"errors"
	"sort"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/mgoodric/security-atlas/internal/api/soc2import"
	"github.com/mgoodric/security-atlas/internal/dbtest"
	"github.com/mgoodric/security-atlas/internal/frameworkversion"
	"github.com/mgoodric/security-atlas/internal/tenantpurge"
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

func planTable(p frameworkversion.DeletePlan, table string) (rows, tenantRows int64, ok bool) {
	for _, t := range p.Plan.Tables {
		if t.Table == table {
			return t.Rows, t.TenantRows, true
		}
	}
	return 0, 0, false
}

// anyDigest is a confirmation that matches no plan, for a refusal that must
// come before the confirmation is read.
const anyDigest = "0-000000000000"

func deleteAll(ctx context.Context, pool *pgxpool.Pool, confirm string) (frameworkversion.DeletePlan, error) {
	return frameworkversion.DeleteFramework(ctx, pool, safetySlug, frameworkversion.DeleteOptions{
		Execute: true, ConfirmDigest: confirm, DeleteTenantData: true, OSUser: "test",
	})
}

func TestDeleteFramework_DryRunThenConfirmedDelete(t *testing.T) {
	pool := safetySetup(t)
	ctx := context.Background()
	if _, err := soc2import.Import(ctx, pool, safetyCrosswalk("1", "")); err != nil {
		t.Fatal(err)
	}
	plan, err := frameworkversion.DeleteFramework(ctx, pool, safetySlug, frameworkversion.DeleteOptions{})
	if err != nil || plan.Deleted {
		t.Fatalf("dry run: plan %+v, err %v", plan, err)
	}
	for table, want := range map[string]int64{"frameworks": 1, "framework_versions": 1, "framework_requirements": 1, "fw_to_scf_edges": 1} {
		if rows, _, ok := planTable(plan, table); !ok || rows != want {
			t.Fatalf("dry-run plan: %s rows = %d (listed %v), want %d; plan %+v", table, rows, ok, want, plan.Plan.Tables)
		}
	}
	if frameworkCount(t, pool) != 1 {
		t.Fatal("a dry run removed the framework")
	}

	if _, err := deleteAll(ctx, pool, plan.Digest+"x"); !errors.Is(err, frameworkversion.ErrDeleteNotConfirmed) {
		t.Fatalf("wrong confirmation: err = %v, want ErrDeleteNotConfirmed", err)
	}
	if frameworkCount(t, pool) != 1 {
		t.Fatal("an unconfirmed delete removed the framework")
	}

	done, err := deleteAll(ctx, pool, plan.Digest)
	if err != nil || !done.Deleted {
		t.Fatalf("delete: plan %+v, err %v", done, err)
	}
	var left int
	if err := pool.QueryRow(ctx, `SELECT (SELECT count(*) FROM frameworks WHERE slug = $1)
		+ (SELECT count(*) FROM framework_versions WHERE framework_id IN (SELECT id FROM frameworks WHERE slug = $1))`, safetySlug).Scan(&left); err != nil || left != 0 {
		t.Fatalf("rows left after delete: %d (err %v)", left, err)
	}
	var kind, subject string
	var total int64
	if err := pool.QueryRow(ctx, `SELECT kind, subject, total_rows FROM tenant_data_purges WHERE id = $1`, done.AuditID).Scan(&kind, &subject, &total); err != nil {
		t.Fatalf("purge record: %v", err)
	}
	if kind != "framework_delete" || subject != safetySlug || total != done.Plan.Total() {
		t.Fatalf("purge record = %q %q %d, want framework_delete %q %d", kind, subject, total, safetySlug, done.Plan.Total())
	}
	if _, err := frameworkversion.DeleteFramework(ctx, pool, safetySlug, frameworkversion.DeleteOptions{}); err == nil || !strings.Contains(err.Error(), "no global framework") {
		t.Fatalf("delete of a missing framework: err = %v, want a not-found refusal", err)
	}
}

// A framework whose version owns SCF anchors is refused whatever its slug;
// the cascade would wipe every crosswalk and control binding.
func TestDeleteFramework_RefusesAFrameworkOwningSCFAnchors(t *testing.T) {
	pool := safetySetup(t)
	ctx := context.Background()
	if _, err := soc2import.Import(ctx, pool, safetyCrosswalk("1", "")); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, `
		INSERT INTO scf_anchors (id, framework_version_id, scf_id, family, title)
		SELECT $2::uuid, fv.id, 'ZZZ-01', 'ZZZ', 'fixture anchor'
		FROM framework_versions fv JOIN frameworks f ON f.id = fv.framework_id
		WHERE f.slug = $1 AND f.tenant_id IS NULL`, safetySlug, uuid.NewString()); err != nil {
		t.Fatalf("seed anchor: %v", err)
	}
	if _, err := deleteAll(ctx, pool, anyDigest); err == nil || !strings.Contains(err.Error(), "owns 1 SCF anchors") {
		t.Fatalf("err = %v, want the SCF-anchor refusal", err)
	}
	if frameworkCount(t, pool) != 1 {
		t.Fatal("a refused delete removed the framework")
	}
}

// strayIDs is the ids a referencer seed needs.
type strayIDs struct {
	tenant, versionID, versionID2, requirementID, edgeID, sampleAnchorID, sampleVersionID string
}

func seedStray(t *testing.T, pool *pgxpool.Pool) strayIDs {
	t.Helper()
	ctx := context.Background()
	for _, v := range []string{"1", "2"} {
		if _, err := soc2import.Import(ctx, pool, safetyCrosswalk(v, "")); err != nil {
			t.Fatalf("import v%s: %v", v, err)
		}
	}
	ids := strayIDs{tenant: dbtest.SeedTenant(t, pool,
		"scf_overlay_remap_decisions", "scf_overlay_remap_proposals", "fw_to_scf_overlay_edges",
		"framework_scope_applicability", "csf_profiles", "csf_tier_ratings", "framework_posture_targets",
		"control_import_batches", "framework_scopes", "audit_periods")}
	t.Cleanup(func() {
		_, _ = pool.Exec(context.Background(), `DELETE FROM fw_to_scf_overlay_edge_audit_log WHERE tenant_id = $1`, ids.tenant)
	})
	scan := func(dst *string, q string, args ...any) {
		t.Helper()
		if err := pool.QueryRow(ctx, q, args...).Scan(dst); err != nil {
			t.Fatalf("%s: %v", q, err)
		}
	}
	scan(&ids.versionID, `SELECT fv.id::text FROM framework_versions fv JOIN frameworks f ON f.id = fv.framework_id WHERE f.slug = $1 AND fv.version = '1'`, safetySlug)
	scan(&ids.versionID2, `SELECT fv.id::text FROM framework_versions fv JOIN frameworks f ON f.id = fv.framework_id WHERE f.slug = $1 AND fv.version = '2'`, safetySlug)
	scan(&ids.requirementID, `SELECT fr.id::text FROM framework_requirements fr WHERE fr.framework_version_id = $1::uuid AND fr.code = 'R-1'`, ids.versionID)
	scan(&ids.edgeID, `SELECT e.id::text FROM fw_to_scf_edges e WHERE e.framework_requirement_id = $1::uuid`, ids.requirementID)
	scan(&ids.sampleAnchorID, `SELECT a.id::text FROM scf_anchors a WHERE a.scf_id = 'AST-01' LIMIT 1`)
	scan(&ids.sampleVersionID, `SELECT a.framework_version_id::text FROM scf_anchors a WHERE a.id = $1::uuid`, ids.sampleAnchorID)
	return ids
}

func mustExec(t *testing.T, pool *pgxpool.Pool, sql string, args ...any) {
	t.Helper()
	if _, err := pool.Exec(context.Background(), sql, args...); err != nil {
		t.Fatalf("seed: %v\n%s", err, sql)
	}
}

// Every table that foreign-keys into the stray, directly or through another
// cascade, shows in the dry run with its row count. A table the delete would
// remove silently is the failure this guards: the list is computed from
// pg_constraint, and each path below has a row on it.
func TestDeleteFramework_PlanCoversEveryReferencer(t *testing.T) {
	pool := safetySetup(t)
	ctx := context.Background()
	ids := seedStray(t, pool)

	scopeID := uuid.NewString()
	mustExec(t, pool, `INSERT INTO framework_scopes (id, tenant_id, framework_version_id, name, state, predicate, predicate_hash) VALUES ($1, $2, $3, 'stray scope', 'draft', '{"op":"true"}'::jsonb, 'h')`, scopeID, ids.tenant, ids.versionID)
	mustExec(t, pool, `INSERT INTO framework_scope_applicability (tenant_id, framework_scope_id, framework_requirement_id, decision, updated_by) VALUES ($1, $2, $3, 'applicable', 'test')`, ids.tenant, scopeID, ids.requirementID)
	mustExec(t, pool, `INSERT INTO framework_posture_targets (tenant_id, framework_version_id, target_value, warning_threshold, critical_threshold, direction, updated_by) VALUES ($1, $2, 90, 80, 70, 'higher_is_better', 'test')`, ids.tenant, ids.versionID)
	mustExec(t, pool, `INSERT INTO csf_tier_ratings (id, tenant_id, framework_version_id, tier, rated_by) VALUES ($1, $2, $3, (enum_range(NULL::csf_tier))[1], 'test')`, uuid.NewString(), ids.tenant, ids.versionID)
	profileID := uuid.NewString()
	mustExec(t, pool, `INSERT INTO csf_profiles (id, tenant_id, framework_version_id, kind, created_by) VALUES ($1, $2, $3, (enum_range(NULL::csf_profile_kind))[1], 'test')`, profileID, ids.tenant, ids.versionID)
	mustExec(t, pool, `INSERT INTO csf_profile_selections (id, tenant_id, csf_profile_id, framework_requirement_id) VALUES ($1, $2, $3, $4)`, uuid.NewString(), ids.tenant, profileID, ids.requirementID)
	mustExec(t, pool, `INSERT INTO control_import_batches (tenant_id, framework_slug, framework_version_id, framework_version, source_filename, source_format, scf_framework_version_id) VALUES ($1, $2, $3, '1', 'f.csv', 'csv', $4)`, ids.tenant, safetySlug, ids.versionID, ids.versionID2)
	mustExec(t, pool, `INSERT INTO framework_version_migrations (framework_id, from_version_id, to_version_id, requirement_code, match_kind, from_requirement_id)
		SELECT f.id, $1::uuid, $2::uuid, 'R-1', 'removed', $4::uuid FROM frameworks f WHERE f.slug = $3 AND f.tenant_id IS NULL`, ids.versionID, ids.versionID2, safetySlug, ids.requirementID)
	mustExec(t, pool, `INSERT INTO fw_to_scf_edge_tier_transitions (edge_id, reviewer_id, from_tier, to_tier) VALUES ($1, $2, (enum_range(NULL::crosswalk_mapping_tier))[1], (enum_range(NULL::crosswalk_mapping_tier))[2])`, ids.edgeID, uuid.NewString())
	proposalID := uuid.NewString()
	mustExec(t, pool, `INSERT INTO scf_edge_remap_proposals (id, edge_id, legacy_anchor_id, legacy_scf_id, legacy_release, target_framework_version_id, target_release, class) VALUES ($1, $2, $3, 'AST-01', 'old', $4, 'new', 'no_successor')`, proposalID, ids.edgeID, ids.sampleAnchorID, ids.sampleVersionID)
	mustExec(t, pool, `INSERT INTO scf_edge_remap_decisions (proposal_id, decision, legacy_edge_id, legacy_anchor_id, legacy_scf_id, legacy_release, decided_by) VALUES ($1, 'rejected', $2, $3, 'AST-01', 'old', 'test')`, proposalID, ids.edgeID, ids.sampleAnchorID)
	overlayID := uuid.NewString()
	mustExec(t, pool, `INSERT INTO fw_to_scf_overlay_edges (id, tenant_id, framework_requirement_id, scf_anchor_id, relationship_type, strength, rationale, source_ref, status, created_by, retirement_reason, retired_by, retired_at)
		VALUES ($1, $2, $3, $4, 'intersects_with', 0.5, 'fixture', 'fixture', 'retired', 'test', 'fixture', 'test', now())`, overlayID, ids.tenant, ids.requirementID, ids.sampleAnchorID)
	mustExec(t, pool, `INSERT INTO scf_overlay_remap_proposals (id, tenant_id, overlay_edge_id, legacy_anchor_id, legacy_scf_id, legacy_release, target_framework_version_id, target_release, class) VALUES ($1, $2, $3, $4, 'AST-01', 'old', $5, 'new', 'no_successor')`, uuid.NewString(), ids.tenant, overlayID, ids.sampleAnchorID, ids.sampleVersionID)

	plan, err := frameworkversion.DeleteFramework(ctx, pool, safetySlug, frameworkversion.DeleteOptions{DeleteTenantData: true})
	// Which seeded tables are ledgers is the database's classification, not
	// this test's; whether the plan refuses is checked below. The plan must
	// list every one either way.
	if err != nil && len(plan.Plan.Tables) == 0 {
		t.Fatalf("dry run: %v", err)
	}
	// Exact counts: the first draft counted some by the wrong column.
	for table, want := range map[string]int64{
		"frameworks": 1, "framework_versions": 2, "framework_requirements": 2, "fw_to_scf_edges": 2,
		"framework_scopes": 1, "framework_scope_applicability": 1, "framework_posture_targets": 1,
		"csf_tier_ratings": 1, "csf_profiles": 1, "csf_profile_selections": 1, "control_import_batches": 1,
		"framework_version_migrations": 1, "fw_to_scf_edge_tier_transitions": 1,
		"scf_edge_remap_proposals": 1, "scf_edge_remap_decisions": 1,
		"fw_to_scf_overlay_edges": 1, "scf_overlay_remap_proposals": 1,
	} {
		if rows, _, ok := planTable(plan, table); !ok || rows != want {
			t.Errorf("plan: %s rows = %d (listed %v), want exactly %d; plan: %+v", table, rows, ok, want, plan.Plan.Tables)
		}
	}
	// Which of them refuse the delete. This pins the classification the
	// database makes today, so a table that turns into a ledger (or stops
	// being one) shows up here instead of in an operator's refusal.
	var blockers []string
	for _, b := range plan.Plan.Blockers() {
		blockers = append(blockers, b.Table)
	}
	sort.Strings(blockers)
	if got := strings.Join(blockers, ","); got != wantRefereeBlockers {
		t.Errorf("blocker tables = %s, want %s", got, wantRefereeBlockers)
	}
	if err == nil {
		t.Error("the dry run did not refuse, though the plan has blockers")
	}
	if frameworkCount(t, pool) != 1 {
		t.Fatal("a dry run removed the framework")
	}
}

// wantRefereeBlockers is the tables, among those TestDeleteFramework_PlanCoversEveryReferencer
// seeds, whose tenant rows the delete refuses to touch.
const wantRefereeBlockers = "framework_posture_targets,scf_overlay_remap_proposals"

// A tenant audit period (a frozen period's delete guard refuses every role)
// blocks the delete however the caller consents.
func TestDeleteFramework_AuditPeriodBlocksEvenWithConsent(t *testing.T) {
	pool := safetySetup(t)
	ctx := context.Background()
	ids := seedStray(t, pool)
	periodID := uuid.NewString()
	mustExec(t, pool, `INSERT INTO audit_periods (id, tenant_id, name, framework_version_id, period_start, period_end, created_by) VALUES ($1, $2, 'p', $3, '2025-01-01', '2025-12-31', 'test')`, periodID, ids.tenant, ids.versionID)

	plan, err := deleteAll(ctx, pool, anyDigest)
	if err == nil || !strings.Contains(err.Error(), "audit_periods") || !strings.Contains(err.Error(), "never deleted from") {
		t.Fatalf("err = %v, want an audit_periods refusal", err)
	}
	if len(plan.Plan.Blockers()) == 0 {
		t.Fatalf("plan lists no blockers: %+v", plan.Plan.Tables)
	}
	if frameworkCount(t, pool) != 1 {
		t.Fatal("a refused delete removed the framework")
	}
}

// Tenant rows in a table the app role can delete from need the explicit
// consent; with it they go, and the plan said so first.
func TestDeleteFramework_TenantRowsNeedConsent(t *testing.T) {
	pool := safetySetup(t)
	ctx := context.Background()
	ids := seedStray(t, pool)
	scopeID := uuid.NewString()
	mustExec(t, pool, `INSERT INTO framework_scopes (id, tenant_id, framework_version_id, name, state, predicate, predicate_hash) VALUES ($1, $2, $3, 'stray scope', 'draft', '{"op":"true"}'::jsonb, 'h')`, scopeID, ids.tenant, ids.versionID)
	mustExec(t, pool, `INSERT INTO csf_tier_ratings (id, tenant_id, framework_version_id, tier, rated_by) VALUES ($1, $2, $3, (enum_range(NULL::csf_tier))[1], 'test')`, uuid.NewString(), ids.tenant, ids.versionID)

	_, err := frameworkversion.DeleteFramework(ctx, pool, safetySlug, frameworkversion.DeleteOptions{})
	if err == nil || !strings.Contains(err.Error(), "--delete-tenant-data") || !strings.Contains(err.Error(), "csf_tier_ratings: 1") {
		t.Fatalf("without consent: err = %v, want a refusal naming the tenant rows and --delete-tenant-data", err)
	}
	plan, err := frameworkversion.DeleteFramework(ctx, pool, safetySlug, frameworkversion.DeleteOptions{DeleteTenantData: true})
	if err != nil {
		t.Fatalf("dry run with consent: %v", err)
	}
	done, err := deleteAll(ctx, pool, plan.Digest)
	if err != nil || !done.Deleted {
		t.Fatalf("delete: plan %+v, err %v", done, err)
	}
	var n int
	if err := pool.QueryRow(ctx, `SELECT (SELECT count(*) FROM framework_scopes WHERE tenant_id = $1) + (SELECT count(*) FROM csf_tier_ratings WHERE tenant_id = $1)`, ids.tenant).Scan(&n); err != nil || n != 0 {
		t.Fatalf("tenant rows after delete: %d (err %v)", n, err)
	}
}

// A tenant row in a table the app role cannot delete from (the posture target
// is one) blocks the delete, and the consent flag does not lift it.
func TestDeleteFramework_LedgerTenantRowBlocksEvenWithConsent(t *testing.T) {
	pool := safetySetup(t)
	ctx := context.Background()
	ids := seedStray(t, pool)
	mustExec(t, pool, `INSERT INTO framework_posture_targets (tenant_id, framework_version_id, target_value, warning_threshold, critical_threshold, direction, updated_by) VALUES ($1, $2, 90, 80, 70, 'higher_is_better', 'test')`, ids.tenant, ids.versionID)
	_, err := deleteAll(ctx, pool, anyDigest)
	if err == nil || !strings.Contains(err.Error(), "framework_posture_targets: 1") || !strings.Contains(err.Error(), "never deleted from") {
		t.Fatalf("err = %v, want a framework_posture_targets refusal", err)
	}
	if frameworkCount(t, pool) != 1 {
		t.Fatal("a refused delete removed the framework")
	}
}

// A referencer committed after the plan is counted blocks until the delete
// ends, then fails on the missing parent, instead of cascading away
// uncounted. The delete runs on one transaction held open across the insert.
func TestDeleteFramework_ConcurrentReferencerBlocksUntilDeleteEnds(t *testing.T) {
	pool := safetySetup(t)
	ctx := context.Background()
	ids := seedStray(t, pool)

	tx, err := pool.BeginTx(ctx, pgx.TxOptions{})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	closure, err := tenantpurge.PlanClosure(ctx, tx, tenantpurge.Root{
		Table: tenantpurge.TableRef{Schema: "public", Name: "frameworks"},
		Where: "slug = $1 AND tenant_id IS NULL",
		Args:  []any{safetySlug},
	})
	if err != nil {
		t.Fatalf("plan: %v", err)
	}
	if td := closure.Plan().TenantData(); len(td) != 0 {
		t.Fatalf("seeded stray has tenant data %v; the test needs none", td)
	}

	// The plan found no tenant data. A tenant now saves a posture target.
	inserted := make(chan error, 1)
	go func() {
		_, err := pool.Exec(context.Background(), `INSERT INTO framework_posture_targets (tenant_id, framework_version_id, target_value, warning_threshold, critical_threshold, direction, updated_by) VALUES ($1, $2, 90, 80, 70, 'higher_is_better', 'racer')`, ids.tenant, ids.versionID)
		inserted <- err
	}()
	select {
	case err := <-inserted:
		t.Fatalf("the insert returned (%v) while the delete held the framework; the closure rows are not locked", err)
	case <-time.After(750 * time.Millisecond):
	}

	if err := closure.Delete(ctx, tx); err != nil {
		t.Fatalf("delete: %v", err)
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	select {
	case err := <-inserted:
		var pgErr *pgconn.PgError
		if !errors.As(err, &pgErr) || pgErr.Code != "23503" {
			t.Fatalf("the blocked insert: err = %v, want a foreign-key violation (the parent is gone)", err)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("the blocked insert never returned after the delete committed")
	}
	if frameworkCount(t, pool) != 0 {
		t.Fatal("the framework is still there")
	}
}

// An active overlay edge is a live tenant mapping: the #2240 guard refuses a
// catalog delete under it, and the walk must not route around that by
// deleting the edge first. It has to be retired before the framework goes.
func TestDeleteFramework_ActiveOverlayEdgeBlocks(t *testing.T) {
	pool := safetySetup(t)
	ctx := context.Background()
	ids := seedStray(t, pool)
	mustExec(t, pool, `INSERT INTO fw_to_scf_overlay_edges (id, tenant_id, framework_requirement_id, scf_anchor_id, relationship_type, strength, rationale, source_ref, status, created_by)
		VALUES ($1, $2, $3, $4, 'intersects_with', 0.5, 'fixture', 'fixture', 'active', 'test')`, uuid.NewString(), ids.tenant, ids.requirementID, ids.sampleAnchorID)

	// The dry run names it, before any write; it is not the confirmation and
	// not the mid-delete trigger.
	dry, err := frameworkversion.DeleteFramework(ctx, pool, safetySlug, frameworkversion.DeleteOptions{DeleteTenantData: true})
	if err == nil || !strings.Contains(err.Error(), "active tenant overlay edge") || !strings.Contains(err.Error(), "retire them first") {
		t.Fatalf("dry run: err = %v, want the active-overlay-edge blocker", err)
	}
	if dry.ActiveOverlayEdges != 1 {
		t.Fatalf("ActiveOverlayEdges = %d, want 1", dry.ActiveOverlayEdges)
	}
	plan, err := deleteAll(ctx, pool, anyDigest)
	if err == nil || errors.Is(err, frameworkversion.ErrDeleteNotConfirmed) || strings.Contains(err.Error(), "SQLSTATE") || !strings.Contains(err.Error(), "active tenant overlay edge") {
		t.Fatalf("execute: err = %v, want the blocker, refused before any write (plan %+v)", err, plan.Plan.Tables)
	}
	if frameworkCount(t, pool) != 1 {
		t.Fatalf("a refused delete removed the framework (err %v)", err)
	}
	var n int
	if err := pool.QueryRow(ctx, `SELECT count(*) FROM fw_to_scf_overlay_edges WHERE tenant_id = $1 AND status = 'active'`, ids.tenant).Scan(&n); err != nil || n != 1 {
		t.Fatalf("the active overlay edge was removed (count %d, err %v) before the refusal", n, err)
	}
}

// A retired overlay edge is history. With consent and the confirmed total it
// goes with the framework, executed.
func TestDeleteFramework_RetiredOverlayEdgeIsDeletedWithConsent(t *testing.T) {
	pool := safetySetup(t)
	ctx := context.Background()
	ids := seedStray(t, pool)
	mustExec(t, pool, `INSERT INTO fw_to_scf_overlay_edges (id, tenant_id, framework_requirement_id, scf_anchor_id, relationship_type, strength, rationale, source_ref, status, created_by, retirement_reason, retired_by, retired_at)
		VALUES ($1, $2, $3, $4, 'intersects_with', 0.5, 'fixture', 'fixture', 'retired', 'test', 'fixture', 'test', now())`, uuid.NewString(), ids.tenant, ids.requirementID, ids.sampleAnchorID)

	plan, err := frameworkversion.DeleteFramework(ctx, pool, safetySlug, frameworkversion.DeleteOptions{DeleteTenantData: true})
	if err != nil {
		t.Fatalf("dry run: %v", err)
	}
	if rows, tenantRows, ok := planTable(plan, "fw_to_scf_overlay_edges"); !ok || rows != 1 || tenantRows != 1 {
		t.Fatalf("plan: overlay edges rows=%d tenant=%d listed=%v; plan %+v", rows, tenantRows, ok, plan.Plan.Tables)
	}
	done, err := deleteAll(ctx, pool, plan.Digest)
	if err != nil || !done.Deleted {
		t.Fatalf("delete: plan %+v, err %v", done, err)
	}
	if frameworkCount(t, pool) != 0 {
		t.Fatal("the framework is still there")
	}
}

// An unrelated tenant write to a ledger between the plan and the delete must
// not fail the delete: the ledger check refuses only when a count drops.
func TestDeleteFramework_UnrelatedLedgerAppendDoesNotFailTheDelete(t *testing.T) {
	pool := safetySetup(t)
	ctx := context.Background()
	ids := seedStray(t, pool)

	tx, err := pool.BeginTx(ctx, pgx.TxOptions{})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	closure, err := tenantpurge.PlanClosure(ctx, tx, tenantpurge.Root{
		Table: tenantpurge.TableRef{Schema: "public", Name: "frameworks"},
		Where: "slug = $1 AND tenant_id IS NULL",
		Args:  []any{safetySlug},
	})
	if err != nil {
		t.Fatalf("plan: %v", err)
	}
	// A posture target on a framework version that is not part of the stray.
	mustExec(t, pool, `INSERT INTO framework_posture_targets (tenant_id, framework_version_id, target_value, warning_threshold, critical_threshold, direction, updated_by) VALUES ($1, $2, 90, 80, 70, 'higher_is_better', 'unrelated')`, ids.tenant, ids.sampleVersionID)
	t.Cleanup(func() {
		_, _ = pool.Exec(context.Background(), `DELETE FROM framework_posture_targets WHERE tenant_id = $1 AND updated_by = 'unrelated'`, ids.tenant)
	})
	if err := closure.Delete(ctx, tx); err != nil {
		t.Fatalf("an unrelated ledger append failed the delete: %v", err)
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatal(err)
	}
}

// Rows that reach the stray through only one of control_import_batches'
// two foreign keys each, and the remap, decision-scope and overlay-remap
// paths the first draft missed, are all counted exactly.
func TestDeleteFramework_PlanCountsEachReferencerExactly(t *testing.T) {
	pool := safetySetup(t)
	ctx := context.Background()
	ids := seedStray(t, pool)

	// One batch references the stray only through framework_version_id, the
	// other only through scf_framework_version_id.
	mustExec(t, pool, `INSERT INTO control_import_batches (tenant_id, framework_slug, framework_version_id, framework_version, source_filename, source_format, scf_framework_version_id) VALUES ($1, 'other', $2, '1', 'a.csv', 'csv', NULL)`, ids.tenant, ids.versionID)
	mustExec(t, pool, `INSERT INTO control_import_batches (tenant_id, framework_slug, framework_version_id, framework_version, source_filename, source_format, scf_framework_version_id) VALUES ($1, 'other', $2, '1', 'b.csv', 'csv', $3)`, ids.tenant, ids.sampleVersionID, ids.versionID)

	scopeID := uuid.NewString()
	mustExec(t, pool, `INSERT INTO framework_scopes (id, tenant_id, framework_version_id, name, state, predicate, predicate_hash) VALUES ($1, $2, $3, 'stray scope', 'draft', '{"op":"true"}'::jsonb, 'h')`, scopeID, ids.tenant, ids.versionID)
	decisionID := uuid.NewString()
	mustExec(t, pool, `INSERT INTO decisions (id, tenant_id, decision_id, title, decision_maker, decided_at) VALUES ($1, $2, 'D-3147', 't', 'test', now())`, decisionID, ids.tenant)
	mustExec(t, pool, `INSERT INTO decision_scope_predicates (decision_id, target_id, tenant_id) VALUES ($1, $2, $3)`, decisionID, scopeID, ids.tenant)

	overlayID := uuid.NewString()
	mustExec(t, pool, `INSERT INTO fw_to_scf_overlay_edges (id, tenant_id, framework_requirement_id, scf_anchor_id, relationship_type, strength, rationale, source_ref, status, created_by, retirement_reason, retired_by, retired_at)
		VALUES ($1, $2, $3, $4, 'intersects_with', 0.5, 'fixture', 'fixture', 'retired', 'test', 'fixture', 'test', now())`, overlayID, ids.tenant, ids.requirementID, ids.sampleAnchorID)
	overlayProposal := uuid.NewString()
	mustExec(t, pool, `INSERT INTO scf_overlay_remap_proposals (id, tenant_id, overlay_edge_id, legacy_anchor_id, legacy_scf_id, legacy_release, target_framework_version_id, target_release, class) VALUES ($1, $2, $3, $4, 'AST-01', 'old', $5, 'new', 'no_successor')`, overlayProposal, ids.tenant, overlayID, ids.sampleAnchorID, ids.sampleVersionID)
	mustExec(t, pool, `INSERT INTO scf_overlay_remap_decisions (tenant_id, proposal_id, decision, legacy_overlay_edge_id, legacy_anchor_id, legacy_scf_id, legacy_release, decided_by) VALUES ($1, $2, 'rejected', $3, $4, 'AST-01', 'old', 'test')`, ids.tenant, overlayProposal, overlayID, ids.sampleAnchorID)

	plan, err := frameworkversion.DeleteFramework(ctx, pool, safetySlug, frameworkversion.DeleteOptions{DeleteTenantData: true})
	if err != nil && len(plan.Plan.Tables) == 0 {
		t.Fatalf("dry run: %v", err)
	}
	for table, want := range map[string]int64{
		"control_import_batches": 2, "framework_scopes": 1, "decision_scope_predicates": 1,
		"fw_to_scf_overlay_edges": 1, "scf_overlay_remap_proposals": 1, "scf_overlay_remap_decisions": 1,
	} {
		if rows, _, ok := planTable(plan, table); !ok || rows != want {
			t.Errorf("plan: %s rows = %d (listed %v), want exactly %d; plan %+v", table, rows, ok, want, plan.Plan.Tables)
		}
	}
}

// An organisation's version and requirement under a bundled framework are
// tenant data, not a ledger (#3251): refused without consent, deleted with it,
// with a retired org mapping on the requirement going too.
func TestDeleteFramework_TenantRequirementNeedsConsent(t *testing.T) {
	pool := safetySetup(t)
	ctx := context.Background()
	ids := seedStray(t, pool)
	versionID, requirementID := uuid.NewString(), uuid.NewString()
	mustExec(t, pool, `INSERT INTO framework_versions (id, tenant_id, framework_id, version, status)
		SELECT $1, $2, framework_id, 'org', 'legacy' FROM framework_versions WHERE id = $3`, versionID, ids.tenant, ids.versionID)
	mustExec(t, pool, `INSERT INTO framework_requirements (id, tenant_id, framework_version_id, code, title)
		VALUES ($1, $2, $3, 'ORG-1', 'org requirement')`, requirementID, ids.tenant, versionID)
	mustExec(t, pool, `INSERT INTO fw_to_scf_overlay_edges (id, tenant_id, framework_requirement_id, scf_anchor_id, relationship_type, strength, rationale, source_ref, status, created_by, retirement_reason, retired_by, retired_at)
		VALUES ($1, $2, $3, $4, 'intersects_with', 0.5, 'fixture', 'fixture', 'retired', 'test', 'fixture', 'test', now())`, uuid.NewString(), ids.tenant, requirementID, ids.sampleAnchorID)

	_, err := frameworkversion.DeleteFramework(ctx, pool, safetySlug, frameworkversion.DeleteOptions{})
	if err == nil || !strings.Contains(err.Error(), "--delete-tenant-data") || !strings.Contains(err.Error(), "framework_requirements: 1") {
		t.Fatalf("without consent: err = %v, want a refusal naming the tenant requirement and --delete-tenant-data", err)
	}
	if strings.Contains(err.Error(), "never deleted from") {
		t.Fatalf("the requirement is still a blocker: %v", err)
	}
	plan, err := frameworkversion.DeleteFramework(ctx, pool, safetySlug, frameworkversion.DeleteOptions{DeleteTenantData: true})
	if err != nil {
		t.Fatalf("dry run with consent: %v", err)
	}
	done, err := deleteAll(ctx, pool, plan.Digest)
	if err != nil || !done.Deleted {
		t.Fatalf("delete: plan %+v, err %v", done, err)
	}
	if frameworkCount(t, pool) != 0 {
		t.Fatal("the framework is still there")
	}
}
