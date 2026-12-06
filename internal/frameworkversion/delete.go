package frameworkversion

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/mgoodric/security-atlas/internal/tenantpurge"
)

// ErrDeleteNotConfirmed is returned by DeleteFramework when the confirmed row
// count does not match what the delete would remove.
var ErrDeleteNotConfirmed = errors.New("frameworkversion: delete not confirmed")

// DeleteOptions selects how DeleteFramework runs. The zero value is a dry run.
type DeleteOptions struct {
	// Execute performs the delete; ConfirmRows must then equal the plan's
	// total. Without Execute the call only reports the plan.
	Execute     bool
	ConfirmRows int64
	// DeleteTenantData consents to removing tenant-owned rows that cascade
	// from the framework (scopes, posture targets, CSF ratings, remap
	// proposals, ...). Tenant rows in an append-only ledger, or in a table a
	// delete trigger guards, are never removed whatever this says.
	DeleteTenantData bool
	// OSUser is recorded in tenant_data_purges.
	OSUser string
}

// DeletePlan is what DeleteFramework would remove, or did.
type DeletePlan struct {
	Slug    string
	Plan    tenantpurge.ClosurePlan
	Deleted bool
	// ActiveOverlayEdges counts active tenant overlay edges on the framework's
	// requirements. Any one refuses the delete (the #2240 guard): retire it first.
	ActiveOverlayEdges int64
	// AuditID is the tenant_data_purges row of a committed delete.
	AuditID uuid.UUID
}

// Beginner is the transaction source DeleteFramework needs: a
// *pgxpool.Pool or *pgx.Conn on the atlas_migrate (BYPASSRLS) role.
type Beginner interface {
	BeginTx(ctx context.Context, txOpts pgx.TxOptions) (pgx.Tx, error)
}

