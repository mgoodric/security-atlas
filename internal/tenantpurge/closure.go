package tenantpurge

import (
	"context"
	"fmt"
	"sort"
	"strconv"
	"strings"

	"github.com/jackc/pgx/v5"
)

// The closure of a delete (ADR 0032, security-atlas#3147).
//
// Deleting a catalog row (a framework, say) removes more than the row: every
// foreign key into it with ON DELETE CASCADE removes the referencing rows
// too, and those rows' own referencers cascade in turn, in other tenants'
// data and in append-only tables. A hand-written list of those tables is a
// snapshot; the next migration that adds a cascading foreign key falls out of
// it without a test failing. So the closure is computed from pg_constraint at
// run time:
//
//   - a foreign key with ON DELETE CASCADE, RESTRICT or NO ACTION pulls its
//     referencing rows into the closure (a RESTRICT or NO ACTION referencer
//     has to be deleted first, and is, in Delete);
//   - SET NULL and SET DEFAULT referencers stay, and are counted as Nulled;
//   - the walk repeats until nothing new joins, so transitive cascades and
//     cycles are covered.
//
// Each row is identified by (table, primary key) in a temporary table, and locked
// FOR UPDATE as it joins. A foreign-key insert takes a FOR KEY SHARE lock on
// the row it references, so while the caller holds the transaction a
// concurrent writer cannot add a referencer of any closure row: it blocks
// until the delete commits, then fails on the missing parent. Without the
// lock a row committed between the count and the delete would cascade away
// uncounted.

const closureTable = "_tenantpurge_closure"

// Root selects the rows a closure starts from.
type Root struct {
	Table TableRef
	// Where is a SQL predicate on Table; its parameters are $1, $2, ... of Args.
	Where string
	Args  []any
}

// ClosureTable is one table with rows in the closure.
type ClosureTable struct {
	Table string
	// Rows is every closure row in the table; TenantRows those with a
	// non-NULL tenant_id. Catalog rows (NULL tenant_id) are the difference.
	Rows       int64
	TenantRows int64
	// TenantIDs are the tenants that own the TenantRows.
	TenantIDs []string
	// Retained says why the table's tenant rows may never be deleted (an
	// append-only ledger, a delete guard), or is empty.
	Retained string
}

// ClosurePlan is what removing the root rows removes.
type ClosurePlan struct {
	Tables []ClosureTable
	// Nulled lists, per foreign-key column, the rows outside the closure
	// whose reference to a closure row is set to NULL (or its default) by the
	// delete. A tenant row in it is changed, so it needs the same consent as
	// a deleted one, and is a blocker when its table is never written to.
	Nulled []NulledColumn
	// Triggers are the user DELETE or UPDATE triggers on the closure's tables
	// and on the tables whose reference is nulled. A trigger body can write to
	// or delete from a ledger, and nothing in pg_constraint or pg_depend says
	// which, so the ledger proof cannot see it: the operator can. Informational
	// only; it is not a blocker (a delete-guard table has one by design) and
	// not part of the digest, which confirms row counts.
	Triggers []UserTrigger
}

// UserTrigger is a user-defined DELETE or UPDATE trigger on a table a delete
// touches.
type UserTrigger struct {
	Table   string `json:"table"`
	Trigger string `json:"trigger"`
	// Events is "DELETE", "UPDATE" or "DELETE,UPDATE".
	Events string `json:"events"`
	// DeleteGuard is true for a row-level BEFORE DELETE trigger: the kind
	// that makes a table RetainedDeleteTrigger, because it can refuse a row.
	DeleteGuard bool `json:"delete_guard,omitempty"`
}

// Total is every row the delete removes, catalog and tenant.
func (p ClosurePlan) Total() int64 {
	var n int64
	for _, t := range p.Tables {
		n += t.Rows
	}
	return n
}

// Blockers are tenant rows in a table that is never deleted from: a ledger
// or a table a delete trigger guards. Any one refuses the delete.
func (p ClosurePlan) Blockers() []Count {
	var out []Count
	for _, t := range p.Tables {
		if t.TenantRows > 0 && t.Retained != "" {
			out = append(out, Count{Table: t.Table, Rows: t.TenantRows, Retained: t.Retained})
		}
	}
	for _, n := range p.Nulled {
		if n.TenantRows > 0 && n.Retained != "" {
			out = append(out, Count{Table: n.Table + " (set to NULL)", Rows: n.TenantRows, Retained: n.Retained})
		}
	}
	return out
}

