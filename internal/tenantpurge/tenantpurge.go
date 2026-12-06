// Package tenantpurge holds what every destructive, cross-tenant delete on the
// BYPASSRLS (atlas_migrate) connection shares (ADR 0032): the runtime
// classification of tenant-scoped tables into append-only ledgers and
// delete-guarded tables, the walk over foreign keys, the proof that no
// ledger changed, and the tenant_data_purges record.
//
// It was extracted from internal/auth/oauthclient's unbound-row purge
// (security-atlas#1876) so a second purge, the framework delete
// (security-atlas#3147), does not grow a second mechanism.
package tenantpurge

import (
	"context"
	"encoding/json"
	"fmt"
	"sort"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
)

// RetainedLedger is the reason given for an append-only ledger table.
const RetainedLedger = "append-only ledger (ADR-0012, tombstone only)"

// RetainedDeleteTrigger is the reason given for a table atlas_app may
// delete from but a BEFORE DELETE row trigger guards, so some of its rows
// cannot be deleted. audit_periods is the case today: its trigger refuses a
// frozen period for every role (#3081), and a purge never disables it, so
// it keeps the table whole rather than delete open periods only (#3081 D5).
const RetainedDeleteTrigger = "a BEFORE DELETE trigger guards its rows (e.g. a frozen audit period, #3081)"

// RetainedNoAppRole is the reason given for every table when the database
// has no atlas_app role. Two of the three ledger signals ask what atlas_app
// may delete, so without the role no table can be told apart from a ledger,
// and a purge keeps them all.
const RetainedNoAppRole = "no atlas_app role: cannot classify, keeping all"

// Count is one table and how many rows a purge reads or removes. Retained is
// empty when a purge deletes the rows, and otherwise says why it keeps them.
type Count struct {
	Table    string `json:"table"`
	Rows     int64  `json:"rows"`
	Retained string `json:"retained,omitempty"`
}

// TableRef names a table.
type TableRef struct{ Schema, Name string }

// Ident is the table as a quoted SQL identifier.
func (t TableRef) Ident() string { return pgx.Identifier{t.Schema, t.Name}.Sanitize() }

// String is the table's display name: bare in public, qualified elsewhere.
func (t TableRef) String() string {
	if t.Schema == "public" {
		return t.Name
	}
	return t.Schema + "." + t.Name
}

// tenantTablesSQL lists every ordinary or partitioned table (never a single
// partition, which its parent already counts) outside the system schemas
// that has a uuid tenant_id column, and whether a purge keeps it. Any one
// of three signals keeps it, so an unsure classification retains:
//
//   - no permissive RLS policy allows DELETE (a restrictive policy only
//     narrows what a permissive one grants; on its own it allows nothing);
//   - atlas_app has no DELETE privilege on it, or there is no atlas_app
//     role to ask about;
//   - a user BEFORE DELETE row trigger.
//
// The first two make it 'ledger'. The trigger alone makes it
// 'delete_trigger': atlas_app may delete from it, but the trigger can
// refuse a row. Any other table gets the empty string.
const tenantTablesSQL = `
SELECT n.nspname, c.relname,
       CASE WHEN NOT EXISTS (
           SELECT 1 FROM pg_policy p
           WHERE p.polrelid = c.oid AND p.polcmd IN ('d', '*')
             AND p.polpermissive
       ) OR NOT EXISTS (
           SELECT 1 FROM pg_roles r
           WHERE r.rolname = 'atlas_app'
             AND has_table_privilege(r.oid, c.oid, 'DELETE')
       ) THEN 'ledger'
       WHEN EXISTS (
           SELECT 1 FROM pg_trigger tg
           WHERE tg.tgrelid = c.oid AND NOT tg.tgisinternal
             AND (tg.tgtype & 1) <> 0  -- ROW
             AND (tg.tgtype & 2) <> 0  -- BEFORE
             AND (tg.tgtype & 8) <> 0  -- DELETE
       ) THEN 'delete_trigger'
       ELSE '' END AS retained_kind
FROM pg_class c
JOIN pg_namespace n ON n.oid = c.relnamespace
JOIN pg_attribute a ON a.attrelid = c.oid
WHERE n.nspname NOT IN ('pg_catalog', 'information_schema')
  AND n.nspname NOT LIKE 'pg\_toast%'
  AND n.nspname NOT LIKE 'pg\_temp\_%'
  AND c.relkind IN ('r', 'p')
  AND NOT c.relispartition
  AND a.attname = 'tenant_id'
  AND NOT a.attisdropped
  AND a.atttypid = 'uuid'::regtype
ORDER BY n.nspname, c.relname`

