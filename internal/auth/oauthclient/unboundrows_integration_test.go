//go:build integration

// Integration tests for security-atlas#1876: rows left in the all-zeros
// tenant by OAuth clients that were unbound before #1739.
//
//   - SelfRetainedTables classifies every append-only table (the evidence ledger,
//     every *_audit / *_audit_log / *_log table) as a ledger, so a new one
//     the schema rule misses fails here.
//   - ListUnboundRows counts all-zeros rows per tenant-scoped table, ignores
//     other tenants' rows, and marks ledger tables, and tables whose rows a
//     ledger row references, as retained.
//   - PurgeUnboundRows refuses a confirmation that does not match the
//     purgeable total and deletes nothing.
//   - PurgeUnboundRows deletes a parent after the child rows that reference
//     it (populations before samples by name, so the first pass trips the
//     composite foreign key), spares other tenants, and writes an
//     append-only tenant_data_purges row.
//   - PurgeUnboundRows keeps ledger rows and the parents they reference.
//
// Each test runs inside a transaction on the BYPASSRLS migrate pool and
// rolls it back, so the purge never touches rows outside the test, even
// all-zeros rows another suite left behind.
package oauthclient_test

import (
	"context"
	"encoding/json"
	"errors"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/mgoodric/security-atlas/internal/auth/oauthclient"
	"github.com/mgoodric/security-atlas/internal/dbtest"
	"github.com/mgoodric/security-atlas/internal/tenantpurge"
)

// beginRolledBack opens a REPEATABLE READ transaction on the migrate pool
// that is rolled back when the test ends.
func beginRolledBack(t *testing.T) pgx.Tx {
	t.Helper()
	ctx := context.Background()
	tx, err := dbtest.NewMigratePool(t).BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.RepeatableRead})
	if err != nil {
		t.Fatalf("begin: %v", err)
	}
	t.Cleanup(func() { _ = tx.Rollback(context.Background()) })
	return tx
}

func seedControl(t *testing.T, tx pgx.Tx, tenant uuid.UUID) uuid.UUID {
	t.Helper()
	id := uuid.New()
	if _, err := tx.Exec(context.Background(),
		`INSERT INTO controls (id, tenant_id, title, control_family, implementation_type, bundle_id)
		 VALUES ($1, $2, 'unbound-rows test', 'IAC', 'manual_attested', $3)`, id, tenant, "unbound-rows-"+id.String(),
	); err != nil {
		t.Fatalf("insert control: %v", err)
	}
	return id
}

func seedEvidence(t *testing.T, tx pgx.Tx, tenant, control uuid.UUID) {
	t.Helper()
	if _, err := tx.Exec(context.Background(),
		`INSERT INTO evidence_records (id, tenant_id, control_id, control_ref, observed_at, provenance, result, hash)
		 VALUES ($1, $2, $3, 'IAC-01', now(), '{}'::jsonb, 'pass', 'sha256:test')`, uuid.New(), tenant, control,
	); err != nil {
		t.Fatalf("insert evidence: %v", err)
	}
}

// seedPopulationWithSample inserts a population on control and a sample
// drawn from it, both in tenant. samples references populations with
// RESTRICT, and both sort after controls, so a purge must delete samples
// before populations whether or not controls is retained.
func seedPopulationWithSample(t *testing.T, tx pgx.Tx, tenant, control uuid.UUID) {
	t.Helper()
	ctx := context.Background()
	pop := uuid.New()
	if _, err := tx.Exec(ctx,
		`INSERT INTO populations (id, tenant_id, control_id, scope_predicate, time_window_start, time_window_end, created_by)
		 VALUES ($1, $2, $3, '{}'::jsonb, now() - interval '1 day', now(), 'unbound-rows-test')`, pop, tenant, control,
	); err != nil {
		t.Fatalf("insert population: %v", err)
	}
	if _, err := tx.Exec(ctx,
		`INSERT INTO samples (id, tenant_id, population_id, n, seed, created_by)
		 VALUES ($1, $2, $3, 1, 'seed', 'unbound-rows-test')`, uuid.New(), tenant, pop,
	); err != nil {
		t.Fatalf("insert sample: %v", err)
	}
}

func seedRisk(t *testing.T, tx pgx.Tx, tenant uuid.UUID) {
	t.Helper()
	if _, err := tx.Exec(context.Background(),
		`INSERT INTO risks (id, tenant_id, title, category_id) VALUES ($1, $2, 'unbound-rows test', risk_category_id($2, 'operational'))`,
		uuid.New(), tenant,
	); err != nil {
		t.Fatalf("insert risk: %v", err)
	}
}

func find(counts []oauthclient.UnboundTableCount, table string) oauthclient.UnboundTableCount {
	for _, c := range counts {
		if c.Table == table {
			return c
		}
	}
	return oauthclient.UnboundTableCount{Table: table}
}