// TenantData is tenant rows in a table that may be deleted from, or whose
// reference to a deleted row is set to NULL. The caller decides whether it
// consents.
func (p ClosurePlan) TenantData() []Count {
	var out []Count
	for _, t := range p.Tables {
		if t.TenantRows > 0 && t.Retained == "" {
			out = append(out, Count{Table: t.Table, Rows: t.TenantRows})
		}
	}
	for _, n := range p.Nulled {
		if n.TenantRows > 0 && n.Retained == "" {
			out = append(out, Count{Table: n.Table + " (set to NULL)", Rows: n.TenantRows})
		}
	}
	return out
}

// TenantCounts is the tenant rows the delete removes, per table, with the
// tenants that own them.
func (p ClosurePlan) TenantCounts() []TenantCount {
	var out []TenantCount
	for _, t := range p.Tables {
		if t.TenantRows > 0 {
			out = append(out, TenantCount{Table: t.Table, Rows: t.TenantRows, TenantIDs: t.TenantIDs})
		}
	}
	return out
}

// Digest is the confirmation token for this plan: the row total plus a hash
// of every table's row count, its tenant share, and every nulled column's
// counts. Two plans that remove the same number of rows from different
// tables, or move rows between tenant and catalog, have different digests.
func (p ClosurePlan) Digest() string {
	entries := make([]DigestEntry, 0, 2*len(p.Tables)+2*len(p.Nulled))
	for _, t := range p.Tables {
		entries = append(entries,
			DigestEntry{Key: t.Table, Rows: t.Rows},
			DigestEntry{Key: t.Table + "#tenant", Rows: t.TenantRows})
	}
	for _, n := range p.Nulled {
		entries = append(entries,
			DigestEntry{Key: "null:" + n.Table, Rows: n.Rows},
			DigestEntry{Key: "null:" + n.Table + "#tenant", Rows: n.TenantRows})
	}
	return Digest(p.Total(), entries)
}

// Catalog is the closure's rows that belong to no tenant.
func (p ClosurePlan) Catalog() []Count {
	var out []Count
	for _, t := range p.Tables {
		if n := t.Rows - t.TenantRows; n > 0 {
			out = append(out, Count{Table: t.Table, Rows: n})
		}
	}
	return out
}

// Closure is a computed, locked closure. It holds a temporary table that
// lives until the transaction ends.
type Closure struct {
	plan    ClosurePlan
	members []TableRef
	pks     map[TableRef][]string
	ledgers ledgerProof
}

// Plan returns what the delete would remove.
func (c *Closure) Plan() ClosurePlan { return c.plan }

