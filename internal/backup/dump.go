package backup

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"slices"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
)

// database is what Dump needs to open its snapshot. Both *pgxpool.Pool and
// *pgx.Conn satisfy it.
type database interface {
	querier

	BeginTx(ctx context.Context, opts pgx.TxOptions) (pgx.Tx, error)
}

// querier is the narrow read surface the dumper needs.
type querier interface {
	Query(ctx context.Context, sql string, args ...any) (pgx.Rows, error)
}

// Dump writes a pure-Go logical dump of the database reachable through db
// (D2: no pg_dump shell-out — the atlas runtime is distroless/static with no
// shell, no psql, no pg_dump, and applying the Atlas migration set requires
// the bootstrap container's psql, not the atlas binary).
//
// The dump is SELF-CONTAINED: it captures a CREATE TABLE for every public
// base table (columns + types + nullability + a per-row INSERT data section),
// so the verifier can replay it into an empty ephemeral database with no
// dependency on the migration files. The DDL captured is sufficient for the
// restore-verification smoke check (schema lands, data lands, a sentinel
// query returns); it deliberately does NOT reproduce RLS policies, functions,
// FK constraints, indexes, or sequences — those are not needed to prove a
// backup is faithfully restorable, and reproducing the full catalog is what
// the manual `pg_dump` path (slice-432 runbook) exists for. See the decisions
// log (D2) for the fidelity bound + revisit trigger.
//
// The dump runs as the BYPASSRLS migrator role, so it sees ALL tenants' rows
// — the deliberate RLS-boundary crossing the slice doc names, contained at
// the deployment privilege tier (the caller is the in-process scheduler).
//
// Everything is read in one read-only REPEATABLE READ transaction, so all
// tables show the database at a single moment and a row never appears without
// the row it refers to (#3303). Every table is locked against TRUNCATE, DROP
// and rewriting ALTERs first (see openSnapshot). The transaction stays open
// until the last row is written, so the caller bounds it with ctx.
//
// The dump streams to w as rows arrive from the server, so memory is bounded
// by the largest single row, not by the database size (#3293). On error, what
// already reached w is an incomplete dump: the caller must discard it.
func Dump(ctx context.Context, db database, w io.Writer) error {
	var tx pgx.Tx
	var err error
	// A migration can hold a table or add one while the locks are taken.
	// Nothing has been written yet, so try again.
	for attempt := 1; ; attempt++ {
		if tx, err = openSnapshot(ctx, db); err == nil {
			break
		}
		if attempt == snapshotAttempts {
			return fmt.Errorf("backup: open snapshot, %d attempts: %w", attempt, err)
		}
		select {
		case <-ctx.Done():
			return fmt.Errorf("backup: open snapshot: %w", errors.Join(ctx.Err(), err))
		case <-time.After(snapshotRetryPause):
		}
	}
	defer rollback(ctx, tx)
	return dumpSnapshot(ctx, tx, w)
}

// lockWait is how long one attempt waits for all the table locks. It is half
// of Postgres's default deadlock_timeout (1s). A migration that holds one table
// and asks for another the backup already has is in a deadlock with it, and
// Postgres aborts whichever side checks for one while it lasts. Giving up
// before the migration has waited deadlock_timeout keeps the migration alive.
// An install that sets deadlock_timeout to lockWait or less loses that.
//
// snapshotAttempts and snapshotRetryPause make up for the short wait: a table
// held for up to about 45s delays a backup and does not fail it.
var (
	snapshotAttempts   = 20
	lockWait           = 500 * time.Millisecond
	snapshotRetryPause = 2 * time.Second
)

// rollback ends a snapshot. Nothing was written to the database. Not on ctx:
// an expired deadline must not stop the locks being released.
func rollback(ctx context.Context, tx pgx.Tx) { _ = tx.Rollback(context.WithoutCancel(ctx)) }

// openSnapshot returns a transaction whose snapshot was taken with every table
// in it locked in ACCESS SHARE mode. TRUNCATE and table-rewriting ALTERs are
// not MVCC-safe: one that commits after a snapshot shows the table as empty to
// it. REPEATABLE READ takes its snapshot at the first query, so the locks come
// before any SELECT, and the list of tables to lock is read beforehand.
func openSnapshot(ctx context.Context, db database) (pgx.Tx, error) {
	locked, err := listUserTables(ctx, db)
	if err != nil {
		return nil, err
	}
	tx, err := db.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly})
	if err != nil {
		return nil, fmt.Errorf("begin: %w", err)
	}
	if err := lockTables(ctx, tx, locked); err != nil {
		rollback(ctx, tx)
		return nil, err
	}
	// The first query: the snapshot is taken here.
	tables, err := listUserTables(ctx, tx)
	if err != nil {
		rollback(ctx, tx)
		return nil, err
	}
	for _, t := range tables {
		if !slices.Contains(locked, t) {
			rollback(ctx, tx)
			return nil, fmt.Errorf("table %s was created while the tables were being locked", t)
		}
	}
	return tx, nil
}

