package soc2import

import (
	"context"
	"errors"
	"fmt"
	"sort"
	"strings"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"
)

// DeleteFrameworkOptions selects how DeleteFramework runs. The zero value is
// a dry run that deletes nothing.
type DeleteFrameworkOptions struct {
	// Execute performs the delete. Without it the call only reports the plan.
	Execute bool
	// DeleteTenantData also removes tenant-owned rows that hang off the
	// framework's versions and that the schema can remove without touching
	// audit history: framework scopes, posture targets, CSF tier ratings and
	// profiles, remap proposals and retired overlay edges. Without it their presence refuses the
	// delete. Audit periods and control-import batches always refuse.
	DeleteTenantData bool
}

// DeleteFrameworkPlan is what removing one global framework takes with it.
type DeleteFrameworkPlan struct {
	Slug         string
	Versions     int
	Requirements int
	Edges        int
	// LifecycleHistory counts framework_version_audit and
	// framework_version_migrations rows (promote/revert history and version
	// carry-over reviews). They cascade with the framework; the count is
	// reported so the loss is visible.
	LifecycleHistory int
	// Blockers counts rows that always refuse the delete, by "table.column".
	Blockers map[string]int
	// TenantData counts tenant rows removed only with DeleteTenantData, by
	// "table.column".
	TenantData map[string]int
	// Deleted is true when the plan was executed.
	Deleted bool
}

// versionRef is one table column that points at a framework's versions (or,
// for the overlay edges, at a requirement of one of its versions).
type versionRef struct {
	label string
	// sql counts the referencing rows for the framework in $1.
	sql string
}

// blockerRefs are tenant rows the delete never removes: audit evidence and
// the controls import history. They have to be dealt with first, on purpose.
var blockerRefs = []versionRef{
	{"audit_periods.framework_version_id", `SELECT count(*) FROM audit_periods WHERE framework_version_id IN (SELECT id FROM framework_versions WHERE framework_id = $1)`},
	{"control_import_batches.framework_version_id", `SELECT count(*) FROM control_import_batches WHERE framework_version_id IN (SELECT id FROM framework_versions WHERE framework_id = $1)`},
	{"fw_to_scf_overlay_edges.framework_requirement_id (active)", `SELECT count(*) FROM fw_to_scf_overlay_edges WHERE status = 'active' AND framework_requirement_id IN (SELECT r.id FROM framework_requirements r JOIN framework_versions v ON v.id = r.framework_version_id WHERE v.framework_id = $1)`},
	{"control_import_batches.scf_framework_version_id", `SELECT count(*) FROM control_import_batches WHERE scf_framework_version_id IN (SELECT id FROM framework_versions WHERE framework_id = $1)`},
}

// tenantDataRefs are tenant rows the delete removes when asked.
// framework_scopes is ON DELETE RESTRICT, so it is deleted explicitly first;
// the rest cascade. A retired overlay edge is history, not a live assertion:
// the catalog-delete trigger (#2240) records its cascade in the overlay audit
// log. An active one makes that trigger refuse, so it is a blocker above.
var tenantDataRefs = []versionRef{
	{"framework_scopes.framework_version_id", `SELECT count(*) FROM framework_scopes WHERE framework_version_id IN (SELECT id FROM framework_versions WHERE framework_id = $1)`},
	{"framework_posture_targets.framework_version_id", `SELECT count(*) FROM framework_posture_targets WHERE framework_version_id IN (SELECT id FROM framework_versions WHERE framework_id = $1)`},
	{"csf_tier_ratings.framework_version_id", `SELECT count(*) FROM csf_tier_ratings WHERE framework_version_id IN (SELECT id FROM framework_versions WHERE framework_id = $1)`},
	{"csf_profiles.framework_version_id", `SELECT count(*) FROM csf_profiles WHERE framework_version_id IN (SELECT id FROM framework_versions WHERE framework_id = $1)`},
	{"fw_to_scf_overlay_edges.framework_requirement_id (retired)", `SELECT count(*) FROM fw_to_scf_overlay_edges WHERE status <> 'active' AND framework_requirement_id IN (SELECT r.id FROM framework_requirements r JOIN framework_versions v ON v.id = r.framework_version_id WHERE v.framework_id = $1)`},
	{"framework_scope_applicability.framework_requirement_id", `SELECT count(*) FROM framework_scope_applicability WHERE framework_requirement_id IN (SELECT r.id FROM framework_requirements r JOIN framework_versions v ON v.id = r.framework_version_id WHERE v.framework_id = $1)`},
	{"scf_remap_proposals.target_framework_version_id", `SELECT count(*) FROM scf_remap_proposals WHERE target_framework_version_id IN (SELECT id FROM framework_versions WHERE framework_id = $1)`},
	{"scf_edge_remap_proposals.target_framework_version_id", `SELECT count(*) FROM scf_edge_remap_proposals WHERE target_framework_version_id IN (SELECT id FROM framework_versions WHERE framework_id = $1)`},
	{"scf_overlay_remap_proposals.target_framework_version_id", `SELECT count(*) FROM scf_overlay_remap_proposals WHERE target_framework_version_id IN (SELECT id FROM framework_versions WHERE framework_id = $1)`},
}