// PlanClosure computes the closure of root's rows on tx and locks them. Call
// Delete on the same tx to remove them. The caller owns the transaction: roll
// it back for a dry run.
func PlanClosure(ctx context.Context, tx pgx.Tx, root Root) (*Closure, error) {
	if err := SetLockTimeout(ctx, tx); err != nil {
		return nil, err
	}
	tables, selfRetained, err := TenantTables(ctx, tx)
	if err != nil {
		return nil, err
	}
	hasAppRole, err := AppRoleExists(ctx, tx)
	if err != nil {
		return nil, err
	}
	tenantScoped := map[TableRef]bool{}
	for _, t := range tables {
		tenantScoped[t] = true
		if !hasAppRole {
			selfRetained[t] = RetainedNoAppRole
		}
	}
	fks, err := ForeignKeys(ctx, tx)
	if err != nil {
		return nil, err
	}

	if _, err := tx.Exec(ctx, `CREATE TEMP TABLE `+closureTable+` (
		tbl text NOT NULL, pk text[] NOT NULL, PRIMARY KEY (tbl, pk)) ON COMMIT DROP`); err != nil {
		return nil, fmt.Errorf("tenantpurge: create closure table: %w", err)
	}

	pks := map[TableRef][]string{}
	if err := loadPK(ctx, tx, pks, root.Table); err != nil {
		return nil, err
	}
	rootName := root.Table.String()
	tag, err := tx.Exec(ctx, `INSERT INTO `+closureTable+` (tbl, pk)
		SELECT `+quoteLiteral(rootName)+`, `+identExpr("r", pks[root.Table])+` FROM `+root.Table.Ident()+
		` r WHERE `+root.Where+` FOR UPDATE`, root.Args...)
	if err != nil {
		return nil, fmt.Errorf("tenantpurge: select root rows in %s: %w", rootName, err)
	}
	if tag.RowsAffected() == 0 {
		return nil, fmt.Errorf("tenantpurge: no rows of %s match the root predicate", rootName)
	}

	member := map[TableRef]bool{root.Table: true}
	if err := refusePartitioned(ctx, tx, root.Table); err != nil {
		return nil, err
	}
	for progress := true; progress; {
		progress = false
		for _, fk := range fks {
			if !member[fk.Parent] || !followsDelete(fk) {
				continue
			}
			if !member[fk.Child] {
				if err := refusePartitioned(ctx, tx, fk.Child); err != nil {
					return nil, err
				}
				if err := loadPK(ctx, tx, pks, fk.Child); err != nil {
					return nil, err
				}
			}
			n, err := addReferencing(ctx, tx, fk, pks)
			if err != nil {
				return nil, err
			}
			if n > 0 {
				member[fk.Child] = true
				progress = true
			}
		}
	}

	c := &Closure{pks: pks}
	for t := range member {
		c.members = append(c.members, t)
	}
	sort.Slice(c.members, func(i, j int) bool { return c.members[i].String() < c.members[j].String() })
	for _, t := range c.members {
		ct, err := countClosureTable(ctx, tx, t, pks[t], tenantScoped[t], selfRetained[t])
		if err != nil {
			return nil, err
		}
		c.plan.Tables = append(c.plan.Tables, ct)
	}
	touched := map[TableRef]bool{}
	for t := range member {
		touched[t] = true
	}
	for _, fk := range fks {
		// A self-referencing key (framework_scopes.superseded_by) counts too:
		// a row outside the closure that points into it is nulled like any
		// other. countNulled leaves out the closure's own rows.
		if !member[fk.Parent] || followsDelete(fk) {
			continue
		}
		n, err := countNulled(ctx, tx, fk, pks, tenantScoped[fk.Child], selfRetained[fk.Child])
		if err != nil {
			return nil, err
		}
		if n.Rows > 0 {
			c.plan.Nulled = append(c.plan.Nulled, n)
			// The delete updates these rows, which fires the child's UPDATE
			// triggers.
			touched[fk.Child] = true
		}
	}
	if c.plan.Triggers, err = UserTriggers(ctx, tx, sortedRefs(touched)); err != nil {
		return nil, err
	}
	if c.ledgers, err = snapshotLedgers(ctx, tx, member, fks, pks, tenantScoped, selfRetained); err != nil {
		return nil, err
	}
	return c, nil
}

// Delete removes the closure's rows: referencers that block the delete go
// first (retried until their own referencers are gone), then the rest cascades
// from the root. It proves every closure row is gone and no ledger's tenant
// rows changed. On failure the caller rolls the transaction back.
func (c *Closure) Delete(ctx context.Context, tx pgx.Tx) error {
	pending := append([]TableRef(nil), c.members...)
	for len(pending) > 0 {
		var blocked []TableRef
		for _, t := range pending {
			ok, err := deleteClosureRows(ctx, tx, t, c.pks[t])
			if err != nil {
				return err
			}
			if !ok {
				blocked = append(blocked, t)
			}
		}
		if len(blocked) == len(pending) {
			names := make([]string, len(blocked))
			for i, b := range blocked {
				names[i] = b.String()
			}
			return fmt.Errorf("tenantpurge: delete made no progress; rows in %s are still referenced by a foreign key", strings.Join(names, ", "))
		}
		pending = blocked
	}
	for _, t := range c.members {
		var left int64
		if err := tx.QueryRow(ctx, `SELECT count(*) FROM `+t.Ident()+` t WHERE `+identExpr("t", c.pks[t])+` IN (
			SELECT pk FROM `+closureTable+` WHERE tbl = $1)`, t.String()).Scan(&left); err != nil {
			return fmt.Errorf("tenantpurge: verify %s: %w", t, err)
		}
		if left != 0 {
			return fmt.Errorf("tenantpurge: delete left %d row(s) in %s", left, t)
		}
	}
	return c.ledgers.verify(ctx, tx)
}