func countTenantRows(t *testing.T, tx pgx.Tx, table string, tenant uuid.UUID) int64 {
	t.Helper()
	var n int64
	if err := tx.QueryRow(context.Background(),
		"SELECT count(*) FROM "+pgx.Identifier{table}.Sanitize()+" WHERE tenant_id = $1", tenant,
	).Scan(&n); err != nil {
		t.Fatalf("count %s: %v", table, err)
	}
	return n
}

// knownLedgers are append-only tables named by ADR-0012 or guarded by a
// delete-refusing trigger. ledgerName catches the audit logs.
var (
	knownLedgers = []string{
		"evidence_records", "evidence_audit_log", "control_evaluations", "control_drift_snapshots",
		"action_plan_audit_log", "change_audit_log",
	}
	ledgerName = regexp.MustCompile(`(_audit|_audit_log|_log)$`)
	// notLedgers match ledgerName but are deliberately deletable: each
	// migration grants a tenant_delete policy (delivery and rollup
	// bookkeeping, not a record of fact). A new *_log table must be a
	// ledger or be added here on purpose.
	notLedgers = map[string]bool{
		"channel_delivery_log": true, // 20260608000000_slack_webhook_channels.sql
		"email_delivery_log":   true, // 20260607020000_email_delivery_channel.sql
		"staleness_rollup_log": true, // 20260609000000_staleness_rollup_log.sql
	}
)

// tenantTableNames lists the tables with a tenant_id column in every
// non-system schema, by SelfRetainedTables' display name: bare in public,
// schema-qualified elsewhere (privacy.erasure_audit_log, say).
func tenantTableNames(t *testing.T, tx pgx.Tx) []string {
	t.Helper()
	rows, err := tx.Query(context.Background(),
		`SELECT CASE WHEN n.nspname = 'public' THEN c.relname ELSE n.nspname || '.' || c.relname END
		 FROM pg_class c
		 JOIN pg_namespace n ON n.oid = c.relnamespace
		 JOIN pg_attribute a ON a.attrelid = c.oid
		 WHERE n.nspname NOT IN ('pg_catalog', 'information_schema')
		   AND n.nspname NOT LIKE 'pg\_toast%' AND n.nspname NOT LIKE 'pg\_temp\_%'
		   AND c.relkind IN ('r', 'p') AND NOT c.relispartition
		   AND a.attname = 'tenant_id' AND NOT a.attisdropped`)
	if err != nil {
		t.Fatalf("list tables: %v", err)
	}
	names, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		t.Fatalf("list tables: %v", err)
	}
	return names
}

func TestSelfRetainedTables_CoverAppendOnlyTables(t *testing.T) {
	tx := beginRolledBack(t)
	ctx := context.Background()

	selfRetained, err := oauthclient.SelfRetainedTables(ctx, tx)
	if err != nil {
		t.Fatalf("SelfRetainedTables: %v", err)
	}
	isSelfRetained := map[string]bool{}
	for _, l := range selfRetained {
		isSelfRetained[l] = true
	}
	want := append([]string{}, knownLedgers...)
	for _, n := range tenantTableNames(t, tx) {
		if ledgerName.MatchString(n) && !notLedgers[n] {
			want = append(want, n)
		}
	}
	for _, table := range want {
		if !isSelfRetained[table] {
			t.Errorf("%s is append-only but not self-retained; a purge would delete from it", table)
		}
	}
	for _, purgeable := range []string{"controls", "risks", "populations", "samples"} {
		if isSelfRetained[purgeable] {
			t.Errorf("%s is self-retained, want purgeable", purgeable)
		}
	}
}