// TenantTables returns every tenant-scoped table and, keyed by each, the
// reason a purge keeps it (RetainedLedger or RetainedDeleteTrigger), or ""
// when a purge may delete from it.
func TenantTables(ctx context.Context, tx pgx.Tx) ([]TableRef, map[TableRef]string, error) {
	rows, err := tx.Query(ctx, tenantTablesSQL)
	if err != nil {
		return nil, nil, fmt.Errorf("tenantpurge: list tenant-scoped tables: %w", err)
	}
	defer rows.Close()
	var tables []TableRef
	selfRetained := map[TableRef]string{}
	for rows.Next() {
		var (
			t    TableRef
			kind string
		)
		if err := rows.Scan(&t.Schema, &t.Name, &kind); err != nil {
			return nil, nil, fmt.Errorf("tenantpurge: list tenant-scoped tables: %w", err)
		}
		tables = append(tables, t)
		selfRetained[t] = RetainedReason(kind)
	}
	if err := rows.Err(); err != nil {
		return nil, nil, fmt.Errorf("tenantpurge: list tenant-scoped tables: %w", err)
	}
	return tables, selfRetained, nil
}

// RetainedReason maps tenantTablesSQL's retained_kind column to a Retained
// reason. An unknown kind retains as a ledger, so a classification this code
// does not recognise fails closed.
func RetainedReason(kind string) string {
	switch kind {
	case "":
		return ""
	case "delete_trigger":
		return RetainedDeleteTrigger
	default:
		return RetainedLedger
	}
}

// AppRoleExists reports whether the database has an atlas_app role.
func AppRoleExists(ctx context.Context, tx pgx.Tx) (bool, error) {
	var ok bool
	if err := tx.QueryRow(ctx, "SELECT EXISTS (SELECT 1 FROM pg_roles WHERE rolname = 'atlas_app')").Scan(&ok); err != nil {
		return false, fmt.Errorf("tenantpurge: look up atlas_app role: %w", err)
	}
	return ok, nil
}

// ForeignKey is one foreign key, with its column pairs in key order.
// OnDelete is pg_constraint.confdeltype: 'a' no action, 'r' restrict,
// 'c' cascade, 'n' set null, 'd' set default.
type ForeignKey struct {
	Child, Parent         TableRef
	ChildCols, ParentCols []string
	OnDelete              string
}

// foreignKeysSQL lists every foreign key, with its column pairs in key order.
const foreignKeysSQL = `
SELECT cn.nspname, cc.relname, pn.nspname, pc.relname,
       array_agg(ca.attname ORDER BY k.ord), array_agg(pa.attname ORDER BY k.ord),
       con.confdeltype::text
FROM pg_constraint con
CROSS JOIN LATERAL unnest(con.conkey, con.confkey) WITH ORDINALITY AS k(ck, pk, ord)
JOIN pg_class cc ON cc.oid = con.conrelid
JOIN pg_namespace cn ON cn.oid = cc.relnamespace
JOIN pg_class pc ON pc.oid = con.confrelid
JOIN pg_namespace pn ON pn.oid = pc.relnamespace
JOIN pg_attribute ca ON ca.attrelid = con.conrelid AND ca.attnum = k.ck
JOIN pg_attribute pa ON pa.attrelid = con.confrelid AND pa.attnum = k.pk
WHERE con.contype = 'f'
GROUP BY con.oid, cn.nspname, cc.relname, pn.nspname, pc.relname, con.confdeltype
ORDER BY 1, 2, 3, 4`