// followsDelete reports whether deleting a parent row deletes or blocks on
// the child rows that reference it: cascade, restrict and no action do; set
// null and set default leave the child.
func followsDelete(fk ForeignKey) bool {
	switch fk.OnDelete {
	case "c", "r", "a":
		return true
	}
	return false
}

func quoteLiteral(s string) string { return "'" + strings.ReplaceAll(s, "'", "''") + "'" }

// identExpr is a row's primary-key identity as a text[], for the alias. A
// row's ctid is not an identity: a cascade that updates it (SET NULL on
// frameworks.latest_version_id) moves it to a new ctid.
func identExpr(alias string, pk []string) string {
	parts := make([]string, len(pk))
	for i, c := range pk {
		parts[i] = alias + "." + pgx.Identifier{c}.Sanitize() + "::text"
	}
	return "ARRAY[" + strings.Join(parts, ", ") + "]"
}

// loadPK reads t's primary-key columns into pks, once. A table without a
// primary key cannot be walked, so it fails closed.
func loadPK(ctx context.Context, tx pgx.Tx, pks map[TableRef][]string, t TableRef) error {
	if _, ok := pks[t]; ok {
		return nil
	}
	cols, err := pkColumns(ctx, tx, t)
	if err != nil {
		return err
	}
	if len(cols) == 0 {
		return fmt.Errorf("tenantpurge: %s has no primary key; the closure walk cannot identify its rows", t)
	}
	pks[t] = cols
	return nil
}

// pkColumns returns t's primary-key columns in key order, or none.
func pkColumns(ctx context.Context, tx pgx.Tx, t TableRef) ([]string, error) {
	var cols []string
	if err := tx.QueryRow(ctx, `SELECT COALESCE(array_agg(a.attname ORDER BY k.ord), '{}')
		FROM pg_index i
		CROSS JOIN LATERAL unnest(i.indkey) WITH ORDINALITY AS k(attnum, ord)
		JOIN pg_attribute a ON a.attrelid = i.indrelid AND a.attnum = k.attnum
		WHERE i.indrelid = $1::regclass AND i.indisprimary`, t.Ident()).Scan(&cols); err != nil {
		return nil, fmt.Errorf("tenantpurge: primary key of %s: %w", t, err)
	}
	return cols, nil
}

// refusePartitioned fails closed on a partitioned table: the delete and the
// lock walk are written for ordinary tables.
func refusePartitioned(ctx context.Context, tx pgx.Tx, t TableRef) error {
	var kind string
	if err := tx.QueryRow(ctx, `SELECT relkind::text FROM pg_class WHERE oid = $1::regclass`, t.Ident()).Scan(&kind); err != nil {
		return fmt.Errorf("tenantpurge: look up %s: %w", t, err)
	}
	if kind == "p" {
		return fmt.Errorf("tenantpurge: %s is partitioned; the closure walk does not support partitioned tables", t)
	}
	return nil
}

func joinOn(fk ForeignKey, child, parent string) string {
	on := make([]string, len(fk.ChildCols))
	for i := range fk.ChildCols {
		on[i] = child + "." + pgx.Identifier{fk.ChildCols[i]}.Sanitize() + " = " + parent + "." + pgx.Identifier{fk.ParentCols[i]}.Sanitize()
	}
	return strings.Join(on, " AND ")
}