// TestSelfRetainedTables_ClassifiesBySignal builds scratch tables, each missing
// one way the application could delete from it, and checks each is a
// ledger; the control table has every way and must stay purgeable. The
// DDL rolls back with the test transaction.
func TestSelfRetainedTables_ClassifiesBySignal(t *testing.T) {
	tx := beginRolledBack(t)
	ctx := context.Background()

	// scratch creates a tenant-scoped table under RLS. grantDelete gives
	// atlas_app DELETE on it; policy, when set, is its one DELETE policy.
	scratch := func(name, policy string, grantDelete bool) {
		t.Helper()
		ident := pgx.Identifier(strings.Split(name, ".")).Sanitize()
		stmts := []string{
			"CREATE TABLE " + ident + " (id uuid PRIMARY KEY, tenant_id uuid NOT NULL)",
			"ALTER TABLE " + ident + " ENABLE ROW LEVEL SECURITY",
			"GRANT SELECT, INSERT ON " + ident + " TO atlas_app",
		}
		if grantDelete {
			stmts = append(stmts, "GRANT DELETE ON "+ident+" TO atlas_app")
		}
		if policy != "" {
			stmts = append(stmts, "CREATE POLICY tenant_delete ON "+ident+" "+policy+" FOR DELETE USING (true)")
		}
		for _, s := range stmts {
			if _, err := tx.Exec(ctx, s); err != nil {
				t.Fatalf("%s: %v", s, err)
			}
		}
	}
	if _, err := tx.Exec(ctx, "CREATE SCHEMA scratch_1897"); err != nil {
		t.Fatalf("create schema: %v", err)
	}
	scratch("scratch_1897_deletable", "AS PERMISSIVE", true)
	scratch("scratch_1897_restrictive_only", "AS RESTRICTIVE", true)
	scratch("scratch_1897_no_delete_grant", "AS PERMISSIVE", false)
	scratch("scratch_1897.erasure_audit_log", "", true)

	selfRetained, err := oauthclient.SelfRetainedTables(ctx, tx)
	if err != nil {
		t.Fatalf("SelfRetainedTables: %v", err)
	}
	isSelfRetained := map[string]bool{}
	for _, l := range selfRetained {
		isSelfRetained[l] = true
	}
	for table, want := range map[string]bool{
		"scratch_1897_deletable":         false,
		"scratch_1897_restrictive_only":  true, // a restrictive policy never grants DELETE
		"scratch_1897_no_delete_grant":   true, // append-only by grant
		"scratch_1897.erasure_audit_log": true, // outside public
	} {
		if isSelfRetained[table] != want {
			t.Errorf("%s self-retained = %v, want %v", table, isSelfRetained[table], want)
		}
	}
	found := false
	for _, n := range tenantTableNames(t, tx) {
		found = found || n == "scratch_1897.erasure_audit_log"
	}
	if !found {
		t.Error("tenantTableNames misses scratch_1897.erasure_audit_log; the coverage guard does not see non-public schemas")
	}
}

func TestListUnboundRows_CountsAndRetains(t *testing.T) {
	tx := beginRolledBack(t)
	ctx := context.Background()

	before, err := oauthclient.ListUnboundRows(ctx, tx)
	if err != nil {
		t.Fatalf("ListUnboundRows: %v", err)
	}
	referenced := seedControl(t, tx, uuid.Nil)
	seedEvidence(t, tx, uuid.Nil, referenced)
	seedRisk(t, tx, uuid.Nil)
	seedRisk(t, tx, uuid.New())

	after, err := oauthclient.ListUnboundRows(ctx, tx)
	if err != nil {
		t.Fatalf("ListUnboundRows: %v", err)
	}
	for table, added := range map[string]int64{"controls": 1, "evidence_records": 1, "risks": 1} {
		if got, want := find(after, table).Rows, find(before, table).Rows+added; got != want {
			t.Errorf("%s = %d, want %d", table, got, want)
		}
	}
	if got := find(after, "evidence_records").Retained; got != oauthclient.RetainedLedger {
		t.Errorf("evidence_records retained = %q, want %q", got, oauthclient.RetainedLedger)
	}
	if got := find(after, "controls").Retained; !strings.Contains(got, "evidence_records") {
		t.Errorf("controls retained = %q, want it kept because evidence_records references it", got)
	}
	if got := find(after, "risks").Retained; got != "" {
		t.Errorf("risks retained = %q, want purgeable", got)
	}
	for _, c := range after {
		if c.Rows <= 0 {
			t.Errorf("listing includes %s with %d rows; empty tables are left out", c.Table, c.Rows)
		}
	}
}

func TestPurgeUnboundRows_RefusesWrongConfirmation(t *testing.T) {
	tx := beginRolledBack(t)
	ctx := context.Background()
	seedRisk(t, tx, uuid.Nil)

	listed, err := oauthclient.ListUnboundRows(ctx, tx)
	if err != nil {
		t.Fatalf("ListUnboundRows: %v", err)
	}
	total := oauthclient.PurgeableRows(listed)

	_, err = oauthclient.PurgeUnboundRows(ctx, tx, oauthclient.PurgeDigest(listed)+"x", "tester")
	if !errors.Is(err, oauthclient.ErrPurgeNotConfirmed) {
		t.Fatalf("err = %v, want ErrPurgeNotConfirmed", err)
	}
	again, err := oauthclient.ListUnboundRows(ctx, tx)
	if err != nil {
		t.Fatalf("ListUnboundRows: %v", err)
	}
	if got := oauthclient.PurgeableRows(again); got != total {
		t.Errorf("after refused purge purgeable total = %d, want %d (nothing deleted)", got, total)
	}
}