// DeleteFramework removes one global (catalog) framework, its versions, their
// requirements and the crosswalk edges from those requirements to SCF anchors
// (#3147). It exists to retire a stray framework an import committed under the
// wrong slug (#3132); nothing else removes one.
//
// It refuses, before writing anything, when:
//   - the slug names no global framework;
//   - the framework is the SCF itself or any of its versions owns SCF anchors
//     (deleting those cascades through every crosswalk and control binding);
//   - a tenant audit period, controls-import batch or active overlay edge
//     references a version;
//   - a tenant framework scope, posture target, CSF rating or profile, or
//     overlay edge references one and opts.DeleteTenantData is not set.
//
// It is a dry run unless opts.Execute is set, and runs in one transaction. The
// DB handle needs the atlas_migrate role: that role bypasses RLS, so the counts
// cover every tenant.
func DeleteFramework(ctx context.Context, db pgxBeginner, slug string, opts DeleteFrameworkOptions) (DeleteFrameworkPlan, error) {
	slug = strings.TrimSpace(slug)
	plan := DeleteFrameworkPlan{Slug: slug, Blockers: map[string]int{}, TenantData: map[string]int{}}
	if slug == "" {
		return plan, errors.New("delete framework: a framework slug is required")
	}
	if slug == "scf" {
		return plan, errors.New(`delete framework: "scf" is the control spine; removing it would cascade through every crosswalk and control binding, and is not supported`)
	}

	tx, err := db.BeginTx(ctx, pgx.TxOptions{})
	if err != nil {
		return plan, fmt.Errorf("delete framework: begin tx: %w", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()

	var frameworkID pgtype.UUID
	if err := tx.QueryRow(ctx,
		`SELECT id FROM frameworks WHERE slug = $1 AND tenant_id IS NULL`, slug).Scan(&frameworkID); err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return plan, fmt.Errorf("delete framework: no global framework has slug %q", slug)
		}
		return plan, fmt.Errorf("delete framework: look up %q: %w", slug, err)
	}

	var anchors int
	if err := tx.QueryRow(ctx,
		`SELECT count(*) FROM scf_anchors WHERE framework_version_id IN (SELECT id FROM framework_versions WHERE framework_id = $1)`,
		frameworkID).Scan(&anchors); err != nil {
		return plan, fmt.Errorf("delete framework: count SCF anchors: %w", err)
	}
	if anchors > 0 {
		return plan, fmt.Errorf("delete framework: %q owns %d SCF anchors; it is an SCF catalog, and deleting it would cascade through every crosswalk and control binding", slug, anchors)
	}

	counts := []struct {
		dst *int
		sql string
	}{
		{&plan.Versions, `SELECT count(*) FROM framework_versions WHERE framework_id = $1`},
		{&plan.Requirements, `SELECT count(*) FROM framework_requirements r JOIN framework_versions v ON v.id = r.framework_version_id WHERE v.framework_id = $1`},
		{&plan.LifecycleHistory, `SELECT (SELECT count(*) FROM framework_version_audit WHERE framework_id = $1) + (SELECT count(*) FROM framework_version_migrations WHERE framework_id = $1)`},
		{&plan.Edges, `SELECT count(*) FROM fw_to_scf_edges e JOIN framework_requirements r ON r.id = e.framework_requirement_id JOIN framework_versions v ON v.id = r.framework_version_id WHERE v.framework_id = $1`},
	}
	for _, c := range counts {
		if err := tx.QueryRow(ctx, c.sql, frameworkID).Scan(c.dst); err != nil {
			return plan, fmt.Errorf("delete framework: count %q: %w", slug, err)
		}
	}
	for _, set := range []struct {
		refs []versionRef
		dst  map[string]int
	}{{blockerRefs, plan.Blockers}, {tenantDataRefs, plan.TenantData}} {
		for _, ref := range set.refs {
			var n int
			if err := tx.QueryRow(ctx, ref.sql, frameworkID).Scan(&n); err != nil {
				return plan, fmt.Errorf("delete framework: count %s: %w", ref.label, err)
			}
			if n > 0 {
				set.dst[ref.label] = n
			}
		}
	}

	if len(plan.Blockers) > 0 {
		return plan, fmt.Errorf("delete framework: %q is referenced by tenant history this command never removes (%s); retire those rows first", slug, formatCounts(plan.Blockers))
	}
	if len(plan.TenantData) > 0 && !opts.DeleteTenantData {
		return plan, fmt.Errorf("delete framework: %q is referenced by tenant data (%s); pass --delete-tenant-data to remove it with the framework", slug, formatCounts(plan.TenantData))
	}
	if !opts.Execute {
		return plan, nil
	}

	// framework_scopes is ON DELETE RESTRICT; the other tenant tables, the
	// requirements, the edges and the versions cascade. The frameworks row
	// goes last.
	stmts := []string{
		`DELETE FROM framework_scopes WHERE framework_version_id IN (SELECT id FROM framework_versions WHERE framework_id = $1)`,
		`DELETE FROM framework_versions WHERE framework_id = $1`,
		`DELETE FROM frameworks WHERE id = $1`,
	}
	for _, stmt := range stmts {
		if _, err := tx.Exec(ctx, stmt, frameworkID); err != nil {
			return plan, fmt.Errorf("delete framework: %q: %w", slug, err)
		}
	}
	if err := tx.Commit(ctx); err != nil {
		return plan, fmt.Errorf("delete framework: commit: %w", err)
	}
	plan.Deleted = true
	return plan, nil
}

func formatCounts(m map[string]int) string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	parts := make([]string, len(keys))
	for i, k := range keys {
		parts[i] = fmt.Sprintf("%s: %d", k, m[k])
	}
	return strings.Join(parts, ", ")
}