// addReferencing adds, and locks, the child rows that reference a closure row
// of the parent through fk and are not yet in the closure.
func addReferencing(ctx context.Context, tx pgx.Tx, fk ForeignKey, pks map[TableRef][]string) (int64, error) {
	q := `INSERT INTO ` + closureTable + ` (tbl, pk)
		SELECT $1, ` + identExpr("c", pks[fk.Child]) + ` FROM ` + fk.Child.Ident() + ` c
		WHERE EXISTS (SELECT 1 FROM ` + fk.Parent.Ident() + ` p JOIN ` + closureTable + ` x
		              ON x.tbl = $2 AND x.pk = ` + identExpr("p", pks[fk.Parent]) + ` WHERE ` + joinOn(fk, "c", "p") + `)
		  AND NOT EXISTS (SELECT 1 FROM ` + closureTable + ` y WHERE y.tbl = $1 AND y.pk = ` + identExpr("c", pks[fk.Child]) + `)
		FOR UPDATE OF c`
	tag, err := tx.Exec(ctx, q, fk.Child.String(), fk.Parent.String())
	if err != nil {
		return 0, fmt.Errorf("tenantpurge: walk %s -> %s: %w", fk.Child, fk.Parent, err)
	}
	return tag.RowsAffected(), nil
}

// countNulled counts child rows outside the closure that reference a closure
// row through a SET NULL / SET DEFAULT foreign key.
func countNulled(ctx context.Context, tx pgx.Tx, fk ForeignKey, pks map[TableRef][]string, tenantScoped bool, retained string) (NulledColumn, error) {
	out := NulledColumn{Table: fk.Child.String() + "." + strings.Join(fk.ChildCols, ","), Retained: retained}
	if err := loadPK(ctx, tx, pks, fk.Child); err != nil {
		return out, err
	}
	tenantExprs := "0, NULL::text[]"
	if tenantScoped {
		tenantExprs = "count(c.tenant_id), array_agg(DISTINCT c.tenant_id::text ORDER BY c.tenant_id::text) FILTER (WHERE c.tenant_id IS NOT NULL)"
	}
	q := `SELECT count(*), ` + tenantExprs + ` FROM ` + fk.Child.Ident() + ` c
		WHERE EXISTS (SELECT 1 FROM ` + fk.Parent.Ident() + ` p JOIN ` + closureTable + ` x
		              ON x.tbl = $2 AND x.pk = ` + identExpr("p", pks[fk.Parent]) + ` WHERE ` + joinOn(fk, "c", "p") + `)
		  AND NOT EXISTS (SELECT 1 FROM ` + closureTable + ` y WHERE y.tbl = $1 AND y.pk = ` + identExpr("c", pks[fk.Child]) + `)`
	if err := tx.QueryRow(ctx, q, fk.Child.String(), fk.Parent.String()).Scan(&out.Rows, &out.TenantRows, &out.TenantIDs); err != nil {
		return out, fmt.Errorf("tenantpurge: count %s rows nulled via %s: %w", fk.Child, fk.Parent, err)
	}
	return out, nil
}

func countClosureTable(ctx context.Context, tx pgx.Tx, t TableRef, pk []string, tenantScoped bool, retained string) (ClosureTable, error) {
	tenantExprs := "0, NULL::text[]"
	if tenantScoped {
		tenantExprs = "count(t.tenant_id), array_agg(DISTINCT t.tenant_id::text ORDER BY t.tenant_id::text) FILTER (WHERE t.tenant_id IS NOT NULL)"
	}
	q := `SELECT count(*), ` + tenantExprs + ` FROM ` + t.Ident() + ` t WHERE ` + identExpr("t", pk) + ` IN (
		SELECT pk FROM ` + closureTable + ` WHERE tbl = $1)`
	ct := ClosureTable{Table: t.String(), Retained: retained}
	if err := tx.QueryRow(ctx, q, t.String()).Scan(&ct.Rows, &ct.TenantRows, &ct.TenantIDs); err != nil {
		return ClosureTable{}, fmt.Errorf("tenantpurge: count closure rows in %s: %w", t, err)
	}
	return ct, nil
}

const ledgerTable = "_tenantpurge_ledger"

