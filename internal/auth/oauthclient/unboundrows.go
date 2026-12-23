package oauthclient

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/mgoodric/security-atlas/internal/tenantpurge"
)

// Rows in the all-zeros tenant (security-atlas#1876).
//
// Before OAuth clients were bound to a tenant (#1739), a client_credentials
// token from an unbound client carried uuid.Nil as its tenant, and its
// writes (bootstrap.sh's `atlas-cli controls upload`, an evidence push)
// landed in the all-zeros tenant: invisible to every user, and readable by
// every other unbound client token. tenancymw now refuses those writes, but
// rows already written stay. ListUnboundRows finds them and PurgeUnboundRows
// removes the ones that may be removed.
//
// Append-only ledger tables are never purged. ADR-0012 allows disposal from
// the evidence ledger only by tombstone, and ADR-0020 rules out raw
// BYPASSRLS deletes from it. A ledger table is one the application itself
// cannot delete from: no permissive RLS policy grants DELETE, atlas_app
// holds no DELETE privilege on it, or a BEFORE DELETE trigger refuses it
// (framework_requirements is the one named exception, see tenantpurge).
// A table whose all-zeros rows a retained table still
// references, by any foreign key, is retained too: deleting it would either
// fail, or cascade into the ledger (ON DELETE CASCADE / SET NULL). Retained
// tables are listed, with the reason, and are not counted toward a purge.
// The requirements of a retained framework version are retained with it.
// Catalog edges (fw_to_scf_edges) have no tenant_id: those of an all-zeros
// requirement go with it by cascade, so they are listed and counted too
// (#3264), and retained when the requirements are.
//
// Both run on a caller-supplied transaction over the BYPASSRLS
// (atlas_migrate) connection: every tenant-scoped table is under FORCE ROW
// LEVEL SECURITY, so an RLS-bound role sees none of these rows. The caller
// commits or rolls back. A purge writes its own tenant_data_purges row in
// that transaction, so a committed purge always leaves a record.
//
// There is no in-place reassign. Tenant-scoped tables reference each other
// through composite (tenant_id, id) foreign keys, so moving one row means
// moving every row it references in the same statement, and a moved row can
// collide with a target-tenant row on a (tenant_id, ...) unique key. The
// operator re-creates the data under a bound client and then purges; see
// docs-site/docs/migration/oauth.md.

// The ledger and retention vocabulary lives in internal/tenantpurge (ADR
// 0032), shared with the framework delete (#3147).
const (
	RetainedLedger        = tenantpurge.RetainedLedger
	RetainedDeleteTrigger = tenantpurge.RetainedDeleteTrigger
	RetainedNoAppRole     = tenantpurge.RetainedNoAppRole
)

// UnboundTableCount is one tenant-scoped table and how many of its rows
// carry the all-zeros tenant. Retained is empty when a purge deletes the
// rows, and otherwise says why it keeps them.
type UnboundTableCount = tenantpurge.Count

// PurgeResult is what a committed purge did.
type PurgeResult struct {
	// AuditID is the tenant_data_purges row the purge wrote.
	AuditID  uuid.UUID
	Purged   []UnboundTableCount
	Retained []UnboundTableCount
}

// ErrPurgeNotConfirmed is returned by PurgeUnboundRows when the caller's
// confirmed row count does not match what the purge would delete.
var ErrPurgeNotConfirmed = errors.New("oauthclient: purge not confirmed")

type tableRef = tenantpurge.TableRef

var (
	requirementsTable = tableRef{Schema: "public", Name: "framework_requirements"}
	versionsTable     = tableRef{Schema: "public", Name: "framework_versions"}
	// edgesTable is listed but never deleted from directly: see countUnboundEdges.
	edgesTable = tableRef{Schema: "public", Name: "fw_to_scf_edges"}
)

type foreignKey struct {
	child, parent         tableRef
	childCols, parentCols []string
}