// lockTables locks tables in one statement, waiting at most lockWait in all.
// SET and LOCK take no snapshot.
func lockTables(ctx context.Context, tx pgx.Tx, tables []string) error {
	if len(tables) == 0 {
		return nil
	}
	names := make([]string, len(tables))
	for i, t := range tables {
		names[i] = "public." + quoteIdent(t)
	}
	for _, sql := range []string{
		fmt.Sprintf("SET LOCAL statement_timeout = %d", lockWait.Milliseconds()),
		"LOCK TABLE " + strings.Join(names, ", ") + " IN ACCESS SHARE MODE",
		"SET LOCAL statement_timeout TO DEFAULT",
	} {
		if _, err := tx.Exec(ctx, sql); err != nil {
			return fmt.Errorf("lock tables: %w", err)
		}
	}
	return nil
}

// dumpSnapshot writes the dump from q, which must be a single snapshot.
func dumpSnapshot(ctx context.Context, q querier, w io.Writer) error {
	tables, err := listUserTables(ctx, q)
	if err != nil {
		return err
	}
	// bufio's error is sticky: a failed write surfaces at the next row's
	// check or at the final Flush.
	buf := bufio.NewWriterSize(w, 64<<10)
	_, _ = buf.WriteString("-- security-atlas automated logical backup (slice 510)\n")
	_, _ = buf.WriteString("-- self-contained: schema (DDL) + data; replay into an empty DB.\n")
	// Enum types first — table columns reference them by name (format_type
	// renders the bare enum name), so the type must exist before CREATE TABLE.
	enums, err := enumDDL(ctx, q)
	if err != nil {
		return fmt.Errorf("backup: enum ddl: %w", err)
	}
	_, _ = buf.WriteString(enums)
	// NOTE: the data section deliberately recreates NO foreign-key
	// constraints (tableDDL emits columns + nullability only), so there is
	// no FK ordering problem and no need for `SET session_replication_role =
	// replica` (which requires superuser/replication privilege the BYPASSRLS
	// migrator role does not hold — and must not be granted). The DDL is
	// sufficient for the restore-verification smoke check; full catalog
	// fidelity (FKs/indexes/policies) is the manual pg_dump path (slice 432).
	// Schema section first so every data INSERT has its table.
	for _, tbl := range tables {
		ddl, derr := tableDDL(ctx, q, tbl)
		if derr != nil {
			return fmt.Errorf("backup: ddl %s: %w", tbl, derr)
		}
		_, _ = buf.WriteString(ddl)
	}
	// Data section.
	for _, tbl := range tables {
		if err := dumpTableData(ctx, q, buf, tbl); err != nil {
			return fmt.Errorf("backup: dump table %s: %w", tbl, err)
		}
	}
	if err := buf.Flush(); err != nil {
		return fmt.Errorf("backup: write dump: %w", err)
	}
	return nil
}

// listUserTables returns the public-schema base tables in a stable order.
func listUserTables(ctx context.Context, q querier) ([]string, error) {
	rows, err := q.Query(ctx, `
		SELECT tablename
		FROM pg_tables
		WHERE schemaname = 'public'
		ORDER BY tablename`)
	if err != nil {
		return nil, fmt.Errorf("backup: list tables: %w", err)
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var name string
		if err := rows.Scan(&name); err != nil {
			return nil, err
		}
		out = append(out, name)
	}
	return out, rows.Err()
}

// enumDDL emits a DROP TYPE + CREATE TYPE for every public-schema enum, with
// its labels in sort order. DO-block-wrapped so a re-run is idempotent. The
// table DDL references these by bare name (via format_type), so they MUST
// precede the CREATE TABLE statements.
func enumDDL(ctx context.Context, q querier) (string, error) {
	rows, err := q.Query(ctx, `
		SELECT t.typname,
		       string_agg(quote_literal(e.enumlabel), ', ' ORDER BY e.enumsortorder)
		FROM pg_catalog.pg_type t
		JOIN pg_catalog.pg_enum e ON e.enumtypid = t.oid
		JOIN pg_catalog.pg_namespace n ON n.oid = t.typnamespace
		WHERE n.nspname = 'public'
		GROUP BY t.typname
		ORDER BY t.typname`)
	if err != nil {
		return "", fmt.Errorf("list enums: %w", err)
	}
	defer rows.Close()
	var b strings.Builder
	for rows.Next() {
		var name, labels string
		if err := rows.Scan(&name, &labels); err != nil {
			return "", err
		}
		fmt.Fprintf(&b, "DROP TYPE IF EXISTS %s CASCADE;\n", quoteIdent(name))
		fmt.Fprintf(&b, "CREATE TYPE %s AS ENUM (%s);\n", quoteIdent(name), labels)
	}
	return b.String(), rows.Err()
}