// ledgerProof is what a delete is later checked against to show it removed no
// ledger row. It is the id of every tenant-owned row in each ledger table the
// delete can reach (a closure member, or a table with a foreign key into one),
// taken at plan time; a table without a primary key falls back to its row
// count. A catalog row in a ledger-classified table (the framework catalog,
// which atlas_app cannot delete from) is what a framework delete removes, so
// only tenant rows prove a ledger untouched.
//
// Identity, not a count, because a count balances: a delete that removed one
// ledger row while a concurrent writer appended another would pass it.
//
// Only the rows the delete can reach are identified: a ledger row in the
// closure, or one with a foreign key into it. A whole-table identity would
// copy every tenant row of a large ledger (evidence_records) on every delete.
//
// What this does not see: a ledger that only a trigger body writes to or
// deletes from. Neither pg_constraint nor pg_depend records what a plpgsql
// body touches, so there is no catalog signal to reach it by. The plan lists
// the user triggers on the tables a delete touches (ClosurePlan.Triggers) so
// an operator can see that such a write is possible; the proof itself does
// not cover it. It is a backstop behind ClosurePlan.Blockers(), which refuses
// before any write, and is not the only guard (#3172, #3189).
type ledgerProof struct {
	byID   map[TableRef][]string // ledger tables identified by primary key
	counts map[TableRef]int64    // ledger tables with no primary key
}

func snapshotLedgers(ctx context.Context, tx pgx.Tx, member map[TableRef]bool, fks []ForeignKey, pks map[TableRef][]string, tenantScoped map[TableRef]bool, retained map[TableRef]string) (ledgerProof, error) {
	reach := map[TableRef]bool{}
	for t := range member {
		reach[t] = true
	}
	for _, fk := range fks {
		if member[fk.Parent] {
			reach[fk.Child] = true
		}
	}
	proof := ledgerProof{byID: map[TableRef][]string{}, counts: map[TableRef]int64{}}
	if _, err := tx.Exec(ctx, `CREATE TEMP TABLE `+ledgerTable+` (
		tbl text NOT NULL, pk text[] NOT NULL, PRIMARY KEY (tbl, pk)) ON COMMIT DROP`); err != nil {
		return proof, fmt.Errorf("tenantpurge: create ledger snapshot: %w", err)
	}
	var tables []TableRef
	for t := range tenantScoped {
		if retained[t] != "" && reach[t] {
			tables = append(tables, t)
		}
	}
	sort.Slice(tables, func(i, j int) bool { return tables[i].String() < tables[j].String() })
	for _, t := range tables {
		cols, err := pkColumns(ctx, tx, t)
		if err != nil {
			return proof, err
		}
		if len(cols) == 0 {
			var n int64
			if err := tx.QueryRow(ctx, `SELECT count(tenant_id) FROM `+t.Ident()).Scan(&n); err != nil {
				return proof, fmt.Errorf("tenantpurge: count tenant rows in %s: %w", t, err)
			}
			proof.counts[t] = n
			continue
		}
		// Only rows the delete can reach: a closure row of t, or a row with a
		// foreign key into a closure row. The latter are deleted, nulled, or
		// block the delete, and so are the ones a ledger proof has to watch.
		var reachable []string
		args := []any{t.String()}
		if member[t] {
			reachable = append(reachable, identExpr("t", cols)+` IN (SELECT pk FROM `+closureTable+` WHERE tbl = $1)`)
		}
		for _, fk := range fks {
			if fk.Child != t || !member[fk.Parent] {
				continue
			}
			args = append(args, fk.Parent.String())
			reachable = append(reachable, `EXISTS (SELECT 1 FROM `+fk.Parent.Ident()+` p JOIN `+closureTable+` x
				ON x.tbl = $`+strconv.Itoa(len(args))+` AND x.pk = `+identExpr("p", pks[fk.Parent])+` WHERE `+joinOn(fk, "t", "p")+`)`)
		}
		if _, err := tx.Exec(ctx, `INSERT INTO `+ledgerTable+` (tbl, pk)
			SELECT $1, `+identExpr("t", cols)+` FROM `+t.Ident()+` t WHERE t.tenant_id IS NOT NULL
			AND (`+strings.Join(reachable, " OR ")+`)`, args...); err != nil {
			return proof, fmt.Errorf("tenantpurge: snapshot tenant rows of %s: %w", t, err)
		}
		proof.byID[t] = cols
	}
	return proof, nil
}