func TestPurgeUnboundRows_PurgesInOrderSparesOthersAndRecords(t *testing.T) {
	tx := beginRolledBack(t)
	ctx := context.Background()
	other := uuid.New()

	control := seedControl(t, tx, uuid.Nil)
	seedPopulationWithSample(t, tx, uuid.Nil, control)
	seedRisk(t, tx, uuid.Nil)
	otherControl := seedControl(t, tx, other)
	seedEvidence(t, tx, other, otherControl)
	seedRisk(t, tx, other)

	listed, err := oauthclient.ListUnboundRows(ctx, tx)
	if err != nil {
		t.Fatalf("ListUnboundRows: %v", err)
	}
	res, err := oauthclient.PurgeUnboundRows(ctx, tx, oauthclient.PurgeDigest(listed), "tester")
	if err != nil {
		t.Fatalf("PurgeUnboundRows: %v", err)
	}
	if got, want := oauthclient.PurgeableRows(res.Purged), oauthclient.PurgeableRows(listed); got != want {
		t.Errorf("purged total = %d, want %d", got, want)
	}
	// controls may be retained by all-zeros evidence another suite left in
	// a shared database; the tables below never are.
	for _, table := range []string{"populations", "samples", "risks"} {
		if find(res.Purged, table).Rows == 0 {
			t.Errorf("purge log %v is missing %s", res.Purged, table)
		}
		if got := countTenantRows(t, tx, table, uuid.Nil); got != 0 {
			t.Errorf("all-zeros %s after purge = %d, want 0", table, got)
		}
	}
	for table, want := range map[string]int64{"controls": 1, "evidence_records": 1, "risks": 1} {
		if got := countTenantRows(t, tx, table, other); got != want {
			t.Errorf("other tenant's %s = %d, want %d (purge must not touch it)", table, got, want)
		}
	}

	var (
		osUser string
		total  int64
		purged []byte
		dbRole string
	)
	if err := tx.QueryRow(ctx,
		`SELECT os_user, total_rows, purged, db_role FROM tenant_data_purges WHERE id = $1`, res.AuditID,
	).Scan(&osUser, &total, &purged, &dbRole); err != nil {
		t.Fatalf("read tenant_data_purges row %s: %v", res.AuditID, err)
	}
	var logged []oauthclient.UnboundTableCount
	if err := json.Unmarshal(purged, &logged); err != nil {
		t.Fatalf("decode purged: %v", err)
	}
	if osUser != "tester" || total != oauthclient.PurgeableRows(res.Purged) || len(logged) != len(res.Purged) || dbRole == "" {
		t.Errorf("tenant_data_purges row = (%q, %d, %v, %q), want (tester, %d, %v, <role>)",
			osUser, total, logged, dbRole, oauthclient.PurgeableRows(res.Purged), res.Purged)
	}

	if _, err := tx.Exec(ctx, `SAVEPOINT append_only`); err != nil {
		t.Fatalf("savepoint: %v", err)
	}
	if _, err := tx.Exec(ctx, `DELETE FROM tenant_data_purges WHERE id = $1`, res.AuditID); err == nil {
		t.Error("deleting a tenant_data_purges row succeeded; the table must be append-only")
	}
	if _, err := tx.Exec(ctx, `ROLLBACK TO SAVEPOINT append_only`); err != nil {
		t.Fatalf("rollback to savepoint: %v", err)
	}
}

func TestPurgeUnboundRows_KeepsLedgerRowsAndTheirParents(t *testing.T) {
	tx := beginRolledBack(t)
	ctx := context.Background()
	control := seedControl(t, tx, uuid.Nil)
	seedEvidence(t, tx, uuid.Nil, control)
	seedRisk(t, tx, uuid.Nil)

	evidenceBefore := countTenantRows(t, tx, "evidence_records", uuid.Nil)
	controlsBefore := countTenantRows(t, tx, "controls", uuid.Nil)
	listed, err := oauthclient.ListUnboundRows(ctx, tx)
	if err != nil {
		t.Fatalf("ListUnboundRows: %v", err)
	}
	res, err := oauthclient.PurgeUnboundRows(ctx, tx, oauthclient.PurgeDigest(listed), "tester")
	if err != nil {
		t.Fatalf("PurgeUnboundRows: %v", err)
	}
	if got := countTenantRows(t, tx, "evidence_records", uuid.Nil); got != evidenceBefore {
		t.Errorf("all-zeros evidence_records after purge = %d, want %d (ledger is never purged)", got, evidenceBefore)
	}
	if got := countTenantRows(t, tx, "controls", uuid.Nil); got != controlsBefore {
		t.Errorf("all-zeros controls after purge = %d, want %d (referenced by the ledger)", got, controlsBefore)
	}
	if got := countTenantRows(t, tx, "risks", uuid.Nil); got != 0 {
		t.Errorf("all-zeros risks after purge = %d, want 0", got)
	}
	if find(res.Retained, "evidence_records").Rows == 0 || find(res.Retained, "controls").Rows == 0 {
		t.Errorf("purge result retained = %v, want evidence_records and controls", res.Retained)
	}
}