// ListUnboundRows returns every tenant-scoped table holding rows in the
// all-zeros tenant, with the row count and, for a table a purge keeps, why.
// Tables with no such rows are left out. It only reads.
func ListUnboundRows(ctx context.Context, tx pgx.Tx) ([]UnboundTableCount, error) {
	if err := tenantpurge.SetLockTimeout(ctx, tx); err != nil {
		return nil, fmt.Errorf("oauthclient: %w", err)
	}
	counts, _, err := listUnbound(ctx, tx)
	return counts, tenantpurge.MapBusy(err)
}

// ListUnboundWithTriggers is ListUnboundRows plus the user DELETE or UPDATE
// triggers on the tables a purge would delete from, from one listing. The
// purge's ledger check compares whole-table counts, which a trigger that
// updates a ledger row, or deletes one and inserts another, does not move; so
// the operator is shown the triggers (#3189). The triggers are informational:
// they change nothing about what the purge does or its digest.
func ListUnboundWithTriggers(ctx context.Context, tx pgx.Tx) ([]UnboundTableCount, []tenantpurge.UserTrigger, error) {
	if err := tenantpurge.SetLockTimeout(ctx, tx); err != nil {
		return nil, nil, fmt.Errorf("oauthclient: %w", err)
	}
	counts, refs, err := listUnbound(ctx, tx)
	if err != nil {
		return nil, nil, tenantpurge.MapBusy(err)
	}
	var purgeable []tableRef
	for i, c := range counts {
		if c.Retained == "" {
			purgeable = append(purgeable, refs[i])
		}
	}
	if len(purgeable) == 0 {
		return counts, nil, nil
	}
	triggers, err := tenantpurge.UserTriggers(ctx, tx, purgeable)
	return counts, triggers, tenantpurge.MapBusy(err)
}

// PurgeDigest is the confirmation token for a purge of counts: the purgeable
// total plus a hash of each purgeable table's row count. PurgeUnboundRows
// takes it as its confirmation, and ListUnboundRows' caller prints it.
func PurgeDigest(counts []UnboundTableCount) string {
	var purgeable []tenantpurge.Count
	for _, c := range counts {
		if c.Retained == "" {
			purgeable = append(purgeable, c)
		}
	}
	return tenantpurge.CountsDigest(PurgeableRows(counts), purgeable)
}

// SelfRetainedTables returns the display names of the tenant-scoped tables a
// purge never deletes from because they are append-only ledgers or a
// BEFORE DELETE trigger guards them.
func SelfRetainedTables(ctx context.Context, tx pgx.Tx) ([]string, error) {
	tables, selfRetained, err := wrapTenantTables(ctx, tx)
	if err != nil {
		return nil, err
	}
	var out []string
	for _, t := range tables {
		if selfRetained[t] != "" {
			out = append(out, t.String())
		}
	}
	return out, nil
}

// PurgeableRows sums the rows a purge would delete: those in tables that
// are not retained.
func PurgeableRows(counts []UnboundTableCount) int64 { return tenantpurge.PurgeableRows(counts) }

// PurgeUnboundRows deletes the all-zeros-tenant rows of every table that is
// not retained, records the purge in tenant_data_purges, and returns what
// it deleted and kept, per table.
//
// confirm must equal PurgeDigest of a ListUnboundRows in the same
// transaction; otherwise nothing is deleted and the error wraps
// ErrPurgeNotConfirmed. That makes the operator restate what they looked
// at, and refuses a purge whose rows changed since, in total or in how they
// split across tables. Run it in a REPEATABLE READ transaction so the
// listing and the purge see one snapshot.
//
// Tables are deleted in name order, each under a savepoint. A table whose
// delete trips a foreign key is retried on the next pass, after its
// children are gone; a purge that stops making progress fails. A purge that
// would change a retained table's all-zeros rows fails. Locks are waited for
// at most tenantpurge.LockTimeout, past which the error wraps
// tenantpurge.ErrBusy. On failure the caller should roll the transaction
// back.
func PurgeUnboundRows(ctx context.Context, tx pgx.Tx, confirm string, osUser string) (PurgeResult, error) {
	res, err := purgeUnboundRows(ctx, tx, confirm, osUser)
	return res, tenantpurge.MapBusy(err)
}