// verify fails when any ledger row present at plan time is gone, or a
// primary-key-less ledger has fewer tenant rows. Rows appended since, by the
// delete's own guard triggers or by other writers, pass.
func (p ledgerProof) verify(ctx context.Context, tx pgx.Tx) error {
	for t, cols := range p.byID {
		var gone int64
		if err := tx.QueryRow(ctx, `SELECT count(*) FROM `+ledgerTable+` x WHERE x.tbl = $1
			AND NOT EXISTS (SELECT 1 FROM `+t.Ident()+` t WHERE `+identExpr("t", cols)+` = x.pk)`, t.String()).Scan(&gone); err != nil {
			return fmt.Errorf("tenantpurge: verify ledger %s: %w", t, err)
		}
		if gone != 0 {
			return fmt.Errorf("tenantpurge: delete removed %d tenant row(s) from ledger table %s", gone, t)
		}
	}
	for t, before := range p.counts {
		var after int64
		if err := tx.QueryRow(ctx, `SELECT count(tenant_id) FROM `+t.Ident()).Scan(&after); err != nil {
			return fmt.Errorf("tenantpurge: count tenant rows in %s: %w", t, err)
		}
		if err := CompareLedgerNotShrunk(map[string]int64{t.String(): before}, map[string]int64{t.String(): after}); err != nil {
			return err
		}
	}
	return nil
}

// deleteClosureRows deletes a table's closure rows under a savepoint. It
// returns false, with the savepoint rolled back, when a foreign key still
// references them.
func deleteClosureRows(ctx context.Context, tx pgx.Tx, t TableRef, pk []string) (bool, error) {
	ok, err := TryDelete(ctx, tx, `DELETE FROM `+t.Ident()+` d WHERE `+identExpr("d", pk)+` IN (
		SELECT pk FROM `+closureTable+` WHERE tbl = $1)`, t.String())
	if err != nil {
		return false, fmt.Errorf("tenantpurge: delete rows in %s: %w", t, err)
	}
	return ok, nil
}

func sortedRefs(set map[TableRef]bool) []TableRef {
	out := make([]TableRef, 0, len(set))
	for t := range set {
		out = append(out, t)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].String() < out[j].String() })
	return out
}

// UserTriggers lists the enabled, user-defined DELETE or UPDATE triggers on
// tables. Internal triggers (the ones enforcing foreign keys) are left out. A
// row-level BEFORE DELETE trigger is flagged DeleteGuard, the same predicate
// tenantTablesSQL uses to retain a table.
func UserTriggers(ctx context.Context, tx pgx.Tx, tables []TableRef) ([]UserTrigger, error) {
	idents := make([]string, len(tables))
	for i, t := range tables {
		idents[i] = t.Ident()
	}
	rows, err := tx.Query(ctx, `SELECT n.nspname, c.relname, g.tgname,
			concat_ws(',', CASE WHEN (g.tgtype & 8) <> 0 THEN 'DELETE' END, CASE WHEN (g.tgtype & 16) <> 0 THEN 'UPDATE' END),
			(g.tgtype & 1) <> 0 AND (g.tgtype & 2) <> 0 AND (g.tgtype & 8) <> 0
		FROM pg_trigger g
		JOIN pg_class c ON c.oid = g.tgrelid
		JOIN pg_namespace n ON n.oid = c.relnamespace
		WHERE g.tgrelid IN (SELECT x::regclass FROM unnest($1::text[]) x)
		  AND NOT g.tgisinternal AND g.tgenabled <> 'D' AND (g.tgtype & 24) <> 0
		ORDER BY n.nspname, c.relname, g.tgname`, idents)
	if err != nil {
		return nil, fmt.Errorf("tenantpurge: list user triggers: %w", err)
	}
	defer rows.Close()
	var out []UserTrigger
	for rows.Next() {
		var (
			t      TableRef
			name   string
			events string
			guard  bool
		)
		if err := rows.Scan(&t.Schema, &t.Name, &name, &events, &guard); err != nil {
			return nil, fmt.Errorf("tenantpurge: list user triggers: %w", err)
		}
		out = append(out, UserTrigger{Table: t.String(), Trigger: name, Events: events, DeleteGuard: guard})
	}
	return out, rows.Err()
}

// Describe is the trigger's events, with " (delete guard)" appended for a
// guard, for the dry-run printers.
func (u UserTrigger) Describe() string {
	if u.DeleteGuard {
		return u.Events + " (delete guard)"
	}
	return u.Events
}