// ForeignKeys returns every foreign key in the database, ordered by child
// then parent table. Partitioned tables' per-partition copies of a key are
// included; callers that care filter them.
func ForeignKeys(ctx context.Context, tx pgx.Tx) ([]ForeignKey, error) {
	rows, err := tx.Query(ctx, foreignKeysSQL)
	if err != nil {
		return nil, fmt.Errorf("tenantpurge: list foreign keys: %w", err)
	}
	defer rows.Close()
	var out []ForeignKey
	for rows.Next() {
		var fk ForeignKey
		if err := rows.Scan(&fk.Child.Schema, &fk.Child.Name, &fk.Parent.Schema, &fk.Parent.Name,
			&fk.ChildCols, &fk.ParentCols, &fk.OnDelete); err != nil {
			return nil, fmt.Errorf("tenantpurge: list foreign keys: %w", err)
		}
		out = append(out, fk)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("tenantpurge: list foreign keys: %w", err)
	}
	sort.SliceStable(out, func(i, j int) bool { return out[i].Child.String() < out[j].Child.String() })
	return out, nil
}

// LedgerTotals counts every row, in every tenant, of each ledger table, so
// a purge can prove no foreign-key cascade reached a ledger by any path.
func LedgerTotals(ctx context.Context, tx pgx.Tx) (map[string]int64, error) {
	tables, selfRetained, err := TenantTables(ctx, tx)
	if err != nil {
		return nil, err
	}
	out := map[string]int64{}
	for _, t := range tables {
		if selfRetained[t] == "" {
			continue
		}
		var n int64
		if err := tx.QueryRow(ctx, "SELECT count(*) FROM "+t.Ident()).Scan(&n); err != nil {
			return nil, fmt.Errorf("tenantpurge: count rows in %s: %w", t, err)
		}
		out[t.String()] = n
	}
	return out, nil
}

// CompareLedgerTotals fails when any table in before has a different row
// count in after.
func CompareLedgerTotals(before, after map[string]int64) error {
	for table, n := range before {
		if after[table] != n {
			return fmt.Errorf("tenantpurge: purge changed ledger table %s (%d rows across all tenants, now %d)",
				table, n, after[table])
		}
	}
	return nil
}

// CompareLedgerNotShrunk fails when any table in before has fewer rows in
// after. A delete that runs under READ COMMITTED sees other transactions'
// appends, and a delete's own guard triggers append to audit ledgers (the
// overlay-edge audit log); neither is a ledger losing rows, so growth passes.
func CompareLedgerNotShrunk(before, after map[string]int64) error {
	for table, n := range before {
		if after[table] < n {
			return fmt.Errorf("tenantpurge: delete shrank ledger table %s (%d tenant rows before, %d now)",
				table, n, after[table])
		}
	}
	return nil
}

// Kind values for tenant_data_purges.kind.
const (
	KindUnboundRows     = "unbound_rows"
	KindFrameworkDelete = "framework_delete"
)

// Record is one tenant_data_purges row.
type Record struct {
	Kind     string
	Subject  string
	OSUser   string
	Purged   []Count
	Retained []Count
}

// RecordPurge writes the record in tx and returns its id. A committed purge
// always leaves one; a rolled-back purge leaves none.
func RecordPurge(ctx context.Context, tx pgx.Tx, r Record) (uuid.UUID, error) {
	purged, err := json.Marshal(NonNil(r.Purged))
	if err != nil {
		return uuid.Nil, fmt.Errorf("tenantpurge: encode purge record: %w", err)
	}
	retained, err := json.Marshal(NonNil(r.Retained))
	if err != nil {
		return uuid.Nil, fmt.Errorf("tenantpurge: encode purge record: %w", err)
	}
	var id uuid.UUID
	if err := tx.QueryRow(ctx,
		`INSERT INTO tenant_data_purges (kind, subject, os_user, purged, retained, total_rows)
		 VALUES ($1, $2, $3, $4, $5, $6) RETURNING id`,
		r.Kind, r.Subject, r.OSUser, purged, retained, PurgeableRows(r.Purged),
	).Scan(&id); err != nil {
		return uuid.Nil, fmt.Errorf("tenantpurge: record purge: %w", err)
	}
	return id, nil
}

// PurgeableRows sums the rows a purge would delete: those in tables that
// are not retained.
func PurgeableRows(counts []Count) int64 {
	var total int64
	for _, c := range counts {
		if c.Retained == "" {
			total += c.Rows
		}
	}
	return total
}

// NonNil returns c, or an empty slice for nil, so JSON encodes [] not null.
func NonNil(c []Count) []Count {
	if c == nil {
		return []Count{}
	}
	return c
}