// TestUnboundRows_FailOnAbortedTransaction checks every entry point returns
// a wrapped error, and no result, when the transaction cannot run queries.
func TestUnboundRows_FailOnAbortedTransaction(t *testing.T) {
	tx := beginRolledBack(t)
	ctx := context.Background()
	if _, err := tx.Exec(ctx, "SELECT 1/0"); err == nil {
		t.Fatal("SELECT 1/0 succeeded; the transaction must be aborted for this test")
	}
	if got, err := oauthclient.SelfRetainedTables(ctx, tx); err == nil || !strings.HasPrefix(err.Error(), "oauthclient: ") {
		t.Errorf("SelfRetainedTables = %v, %v; want a wrapped error", got, err)
	}
	if got, err := oauthclient.ListUnboundRows(ctx, tx); err == nil || !strings.HasPrefix(err.Error(), "oauthclient: ") {
		t.Errorf("ListUnboundRows = %v, %v; want a wrapped error", got, err)
	}
	if res, err := oauthclient.PurgeUnboundRows(ctx, tx, "", "tester"); err == nil || res.AuditID != uuid.Nil {
		t.Errorf("PurgeUnboundRows = %+v, %v; want an error and no purge record", res, err)
	}
}

// TestUnboundRows_MissingAppRoleKeepsAllWithItsOwnReason renames atlas_app
// inside the rolled-back transaction. Without the role no table can be
// classified, so every table is kept, under a reason that says so rather
// than calling it a ledger, and a purge confirms zero rows and deletes
// nothing.
func TestUnboundRows_MissingAppRoleKeepsAllWithItsOwnReason(t *testing.T) {
	tx := beginRolledBack(t)
	ctx := context.Background()
	seedRisk(t, tx, uuid.Nil)
	if _, err := tx.Exec(ctx, "ALTER ROLE atlas_app RENAME TO atlas_app_1905"); err != nil {
		t.Fatalf("rename atlas_app: %v", err)
	}

	listed, err := oauthclient.ListUnboundRows(ctx, tx)
	if err != nil {
		t.Fatalf("ListUnboundRows: %v", err)
	}
	if find(listed, "risks").Rows == 0 {
		t.Fatalf("listing %v is missing the seeded risks row", listed)
	}
	for _, c := range listed {
		if c.Retained != oauthclient.RetainedNoAppRole {
			t.Errorf("%s retained = %q, want %q", c.Table, c.Retained, oauthclient.RetainedNoAppRole)
		}
	}
	if got := oauthclient.PurgeableRows(listed); got != 0 {
		t.Fatalf("purgeable total = %d, want 0 with no atlas_app role", got)
	}

	risksBefore := countTenantRows(t, tx, "risks", uuid.Nil)
	res, err := oauthclient.PurgeUnboundRows(ctx, tx, oauthclient.PurgeDigest(nil), "tester")
	if err != nil {
		t.Fatalf("PurgeUnboundRows: %v", err)
	}
	if len(res.Purged) != 0 || len(res.Retained) != len(listed) {
		t.Errorf("purge result = %d purged, %d retained; want 0 and %d", len(res.Purged), len(res.Retained), len(listed))
	}
	if got := countTenantRows(t, tx, "risks", uuid.Nil); got != risksBefore {
		t.Errorf("all-zeros risks after purge = %d, want %d (nothing is purged without atlas_app)", got, risksBefore)
	}
}

// TestPurgeUnboundRows_KeepsAuditPeriods pins #3081 D5: audit_periods'
// BEFORE DELETE trigger refuses a frozen period for every role, so the purge
// keeps the table whole, open periods included, with RetainedDeleteTrigger
// as the reason rather than RetainedLedger, and keeps the framework version
// the period references.
func TestPurgeUnboundRows_KeepsAuditPeriods(t *testing.T) {
	tx := beginRolledBack(t)
	ctx := context.Background()
	fw, version := uuid.New(), uuid.New()
	if _, err := tx.Exec(ctx,
		`INSERT INTO frameworks (id, tenant_id, name, slug, issuer)
		 VALUES ($1, $2, 'unbound-rows test', $3, 'test')`, fw, uuid.Nil, "unbound-rows-"+fw.String()[:8],
	); err != nil {
		t.Fatalf("insert framework: %v", err)
	}
	if _, err := tx.Exec(ctx,
		`INSERT INTO framework_versions (id, tenant_id, framework_id, version) VALUES ($1, $2, $3, '1.0')`,
		version, uuid.Nil, fw,
	); err != nil {
		t.Fatalf("insert framework_version: %v", err)
	}
	if _, err := tx.Exec(ctx,
		`INSERT INTO audit_periods (id, tenant_id, name, framework_version_id, period_start, period_end, status, created_by)
		 VALUES ($1, $2, 'unbound-rows test', $3, now() - interval '90 days', now(), 'open', 'tester')`,
		uuid.New(), uuid.Nil, version,
	); err != nil {
		t.Fatalf("insert audit period: %v", err)
	}

	periodsBefore := countTenantRows(t, tx, "audit_periods", uuid.Nil)
	listed, err := oauthclient.ListUnboundRows(ctx, tx)
	if err != nil {
		t.Fatalf("ListUnboundRows: %v", err)
	}
	if got := find(listed, "audit_periods").Retained; got != oauthclient.RetainedDeleteTrigger {
		t.Errorf("audit_periods retained = %q, want %q", got, oauthclient.RetainedDeleteTrigger)
	}
	if got := find(listed, "framework_versions").Retained; !strings.Contains(got, "audit_periods") {
		t.Errorf("framework_versions retained = %q, want referenced by audit_periods", got)
	}
	if _, err := oauthclient.PurgeUnboundRows(ctx, tx, oauthclient.PurgeDigest(listed), "tester"); err != nil {
		t.Fatalf("PurgeUnboundRows: %v", err)
	}
	if got := countTenantRows(t, tx, "audit_periods", uuid.Nil); got != periodsBefore {
		t.Errorf("all-zeros audit_periods after purge = %d, want %d (an open period is kept too)", got, periodsBefore)
	}
}