func purgeUnboundRows(ctx context.Context, tx pgx.Tx, confirm string, osUser string) (PurgeResult, error) {
	if err := tenantpurge.SetLockTimeout(ctx, tx); err != nil {
		return PurgeResult{}, fmt.Errorf("oauthclient: %w", err)
	}
	before, refs, err := listUnbound(ctx, tx)
	if err != nil {
		return PurgeResult{}, err
	}
	total := PurgeableRows(before)
	if digest := PurgeDigest(before); digest != confirm {
		return PurgeResult{}, fmt.Errorf("%w: the purge's digest is %s (%d purgeable row(s) in the all-zeros tenant), %q confirmed",
			ErrPurgeNotConfirmed, digest, total, confirm)
	}
	// With nothing to delete there is no cascade to guard against, so the
	// ledgers are not counted.
	var ledgerBefore map[string]int64
	if total > 0 {
		if ledgerBefore, err = wrapLedgerTotals(ctx, tx); err != nil {
			return PurgeResult{}, err
		}
	}

	var pending []tableRef
	for i, c := range before {
		if c.Retained == "" && refs[i] != edgesTable {
			pending = append(pending, refs[i])
		}
	}
	// Org mappings go first. Deleting a requirement or anchor fires a guard
	// (#2240) that refuses while one is active and writes to their audit
	// ledger while one is retired; neither is a foreign-key violation the
	// loop below would retry.
	overlay := tableRef{Schema: "public", Name: "fw_to_scf_overlay_edges"}
	slices.SortStableFunc(pending, func(a, b tableRef) int {
		switch {
		case a == overlay:
			return -1
		case b == overlay:
			return 1
		}
		return 0
	})
	for len(pending) > 0 {
		var blocked []tableRef
		for _, table := range pending {
			ok, err := deleteUnbound(ctx, tx, table)
			if err != nil {
				return PurgeResult{}, err
			}
			if !ok {
				blocked = append(blocked, table)
			}
		}
		if len(blocked) == len(pending) {
			names := make([]string, len(blocked))
			for i, b := range blocked {
				names[i] = b.String()
			}
			return PurgeResult{}, fmt.Errorf("oauthclient: purge made no progress; rows in %s are still referenced by a foreign key",
				strings.Join(names, ", "))
		}
		pending = blocked
	}

	after, err := ListUnboundRows(ctx, tx)
	if err != nil {
		return PurgeResult{}, err
	}
	result, err := comparePurge(before, after)
	if err != nil {
		return PurgeResult{}, err
	}
	if total > 0 {
		if err := checkLedgersUnchanged(ctx, tx, ledgerBefore); err != nil {
			return PurgeResult{}, err
		}
	}
	result.AuditID, err = recordPurge(ctx, tx, result, osUser)
	if err != nil {
		return PurgeResult{}, err
	}
	return result, nil
}

// checkLedgersUnchanged fails when any ledger table's row count, across
// all tenants, differs from before.
func checkLedgersUnchanged(ctx context.Context, tx pgx.Tx, before map[string]int64) error {
	after, err := wrapLedgerTotals(ctx, tx)
	if err != nil {
		return err
	}
	return tenantpurge.CompareLedgerTotals(before, after)
}

// comparePurge checks a purge emptied every purgeable table and left every
// retained table's all-zeros rows as they were, and returns what it did.
func comparePurge(before, after []UnboundTableCount) (PurgeResult, error) {
	left := make(map[string]int64, len(after))
	for _, c := range after {
		left[c.Table] = c.Rows
	}
	var res PurgeResult
	for _, c := range before {
		if c.Retained != "" {
			if left[c.Table] != c.Rows {
				return PurgeResult{}, fmt.Errorf("oauthclient: purge changed retained table %s (%d all-zeros rows, now %d)",
					c.Table, c.Rows, left[c.Table])
			}
			res.Retained = append(res.Retained, c)
			continue
		}
		if left[c.Table] != 0 {
			return PurgeResult{}, fmt.Errorf("oauthclient: purge left %d all-zeros row(s) in %s", left[c.Table], c.Table)
		}
		res.Purged = append(res.Purged, c)
	}
	return res, nil
}