type columnDef struct {
	name     string
	dataType string
	nullable bool
}

// tableDDL emits a CREATE TABLE for one table, columns rendered with their
// formatted Postgres type and nullability.
func tableDDL(ctx context.Context, q querier, table string) (string, error) {
	cols, err := tableColumns(ctx, q, table)
	if err != nil {
		return "", err
	}
	if len(cols) == 0 {
		return "", nil
	}
	var b strings.Builder
	fmt.Fprintf(&b, "DROP TABLE IF EXISTS %s CASCADE;\n", quoteIdent(table))
	fmt.Fprintf(&b, "CREATE TABLE %s (\n", quoteIdent(table))
	for i, c := range cols {
		nn := ""
		if !c.nullable {
			nn = " NOT NULL"
		}
		comma := ","
		if i == len(cols)-1 {
			comma = ""
		}
		fmt.Fprintf(&b, "    %s %s%s%s\n", quoteIdent(c.name), c.dataType, nn, comma)
	}
	b.WriteString(");\n")
	return b.String(), nil
}

// tableColumns returns ordered columns with their formatted type +
// nullability. format_type renders the exact Postgres type (incl. enums,
// numeric(p,s), arrays).
func tableColumns(ctx context.Context, q querier, table string) ([]columnDef, error) {
	rows, err := q.Query(ctx, `
		SELECT a.attname,
		       pg_catalog.format_type(a.atttypid, a.atttypmod),
		       NOT a.attnotnull
		FROM pg_catalog.pg_attribute a
		JOIN pg_catalog.pg_class c ON c.oid = a.attrelid
		JOIN pg_catalog.pg_namespace n ON n.oid = c.relnamespace
		WHERE n.nspname = 'public' AND c.relname = $1
		  AND a.attnum > 0 AND NOT a.attisdropped
		ORDER BY a.attnum`, table)
	if err != nil {
		return nil, fmt.Errorf("list columns: %w", err)
	}
	defer rows.Close()
	var out []columnDef
	for rows.Next() {
		var c columnDef
		if err := rows.Scan(&c.name, &c.dataType, &c.nullable); err != nil {
			return nil, err
		}
		out = append(out, c)
	}
	return out, rows.Err()
}

// dumpTableData emits per-row INSERT statements for one table.
func dumpTableData(ctx context.Context, q querier, w io.Writer, table string) error {
	cols, err := tableColumns(ctx, q, table)
	if err != nil {
		return err
	}
	if len(cols) == 0 {
		return nil
	}
	qt := quoteIdent(table)
	colList := make([]string, len(cols))
	for i, c := range cols {
		colList[i] = quoteIdent(c.name)
	}
	insertCols := strings.Join(colList, ", ")
	// JSON is read as text. Decoded, a stored JSON null comes back as nil and
	// would be written as SQL NULL, which a NOT NULL column refuses (#3362).
	reads := slices.Clone(colList)
	for i, c := range cols {
		if c.dataType == "json" || c.dataType == "jsonb" {
			reads[i] += "::text"
		}
	}
	selectCols := strings.Join(reads, ", ")

	// rows.Close reads whatever the query has left. Cancelling first makes a
	// failed write stop the query instead of reading the rest of the table.
	qctx, cancel := context.WithCancel(ctx)
	defer cancel()
	rows, err := q.Query(qctx, fmt.Sprintf("SELECT %s FROM %s", selectCols, qt)) //nolint:gosec // idents quoted from pg_catalog
	if err != nil {
		return fmt.Errorf("select rows: %w", err)
	}
	defer rows.Close()

	insertPrefix := fmt.Sprintf("INSERT INTO %s (%s) VALUES ", qt, insertCols)
	for rows.Next() {
		vals, err := rows.Values()
		if err != nil {
			cancel()
			return fmt.Errorf("row values: %w", err)
		}
		lits := make([]string, len(vals))
		for i, v := range vals {
			// Pass the column's declared type so the literal is rendered +
			// cast correctly (a text[] decodes to []any just like a jsonb,
			// so the value alone is ambiguous — the column type disambiguates).
			lits[i] = sqlLiteralForType(v, cols[i].dataType)
		}
		if _, err := fmt.Fprintf(w, "%s(%s);\n", insertPrefix, strings.Join(lits, ", ")); err != nil {
			cancel()
			return fmt.Errorf("write row: %w", err)
		}
	}
	return rows.Err()
}