// The confirmation is a digest of each table's count, not the total: a purge
// whose rows moved from one table to another since the listing has the same
// purgeable total and is refused (#3172 item 5).
func TestPurgeUnboundRows_DigestRefusesRowsThatMovedBetweenTables(t *testing.T) {
	tx := beginRolledBack(t)
	ctx := context.Background()
	seedRisk(t, tx, uuid.Nil)
	first, err := oauthclient.ListUnboundRows(ctx, tx)
	if err != nil {
		t.Fatalf("ListUnboundRows: %v", err)
	}

	if _, err := tx.Exec(ctx, `DELETE FROM risks WHERE tenant_id = $1`, uuid.Nil); err != nil {
		t.Fatalf("delete the risk: %v", err)
	}
	seedControl(t, tx, uuid.Nil)
	second, err := oauthclient.ListUnboundRows(ctx, tx)
	if err != nil {
		t.Fatalf("ListUnboundRows: %v", err)
	}
	if oauthclient.PurgeableRows(first) != oauthclient.PurgeableRows(second) {
		t.Fatalf("the fixture is wrong: purgeable totals differ (%d vs %d)", oauthclient.PurgeableRows(first), oauthclient.PurgeableRows(second))
	}
	if oauthclient.PurgeDigest(first) == oauthclient.PurgeDigest(second) {
		t.Fatalf("two listings with different tables share the digest %s", oauthclient.PurgeDigest(first))
	}

	if _, err := oauthclient.PurgeUnboundRows(ctx, tx, oauthclient.PurgeDigest(first), "tester"); !errors.Is(err, oauthclient.ErrPurgeNotConfirmed) {
		t.Fatalf("the stale digest: err = %v, want ErrPurgeNotConfirmed", err)
	}
	if got := countTenantRows(t, tx, "controls", uuid.Nil); got != 1 {
		t.Errorf("all-zeros controls after a refused purge = %d, want 1 (nothing deleted)", got)
	}
	if _, err := oauthclient.PurgeUnboundRows(ctx, tx, oauthclient.PurgeDigest(second), "tester"); err != nil {
		t.Fatalf("the current digest: %v", err)
	}
}

// With a table locked by another transaction, the listing and the purge give
// up after the lock timeout with ErrBusy instead of hanging (#3172 item 4).
func TestUnboundRows_LockedTableIsBusyNotAHang(t *testing.T) {
	ctx := context.Background()
	holder, err := dbtest.NewMigratePool(t).BeginTx(ctx, pgx.TxOptions{})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = holder.Rollback(ctx) }()
	if _, err := holder.Exec(ctx, `LOCK TABLE risks IN ACCESS EXCLUSIVE MODE`); err != nil {
		t.Fatal(err)
	}

	for name, run := range map[string]func(pgx.Tx) error{
		"listing": func(tx pgx.Tx) error { _, err := oauthclient.ListUnboundRows(ctx, tx); return err },
		"purge": func(tx pgx.Tx) error {
			_, err := oauthclient.PurgeUnboundRows(ctx, tx, oauthclient.PurgeDigest(nil), "tester")
			return err
		},
	} {
		tx := beginRolledBack(t)
		start := time.Now()
		err := run(tx)
		elapsed := time.Since(start)
		if !errors.Is(err, tenantpurge.ErrBusy) {
			t.Fatalf("%s: err = %v, want ErrBusy", name, err)
		}
		if elapsed < 4*time.Second || elapsed > 12*time.Second {
			t.Errorf("%s: gave up after %v, want about the 5s lock timeout", name, elapsed)
		}
	}
}