func recordPurge(ctx context.Context, tx pgx.Tx, res PurgeResult, osUser string) (uuid.UUID, error) {
	return tenantpurge.RecordPurge(ctx, tx, tenantpurge.Record{
		Kind:     tenantpurge.KindUnboundRows,
		OSUser:   osUser,
		Purged:   res.Purged,
		Retained: res.Retained,
	})
}

// listUnbound is ListUnboundRows, also returning each row's table ref.
func listUnbound(ctx context.Context, tx pgx.Tx) ([]UnboundTableCount, []tableRef, error) {
	tables, selfRetained, err := wrapTenantTables(ctx, tx)
	if err != nil {
		return nil, nil, err
	}
	hasAppRole, err := wrapAppRoleExists(ctx, tx)
	if err != nil {
		return nil, nil, err
	}
	retained := map[tableRef]string{}
	if hasAppRole {
		if retained, err = retainedTables(ctx, tx, selfRetained); err != nil {
			return nil, nil, err
		}
	} else {
		for _, table := range tables {
			retained[table] = RetainedNoAppRole
		}
	}
	var (
		out  []UnboundTableCount
		refs []tableRef
	)
	for _, table := range tables {
		n, err := countUnbound(ctx, tx, table)
		if err != nil {
			return nil, nil, err
		}
		if n > 0 {
			out = append(out, UnboundTableCount{Table: table.String(), Rows: n, Retained: retained[table]})
			refs = append(refs, table)
		}
		if table == requirementsTable && n > 0 {
			edges, err := countUnboundEdges(ctx, tx)
			if err != nil {
				return nil, nil, err
			}
			if edges > 0 {
				out = append(out, UnboundTableCount{Table: edgesTable.String(), Rows: edges, Retained: retained[table]})
				refs = append(refs, edgesTable)
			}
		}
	}
	return out, refs, nil
}

// countUnboundEdges counts the catalog edges of all-zeros requirements, which
// deleting those requirements cascades to.
func countUnboundEdges(ctx context.Context, tx pgx.Tx) (int64, error) {
	var n int64
	q := "SELECT count(*) FROM " + edgesTable.Ident() + " e JOIN " + requirementsTable.Ident() +
		" r ON r.id = e.framework_requirement_id WHERE r.tenant_id = $1"
	if err := tx.QueryRow(ctx, q, uuid.Nil).Scan(&n); err != nil {
		return 0, fmt.Errorf("oauthclient: count catalog edges of all-zeros requirements: %w", err)
	}
	return n, nil
}

// retainedTables returns, for every tenant-scoped table a purge keeps, the
// reason. It starts from the self-retained tables (ledgers and tables with
// a delete-refusing trigger) and adds, until nothing changes, each table
// whose all-zeros rows a kept table references.
func retainedTables(ctx context.Context, tx pgx.Tx, selfRetained map[tableRef]string) (map[tableRef]string, error) {
	fks, err := tenantForeignKeys(ctx, tx, selfRetained)
	if err != nil {
		return nil, err
	}
	retained := map[tableRef]string{}
	for t, reason := range selfRetained {
		if reason != "" {
			retained[t] = reason
		}
	}
	for changed := true; changed; {
		changed = false
		for _, fk := range fks {
			// Retention passes from a referencing row to the row it
			// references. Requirements are the one case it also passes down: a
			// kept version (an audit period's) is never emptied.
			if fk.child == requirementsTable && fk.parent == versionsTable &&
				retained[fk.parent] != "" && retained[fk.child] == "" {
				n, err := countReferencing(ctx, tx, fk)
				if err != nil {
					return nil, err
				}
				if n > 0 {
					retained[fk.child] = fmt.Sprintf("%d row(s) belong to a retained framework version", n)
					changed = true
				}
			}
			if retained[fk.child] == "" || retained[fk.parent] != "" {
				continue
			}
			n, err := countReferencing(ctx, tx, fk)
			if err != nil {
				return nil, err
			}
			if n > 0 {
				retained[fk.parent] = fmt.Sprintf("referenced by %d retained row(s) in %s", n, fk.child)
				changed = true
			}
		}
	}
	return retained, nil
}

