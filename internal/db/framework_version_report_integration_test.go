//go:build integration

package db_test

import (
	"context"
	"os"
	"reflect"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/mgoodric/security-atlas/internal/dbtest"
)

// scripts/report-framework-version-references.sql reports a planted row in
// every table it reads, nothing for shared or own references, and lists every
// tenant table that has a foreign key to framework_versions or
// framework_requirements.
func TestFrameworkVersionReferenceReport(t *testing.T) {
	ctx := context.Background()
	raw, err := os.ReadFile("../../scripts/report-framework-version-references.sql")
	if err != nil {
		t.Fatalf("read script: %v", err)
	}
	script := string(raw)

	pooled, err := dbtest.NewMigratePool(t).Acquire(ctx)
	if err != nil {
		t.Fatalf("acquire: %v", err)
	}
	// Hijacked so the temporary tables below die with the connection.
	conn := pooled.Hijack()
	t.Cleanup(func() { _ = conn.Close(context.Background()) })

	run := func() []string {
		results, err := conn.PgConn().Exec(ctx, script).ReadAll()
		if err != nil {
			t.Fatalf("run script: %v", err)
		}
		var rows []string
		for _, res := range results {
			for _, r := range res.Rows {
				rows = append(rows, string(r[0])+"."+string(r[1]))
			}
		}
		return rows
	}
	// Against the real schema: every table and column it names exists.
	run()

	listed := map[string]bool{}
	for _, m := range regexp.MustCompile(`SELECT '(\w+)', '(\w+)'`).FindAllStringSubmatch(script, -1) {
		listed[m[1]+"."+m[2]] = true
	}
	rows, err := conn.Query(ctx, `
		SELECT c.relname || '.' || a.attname
		FROM pg_constraint k
		JOIN pg_class c ON c.oid = k.conrelid
		JOIN pg_attribute a ON a.attrelid = k.conrelid AND a.attnum = k.conkey[1]
		WHERE k.contype = 'f' AND k.confrelid IN ('public.framework_versions'::regclass, 'public.framework_requirements'::regclass)
		  AND EXISTS (SELECT 1 FROM pg_attribute t
		              WHERE t.attrelid = c.oid AND t.attname = 'tenant_id' AND NOT t.attisdropped)`)
	if err != nil {
		t.Fatalf("list foreign keys: %v", err)
	}
	keys, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		t.Fatalf("read foreign keys: %v", err)
	}
	for _, k := range keys {
		if !listed[k] {
			t.Errorf("script does not read %s", k)
		}
	}

	// Temporary tables shadow the real ones, so each table gets one row of
	// each kind without building every parent row.
	columns := map[string][]string{"framework_versions": nil, "framework_requirements": nil}
	for ref := range listed {
		table, column, _ := strings.Cut(ref, ".")
		columns[table] = append(columns[table], column)
	}
	exec := func(sql string) {
		if _, err := conn.Exec(ctx, sql); err != nil {
			t.Fatalf("%s: %v", sql, err)
		}
	}
	for table, cols := range columns {
		ddl := "CREATE TEMP TABLE " + table + " (id uuid DEFAULT gen_random_uuid(), tenant_id uuid"
		for _, c := range cols {
			ddl += ", " + c + " uuid"
		}
		exec(ddl + ")")
	}
	const (
		owner  = "'11111111-1111-1111-1111-111111111111'"
		holder = "'22222222-2222-2222-2222-222222222222'"
		owned  = "'aaaaaaaa-0000-0000-0000-000000000001'"
		shared = "'aaaaaaaa-0000-0000-0000-000000000002'"
	)
	for _, table := range []string{"framework_versions", "framework_requirements"} {
		exec("INSERT INTO " + table + " (id, tenant_id) VALUES (" + owned + ", " + owner + "), (" + shared + ", NULL)")
	}
	var want []string
	for table, cols := range columns {
		for _, c := range cols {
			insert := "INSERT INTO " + table + " (tenant_id, " + c + ") VALUES "
			exec(insert + "(" + owner + ", " + owned + "), (" + holder + ", " + shared + ")")
			want = append(want, table+"."+c)
		}
	}
	if got := run(); len(got) != 0 {
		t.Fatalf("clean data: got %v, want no rows", got)
	}
	for table, cols := range columns {
		for _, c := range cols {
			exec("INSERT INTO " + table + " (tenant_id, " + c + ") VALUES (" + holder + ", " + owned + ")")
		}
	}
	got := run()
	slices.Sort(got)
	slices.Sort(want)
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("planted rows: got %v, want %v", got, want)
	}
}