// A private framework of the all-zeros tenant is purged whole (#3251): its
// requirements are not a ledger, and an active org mapping on one, whose
// guard trigger refuses the requirement's delete while it exists, goes first,
// as does a retired one, whose cascade record would change a ledger.
func TestPurgeUnboundRows_RemovesPrivateFramework(t *testing.T) {
	for _, overlay := range []string{"", "active", "retired"} {
		t.Run("overlay="+overlay, func(t *testing.T) {
			ctx := context.Background()
			tx := beginRolledBack(t)
			other := uuid.New()
			anchorFramework, anchorVersion, anchor := uuid.New(), uuid.New(), uuid.New()
			exec := func(sql string, args ...any) {
				t.Helper()
				if _, err := tx.Exec(ctx, sql, args...); err != nil {
					t.Fatalf("seed: %v\n%s", err, sql)
				}
			}
			seedFramework := func(framework, version uuid.UUID, tenant any) {
				t.Helper()
				exec(`INSERT INTO frameworks (id, tenant_id, name, slug, issuer) VALUES ($1, $2, 'p', $3, 'test')`,
					framework, tenant, "purge-3251-"+framework.String())
				exec(`INSERT INTO framework_versions (id, tenant_id, framework_id, version, status)
				      VALUES ($1, $2, $3, '1', 'legacy')`, version, tenant, framework)
			}
			seedFramework(anchorFramework, anchorVersion, nil)
			exec(`INSERT INTO scf_anchors (id, framework_version_id, scf_id, family, title)
			      VALUES ($1, $2, 'PUR-01', 'PUR', 'purge anchor')`, anchor, anchorVersion)

			reqs := map[uuid.UUID]uuid.UUID{uuid.Nil: uuid.New(), other: uuid.New()}
			for tenant, req := range reqs {
				version := uuid.New()
				seedFramework(uuid.New(), version, tenant)
				exec(`INSERT INTO framework_requirements (id, tenant_id, framework_version_id, code, title)
				      VALUES ($1, $2, $3, 'P-1', 'p')`, req, tenant, version)
				exec(`INSERT INTO fw_to_scf_edges
				        (id, framework_requirement_id, scf_anchor_id, relationship_type, strength, source_attribution)
				      VALUES (gen_random_uuid(), $1, $2, 'equal', 1, 'org_internal')`, req, anchor)
			}
			if overlay != "" {
				// A second anchor: the overlay may not shadow the catalog edge.
				second := uuid.New()
				exec(`INSERT INTO scf_anchors (id, framework_version_id, scf_id, family, title)
				      VALUES ($1, $2, 'PUR-02', 'PUR', 'purge anchor 2')`, second, anchorVersion)
				exec(`INSERT INTO fw_to_scf_overlay_edges
				        (tenant_id, framework_requirement_id, scf_anchor_id, relationship_type, strength, rationale, source_ref, created_by)
				      VALUES ($1, $2, $3, 'equal', 1, 'org mapping', 'ref', 'test')`, uuid.Nil, reqs[uuid.Nil], second)
			}
			if overlay == "retired" {
				exec(`UPDATE fw_to_scf_overlay_edges
				      SET status = 'retired', retired_by = 'test', retired_at = now(), retirement_reason = 'done'
				      WHERE tenant_id = $1 AND framework_requirement_id = $2`, uuid.Nil, reqs[uuid.Nil])
			}

			counts, err := oauthclient.ListUnboundRows(ctx, tx)
			if err != nil {
				t.Fatalf("ListUnboundRows: %v", err)
			}
			tables := []string{"frameworks", "framework_versions", "framework_requirements"}
			for _, table := range tables {
				if got := find(counts, table); got.Rows == 0 || got.Retained != "" {
					t.Errorf("%s: rows=%d retained=%q, want purgeable", table, got.Rows, got.Retained)
				}
			}
			// #3264: the catalog edge that goes by cascade is named; only
			// the all-zeros tenant's, not the other organisation's.
			if got := find(counts, "fw_to_scf_edges"); got.Rows != 1 || got.Retained != "" {
				t.Errorf("fw_to_scf_edges: rows=%d retained=%q, want 1 purgeable", got.Rows, got.Retained)
			}
			// A second edge changes the digest.
			third := uuid.New()
			exec(`INSERT INTO scf_anchors (id, framework_version_id, scf_id, family, title)
			      VALUES ($1, $2, 'PUR-03', 'PUR', 'purge anchor 3')`, third, anchorVersion)
			exec(`INSERT INTO fw_to_scf_edges
			        (id, framework_requirement_id, scf_anchor_id, relationship_type, strength, source_attribution)
			      VALUES (gen_random_uuid(), $1, $2, 'equal', 1, 'org_internal')`, reqs[uuid.Nil], third)
			if _, err := oauthclient.PurgeUnboundRows(ctx, tx, oauthclient.PurgeDigest(counts), "test"); !errors.Is(err, oauthclient.ErrPurgeNotConfirmed) {
				t.Fatalf("purge with the digest from before the new edge: err=%v, want ErrPurgeNotConfirmed", err)
			}
			if counts, err = oauthclient.ListUnboundRows(ctx, tx); err != nil {
				t.Fatalf("ListUnboundRows: %v", err)
			}
			res, err := oauthclient.PurgeUnboundRows(ctx, tx, oauthclient.PurgeDigest(counts), "test")
			if err != nil {
				t.Fatalf("PurgeUnboundRows: %v", err)
			}
			if got := find(res.Purged, "fw_to_scf_edges"); got.Rows != 2 {
				t.Errorf("result names %d purged catalog edges, want 2", got.Rows)
			}
			var recorded int
			if err := tx.QueryRow(ctx, `
				SELECT count(*) FROM tenant_data_purges, jsonb_array_elements(purged) c
				WHERE id = $1 AND c->>'table' = 'fw_to_scf_edges' AND (c->>'rows')::int = 2`, res.AuditID).Scan(&recorded); err != nil || recorded != 1 {
				t.Errorf("purge record names the catalog edges %d times (err %v), want once", recorded, err)
			}
			for _, table := range tables {
				if n := countTenantRows(t, tx, table, uuid.Nil); n != 0 {
					t.Errorf("%s: %d all-zeros rows left", table, n)
				}
				if n := countTenantRows(t, tx, table, other); n != 1 {
					t.Errorf("%s: other tenant has %d rows, want 1", table, n)
				}
			}
		})
	}
}