func tenantForeignKeys(ctx context.Context, tx pgx.Tx, tenantTables map[tableRef]string) ([]foreignKey, error) {
	all, err := wrapForeignKeys(ctx, tx)
	if err != nil {
		return nil, err
	}
	var out []foreignKey
	for _, f := range all {
		_, childScoped := tenantTables[f.Child]
		_, parentScoped := tenantTables[f.Parent]
		if childScoped && parentScoped && f.Child != f.Parent {
			out = append(out, foreignKey{child: f.Child, parent: f.Parent, childCols: f.ChildCols, parentCols: f.ParentCols})
		}
	}
	return out, nil
}

// countReferencing counts the child rows that reference an all-zeros row
// of the parent through fk.
func countReferencing(ctx context.Context, tx pgx.Tx, fk foreignKey) (int64, error) {
	on := make([]string, len(fk.childCols))
	for i := range fk.childCols {
		on[i] = "c." + pgx.Identifier{fk.childCols[i]}.Sanitize() + " = p." + pgx.Identifier{fk.parentCols[i]}.Sanitize()
	}
	q := "SELECT count(*) FROM " + fk.child.Ident() + " c JOIN " + fk.parent.Ident() + " p ON " +
		strings.Join(on, " AND ") + " WHERE p.tenant_id = $1"
	var n int64
	if err := tx.QueryRow(ctx, q, uuid.Nil).Scan(&n); err != nil {
		return 0, fmt.Errorf("oauthclient: count %s rows referencing %s: %w", fk.child, fk.parent, err)
	}
	return n, nil
}

func countUnbound(ctx context.Context, tx pgx.Tx, table tableRef) (int64, error) {
	var n int64
	q := "SELECT count(*) FROM " + table.Ident() + " WHERE tenant_id = $1"
	if err := tx.QueryRow(ctx, q, uuid.Nil).Scan(&n); err != nil {
		return 0, fmt.Errorf("oauthclient: count all-zeros rows in %s: %w", table, err)
	}
	return n, nil
}

// deleteUnbound deletes a table's all-zeros rows under a savepoint. It
// returns false, with the savepoint rolled back, when a foreign key still
// references them.
func deleteUnbound(ctx context.Context, tx pgx.Tx, table tableRef) (bool, error) {
	ok, err := tenantpurge.TryDelete(ctx, tx, "DELETE FROM "+table.Ident()+" WHERE tenant_id = $1", uuid.Nil)
	if err != nil {
		return false, fmt.Errorf("oauthclient: delete all-zeros rows in %s: %w", table, err)
	}
	return ok, nil
}

// The tenantpurge calls below return their own "tenantpurge: " errors; the
// unbound-row entry points report "oauthclient: " ones.

func wrapTenantTables(ctx context.Context, tx pgx.Tx) ([]tableRef, map[tableRef]string, error) {
	t, r, err := tenantpurge.TenantTables(ctx, tx)
	if err != nil {
		return nil, nil, fmt.Errorf("oauthclient: %w", err)
	}
	return t, r, nil
}

func wrapLedgerTotals(ctx context.Context, tx pgx.Tx) (map[string]int64, error) {
	m, err := tenantpurge.LedgerTotals(ctx, tx)
	if err != nil {
		return nil, fmt.Errorf("oauthclient: %w", err)
	}
	return m, nil
}

func wrapAppRoleExists(ctx context.Context, tx pgx.Tx) (bool, error) {
	ok, err := tenantpurge.AppRoleExists(ctx, tx)
	if err != nil {
		return false, fmt.Errorf("oauthclient: %w", err)
	}
	return ok, nil
}

func wrapForeignKeys(ctx context.Context, tx pgx.Tx) ([]tenantpurge.ForeignKey, error) {
	f, err := tenantpurge.ForeignKeys(ctx, tx)
	if err != nil {
		return nil, fmt.Errorf("oauthclient: %w", err)
	}
	return f, nil
}