// DeleteFramework removes one global (catalog) framework and everything that
// foreign keys tie to it (security-atlas#3147). It exists to retire a stray
// framework an import committed under the wrong slug (#3132); nothing else
// removes one.
//
// What goes with the framework is computed from pg_constraint at run time
// (internal/tenantpurge, ADR 0032), not listed here: its versions,
// requirements, crosswalk edges and their review history, and any tenant row
// that cascades from them. It refuses, before writing, when:
//
//   - the slug names no global framework, or is the SCF itself or owns SCF
//     anchors (the cascade would reach every crosswalk and control binding);
//   - an active tenant overlay edge is on one of its requirements (retire it
//     first; the #2240 guard would refuse it mid-delete anyway);
//   - a tenant row in the closure sits in an append-only ledger or a table a
//     delete trigger guards (an audit period, an overlay-remap decision);
//   - tenant rows are in the closure and opts.DeleteTenantData is not set;
//   - opts.ConfirmRows does not match the plan's total.
//
// The closure rows are locked for the transaction, so a concurrent writer
// cannot add a referencer between the count and the delete. A committed
// delete writes a tenant_data_purges row. The DB handle needs the
// atlas_migrate role: it bypasses RLS, so the counts cover every tenant.
func DeleteFramework(ctx context.Context, db Beginner, slug string, opts DeleteOptions) (DeletePlan, error) {
	slug = strings.TrimSpace(slug)
	out := DeletePlan{Slug: slug}
	if slug == "" {
		return out, errors.New("delete framework: a framework slug is required")
	}
	if slug == "scf" {
		return out, errors.New(`delete framework: "scf" is the control spine; removing it would cascade through every crosswalk and control binding, and is not supported`)
	}

	tx, err := db.BeginTx(ctx, pgx.TxOptions{})
	if err != nil {
		return out, fmt.Errorf("delete framework: begin tx: %w", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()

	var frameworkID uuid.UUID
	if err := tx.QueryRow(ctx,
		`SELECT id FROM frameworks WHERE slug = $1 AND tenant_id IS NULL`, slug).Scan(&frameworkID); err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return out, fmt.Errorf("delete framework: no global framework has slug %q", slug)
		}
		return out, fmt.Errorf("delete framework: look up %q: %w", slug, err)
	}
	var anchors int
	if err := tx.QueryRow(ctx,
		`SELECT count(*) FROM scf_anchors WHERE framework_version_id IN (SELECT id FROM framework_versions WHERE framework_id = $1)`,
		frameworkID).Scan(&anchors); err != nil {
		return out, fmt.Errorf("delete framework: count SCF anchors: %w", err)
	}
	if anchors > 0 {
		return out, fmt.Errorf("delete framework: %q owns %d SCF anchors; it is an SCF catalog, and deleting it would cascade through every crosswalk and control binding", slug, anchors)
	}

	closure, err := tenantpurge.PlanClosure(ctx, tx, tenantpurge.Root{
		Table: tenantpurge.TableRef{Schema: "public", Name: "frameworks"},
		Where: "id = $1 AND tenant_id IS NULL",
		Args:  []any{frameworkID},
	})
	if err != nil {
		return out, fmt.Errorf("delete framework: %w", err)
	}
	out.Plan = closure.Plan()

	if err := tx.QueryRow(ctx, `SELECT count(*) FROM fw_to_scf_overlay_edges e
		JOIN framework_requirements r ON r.id = e.framework_requirement_id
		JOIN framework_versions v ON v.id = r.framework_version_id
		WHERE v.framework_id = $1 AND e.status = 'active'`, frameworkID).Scan(&out.ActiveOverlayEdges); err != nil {
		return out, fmt.Errorf("delete framework: count active overlay edges: %w", err)
	}
	if out.ActiveOverlayEdges > 0 {
		return out, fmt.Errorf("delete framework: %q has %d active tenant overlay edge(s) on its requirements; retire them first (an active edge is a live mapping)", slug, out.ActiveOverlayEdges)
	}
	if b := out.Plan.Blockers(); len(b) > 0 {
		return out, fmt.Errorf("delete framework: %q has tenant rows in tables that are never deleted from (%s); retire them first", slug, formatCounts(b))
	}
	if td := out.Plan.TenantData(); len(td) > 0 && !opts.DeleteTenantData {
		return out, fmt.Errorf("delete framework: %q has tenant rows that would be deleted with it (%s); pass --delete-tenant-data to remove them", slug, formatCounts(td))
	}
	if !opts.Execute {
		return out, nil
	}
	if total := out.Plan.Total(); total != opts.ConfirmRows {
		return out, fmt.Errorf("%w: the delete removes %d row(s), %d confirmed", ErrDeleteNotConfirmed, total, opts.ConfirmRows)
	}

	if err := closure.Delete(ctx, tx); err != nil {
		return out, fmt.Errorf("delete framework: %q: %w", slug, err)
	}
	purged := make([]tenantpurge.Count, 0, len(out.Plan.Tables))
	for _, t := range out.Plan.Tables {
		purged = append(purged, tenantpurge.Count{Table: t.Table, Rows: t.Rows})
	}
	out.AuditID, err = tenantpurge.RecordPurge(ctx, tx, tenantpurge.Record{
		Kind:    tenantpurge.KindFrameworkDelete,
		Subject: slug,
		OSUser:  opts.OSUser,
		Purged:  purged,
	})
	if err != nil {
		return out, fmt.Errorf("delete framework: %w", err)
	}
	if err := tx.Commit(ctx); err != nil {
		return out, fmt.Errorf("delete framework: commit: %w", err)
	}
	out.Deleted = true
	return out, nil
}

func formatCounts(counts []tenantpurge.Count) string {
	parts := make([]string, len(counts))
	for i, c := range counts {
		parts[i] = fmt.Sprintf("%s: %d", c.Table, c.Rows)
		if c.Retained != "" {
			parts[i] += " [" + c.Retained + "]"
		}
	}
	return strings.Join(parts, ", ")
}