// An audit period keeps its framework version, so the purge keeps that
// version's requirements too, though it may delete requirements otherwise.
func TestPurgeUnboundRows_KeepsRequirementsOfAKeptVersion(t *testing.T) {
	ctx := context.Background()
	tx := beginRolledBack(t)
	framework, version, requirement, edge := uuid.New(), uuid.New(), uuid.New(), uuid.New()
	anchorFramework, anchorVersion, anchor := uuid.New(), uuid.New(), uuid.New()
	exec := func(sql string, args ...any) {
		t.Helper()
		if _, err := tx.Exec(ctx, sql, args...); err != nil {
			t.Fatalf("seed: %v\n%s", err, sql)
		}
	}
	for _, f := range []struct {
		framework, version uuid.UUID
		tenant             any
	}{{framework, version, uuid.Nil}, {anchorFramework, anchorVersion, nil}} {
		exec(`INSERT INTO frameworks (id, tenant_id, name, slug, issuer) VALUES ($1, $2, 'p', $3, 'test')`,
			f.framework, f.tenant, "purge-3251-"+f.framework.String())
		exec(`INSERT INTO framework_versions (id, tenant_id, framework_id, version, status)
		      VALUES ($1, $2, $3, '1', 'legacy')`, f.version, f.tenant, f.framework)
	}
	exec(`INSERT INTO scf_anchors (id, framework_version_id, scf_id, family, title)
	      VALUES ($1, $2, 'PUR-01', 'PUR', 'purge anchor')`, anchor, anchorVersion)
	exec(`INSERT INTO framework_requirements (id, tenant_id, framework_version_id, code, title)
	      VALUES ($1, $2, $3, 'P-1', 'p')`, requirement, uuid.Nil, version)
	exec(`INSERT INTO fw_to_scf_edges
	        (id, framework_requirement_id, scf_anchor_id, relationship_type, strength, source_attribution)
	      VALUES ($1, $2, $3, 'equal', 1, 'org_internal')`, edge, requirement, anchor)
	exec(`INSERT INTO audit_periods (id, tenant_id, name, framework_version_id, period_start, period_end,
	        status, frozen_at, frozen_hash, frozen_by, created_by)
	      VALUES ($1, $2, 'kept', $3, now() - interval '90 days', now(), 'frozen', now(), '\\x00', 'tester', 'tester')`,
		uuid.New(), uuid.Nil, version)

	counts, err := oauthclient.ListUnboundRows(ctx, tx)
	if err != nil {
		t.Fatalf("ListUnboundRows: %v", err)
	}
	if got := find(counts, "framework_requirements"); got.Rows != 1 || !strings.Contains(got.Retained, "framework version") {
		t.Errorf("framework_requirements: rows=%d retained=%q, want kept with its version", got.Rows, got.Retained)
	}
	if got := find(counts, "fw_to_scf_edges"); got.Rows != 1 || got.Retained == "" {
		t.Errorf("fw_to_scf_edges: rows=%d retained=%q, want kept with its requirement", got.Rows, got.Retained)
	}
	if _, err := oauthclient.PurgeUnboundRows(ctx, tx, oauthclient.PurgeDigest(counts), "tester"); err != nil {
		t.Fatalf("PurgeUnboundRows: %v", err)
	}
	if n := countTenantRows(t, tx, "framework_requirements", uuid.Nil); n != 1 {
		t.Errorf("framework_requirements after purge = %d, want 1", n)
	}
	var edges int
	if err := tx.QueryRow(ctx, `SELECT count(*) FROM fw_to_scf_edges WHERE id = $1`, edge).Scan(&edges); err != nil || edges != 1 {
		t.Errorf("edge of the kept requirement: count=%d err=%v, want 1", edges, err)
	}
}
