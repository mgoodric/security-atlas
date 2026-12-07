//go:build integration

package soc2import_test

// #3172: hardening for the framework delete (#3147) found in the #3171 review:
// nulled rows, identity-based ledger proof, lock timeout, digest confirmation,
// the purge record, aggregated refusals, and the races the closure lock closes.

import (
	"context"
	"encoding/json"
	"errors"
	"sort"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/mgoodric/security-atlas/internal/dbtest"
	"github.com/mgoodric/security-atlas/internal/frameworkversion"
	"github.com/mgoodric/security-atlas/internal/tenantpurge"
)

const postureTargetSQL = `INSERT INTO framework_posture_targets (tenant_id, framework_version_id, target_value, warning_threshold, critical_threshold, direction, updated_by) VALUES ($1, $2, 90, 80, 70, 'higher_is_better', $3)`

// hookBeginner hands DeleteFramework a transaction that runs a callback at two
// points the test cannot otherwise reach: after the pre-lock SCF-anchor count,
// and after the closure is planned and locked, before it is deleted.
type hookBeginner struct {
	pool            *pgxpool.Pool
	afterAnchorScan func()
	// afterPlan runs once the closure is planned and locked, before it is
	// deleted: the window in which an unlocked referencer would be missed.
	afterPlan func()
}

func (h hookBeginner) BeginTx(ctx context.Context, o pgx.TxOptions) (pgx.Tx, error) {
	tx, err := h.pool.BeginTx(ctx, o)
	if err != nil {
		return nil, err
	}
	return &hookTx{Tx: tx, h: h}, nil
}

type hookTx struct {
	pgx.Tx
	h hookBeginner
}

type afterScan struct {
	pgx.Row
	after func()
}

func (r afterScan) Scan(dest ...any) error {
	err := r.Row.Scan(dest...)
	r.after()
	return err
}

func (x *hookTx) QueryRow(ctx context.Context, sql string, args ...any) pgx.Row {
	row := x.Tx.QueryRow(ctx, sql, args...)
	if x.h.afterAnchorScan != nil && strings.Contains(sql, "FROM scf_anchors WHERE framework_version_id IN") {
		return afterScan{Row: row, after: x.h.afterAnchorScan}
	}
	// The active-overlay-edge count is the first statement after PlanClosure.
	if x.h.afterPlan != nil && strings.Contains(sql, "FROM fw_to_scf_overlay_edges e") {
		return afterScan{Row: row, after: x.h.afterPlan}
	}
	return row
}

func nulledColumn(p frameworkversion.DeletePlan, table string) (tenantpurge.NulledColumn, bool) {
	for _, n := range p.Plan.Nulled {
		if n.Table == table {
			return n, true
		}
	}
	return tenantpurge.NulledColumn{}, false
}

// A tenant row outside the framework that points into it through a SET NULL
// key (a scope's superseded_by, a self-referencing key) is changed by the
// delete. The plan lists it with its tenant share, it needs the same consent
// as a deleted tenant row, and with consent the reference is cleared and the
// row stays (#3172 item 2).
func TestDeleteFramework_NulledTenantRowsNeedConsentAndAreCleared(t *testing.T) {
	pool := safetySetup(t)
	ctx := context.Background()
	ids := seedStray(t, pool)
	strayScope, outsideScope := uuid.NewString(), uuid.NewString()
	mustExec(t, pool, `INSERT INTO framework_scopes (id, tenant_id, framework_version_id, name, state, predicate, predicate_hash) VALUES ($1, $2, $3, 'stray scope', 'draft', '{"op":"true"}'::jsonb, 'h')`, strayScope, ids.tenant, ids.versionID)
	mustExec(t, pool, `INSERT INTO framework_scopes (id, tenant_id, framework_version_id, name, state, predicate, predicate_hash) VALUES ($1, $2, $3, 'outside scope', 'draft', '{"op":"true"}'::jsonb, 'h2')`, outsideScope, ids.tenant, ids.sampleVersionID)
	mustExec(t, pool, `UPDATE framework_scopes SET superseded_by = $1 WHERE id = $2`, strayScope, outsideScope)

	// The stray scope is a deleted tenant row, so this run already needs
	// consent; the nulled row is listed and counted on its own line.
	dry, err := frameworkversion.DeleteFramework(ctx, pool, safetySlug, frameworkversion.DeleteOptions{})
	if err == nil || !strings.Contains(err.Error(), "--delete-tenant-data") || !strings.Contains(err.Error(), "framework_scopes.superseded_by (set to NULL): 1") {
		t.Fatalf("without consent: err = %v, want a refusal naming the nulled scope", err)
	}
	if !dry.NeedsConsent {
		t.Error("NeedsConsent = false, want true")
	}
	n, ok := nulledColumn(dry, "framework_scopes.superseded_by")
	if !ok || n.Rows != 1 || n.TenantRows != 1 || len(n.TenantIDs) != 1 || n.TenantIDs[0] != ids.tenant || n.Retained != "" {
		t.Fatalf("Nulled = %+v (listed %v), want one tenant row of %s, not retained; plan %+v", n, ok, ids.tenant, dry.Plan.Nulled)
	}

	plan, err := frameworkversion.DeleteFramework(ctx, pool, safetySlug, frameworkversion.DeleteOptions{DeleteTenantData: true})
	if err != nil {
		t.Fatalf("dry run with consent: %v", err)
	}
	done, err := deleteAll(ctx, pool, plan.Digest)
	if err != nil || !done.Deleted {
		t.Fatalf("delete: plan %+v, err %v", done, err)
	}
	var superseded *string
	if err := pool.QueryRow(ctx, `SELECT superseded_by::text FROM framework_scopes WHERE id = $1`, outsideScope).Scan(&superseded); err != nil {
		t.Fatalf("the nulled row was deleted with the framework: %v", err)
	}
	if superseded != nil {
		t.Errorf("superseded_by = %q after the delete, want NULL", *superseded)
	}

	// The record carries the nulled column, with its tenant, apart from the
	// deleted rows (item 6).
	var nulledJSON []byte
	if err := pool.QueryRow(ctx, `SELECT nulled FROM tenant_data_purges WHERE id = $1`, done.AuditID).Scan(&nulledJSON); err != nil {
		t.Fatal(err)
	}
	var rec []tenantpurge.NulledColumn
	if err := json.Unmarshal(nulledJSON, &rec); err != nil || len(rec) != 1 || rec[0].Table != "framework_scopes.superseded_by" || rec[0].TenantRows != 1 {
		t.Fatalf("recorded nulled = %s (err %v), want the superseded_by column with 1 tenant row", nulledJSON, err)
	}
}

// The consent list names the nulled column beside the deleted table, so the
// operator sees both kinds of tenant change before agreeing.
func TestDeleteFramework_ConsentListNamesNulledColumns(t *testing.T) {
	pool := safetySetup(t)
	ctx := context.Background()
	ids := seedStray(t, pool)
	strayScope, outsideScope := uuid.NewString(), uuid.NewString()
	mustExec(t, pool, `INSERT INTO framework_scopes (id, tenant_id, framework_version_id, name, state, predicate, predicate_hash) VALUES ($1, $2, $3, 'stray scope', 'draft', '{"op":"true"}'::jsonb, 'h')`, strayScope, ids.tenant, ids.versionID)
	mustExec(t, pool, `INSERT INTO framework_scopes (id, tenant_id, framework_version_id, name, state, predicate, predicate_hash) VALUES ($1, $2, $3, 'outside scope', 'draft', '{"op":"true"}'::jsonb, 'h2')`, outsideScope, ids.tenant, ids.sampleVersionID)
	mustExec(t, pool, `UPDATE framework_scopes SET superseded_by = $1 WHERE id = $2`, strayScope, outsideScope)

	plan, err := frameworkversion.DeleteFramework(ctx, pool, safetySlug, frameworkversion.DeleteOptions{})
	if err == nil {
		t.Fatalf("dry run without consent: err = nil; plan %+v", plan.Plan)
	}
	td := plan.Plan.TenantData()
	var names []string
	for _, c := range td {
		names = append(names, c.Table)
	}
	sort.Strings(names)
	if strings.Join(names, ",") != "framework_scopes,framework_scopes.superseded_by (set to NULL)" {
		t.Fatalf("TenantData tables = %v, want the stray scope and the nulled column", names)
	}
}

// The digest covers each table's count. A plan whose rows moved between
// tables since the dry run has the same total and a different digest, and is
// refused with nothing deleted (#3172 item 5).
func TestDeleteFramework_DigestRefusesRowsThatMovedBetweenTables(t *testing.T) {
	pool := safetySetup(t)
	ctx := context.Background()
	ids := seedStray(t, pool)
	scopeID := uuid.NewString()
	mustExec(t, pool, `INSERT INTO framework_scopes (id, tenant_id, framework_version_id, name, state, predicate, predicate_hash) VALUES ($1, $2, $3, 'stray scope', 'draft', '{"op":"true"}'::jsonb, 'h')`, scopeID, ids.tenant, ids.versionID)

	first, err := frameworkversion.DeleteFramework(ctx, pool, safetySlug, frameworkversion.DeleteOptions{DeleteTenantData: true})
	if err != nil {
		t.Fatalf("first dry run: %v", err)
	}

	// Same row count, in another table.
	mustExec(t, pool, `DELETE FROM framework_scopes WHERE id = $1`, scopeID)
	mustExec(t, pool, `INSERT INTO csf_tier_ratings (id, tenant_id, framework_version_id, tier, rated_by) VALUES ($1, $2, $3, (enum_range(NULL::csf_tier))[1], 'test')`, uuid.NewString(), ids.tenant, ids.versionID)
	second, err := frameworkversion.DeleteFramework(ctx, pool, safetySlug, frameworkversion.DeleteOptions{DeleteTenantData: true})
	if err != nil {
		t.Fatalf("second dry run: %v", err)
	}
	if first.Plan.Total() != second.Plan.Total() {
		t.Fatalf("the fixture is wrong: totals differ (%d vs %d)", first.Plan.Total(), second.Plan.Total())
	}
	if first.Digest == second.Digest {
		t.Fatalf("two plans with different tables share the digest %s", first.Digest)
	}

	if _, err := deleteAll(ctx, pool, first.Digest); !errors.Is(err, frameworkversion.ErrDeleteNotConfirmed) {
		t.Fatalf("the stale digest: err = %v, want ErrDeleteNotConfirmed", err)
	}
	if frameworkCount(t, pool) != 1 {
		t.Fatal("a delete with a stale digest removed the framework")
	}
	if done, err := deleteAll(ctx, pool, second.Digest); err != nil || !done.Deleted {
		t.Fatalf("the current digest: plan %+v, err %v", done, err)
	}
}

// With the framework's row locked by another transaction, the dry run and the
// delete both give up after the lock timeout with ErrBusy, change nothing, and
// do not hang until the command's own deadline (#3172 item 4).
func TestDeleteFramework_LockedFrameworkIsBusyNotAHang(t *testing.T) {
	pool := safetySetup(t)
	ctx := context.Background()
	seedStray(t, pool)

	holder, err := pool.BeginTx(ctx, pgx.TxOptions{})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = holder.Rollback(ctx) }()
	if _, err := holder.Exec(ctx, `SELECT 1 FROM frameworks WHERE slug = $1 AND tenant_id IS NULL FOR UPDATE`, safetySlug); err != nil {
		t.Fatal(err)
	}

	for name, opts := range map[string]frameworkversion.DeleteOptions{
		"dry run": {DeleteTenantData: true},
		"execute": {Execute: true, ConfirmDigest: anyDigest, DeleteTenantData: true},
	} {
		start := time.Now()
		_, err := frameworkversion.DeleteFramework(ctx, pool, safetySlug, opts)
		elapsed := time.Since(start)
		if !errors.Is(err, tenantpurge.ErrBusy) {
			t.Fatalf("%s: err = %v, want ErrBusy", name, err)
		}
		if elapsed < 4*time.Second || elapsed > 12*time.Second {
			t.Errorf("%s: gave up after %v, want about the 5s lock timeout", name, elapsed)
		}
		var pgErr *pgconn.PgError
		if !errors.As(err, &pgErr) || pgErr.Code != "55P03" {
			t.Errorf("%s: the SQLSTATE was lost: %v", name, err)
		}
	}
	if err := holder.Rollback(ctx); err != nil {
		t.Fatal(err)
	}
	if frameworkCount(t, pool) != 1 {
		t.Fatal("a busy delete removed the framework")
	}
}

// A table-level ACCESS EXCLUSIVE lock blocks even the plain reads that come
// before the closure's row locks. The lock timeout covers them: both runs give
// up with ErrBusy instead of waiting out the command's deadline.
func TestDeleteFramework_TableLockedIsBusyNotAHang(t *testing.T) {
	pool := safetySetup(t)
	ctx := context.Background()
	seedStray(t, pool)

	holder, err := pool.BeginTx(ctx, pgx.TxOptions{})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = holder.Rollback(ctx) }()
	if _, err := holder.Exec(ctx, `LOCK TABLE frameworks IN ACCESS EXCLUSIVE MODE`); err != nil {
		t.Fatal(err)
	}

	for name, opts := range map[string]frameworkversion.DeleteOptions{
		"dry run": {DeleteTenantData: true},
		"execute": {Execute: true, ConfirmDigest: anyDigest, DeleteTenantData: true},
	} {
		// A deadline, so a missing lock timeout fails here with a message
		// instead of waiting on the holder until the test binary times out.
		callCtx, cancel := context.WithTimeout(ctx, 30*time.Second)
		start := time.Now()
		_, err := frameworkversion.DeleteFramework(callCtx, pool, safetySlug, opts)
		elapsed := time.Since(start)
		cancel()
		if !errors.Is(err, tenantpurge.ErrBusy) {
			t.Fatalf("%s: err = %v after %v, want ErrBusy (a deadline error means no lock_timeout bounded the wait)", name, err, elapsed)
		}
		var pgErr *pgconn.PgError
		if !errors.As(err, &pgErr) || pgErr.Code != "55P03" {
			t.Errorf("%s: the SQLSTATE was lost: %v", name, err)
		}
		if elapsed < 4*time.Second || elapsed > 12*time.Second {
			t.Errorf("%s: gave up after %v, want about the 5s lock timeout", name, elapsed)
		}
	}
	if err := holder.Rollback(ctx); err != nil {
		t.Fatal(err)
	}
	if frameworkCount(t, pool) != 1 {
		t.Fatal("a busy delete removed the framework")
	}
}

// A row that already exists and is repointed at the stray after the plan is
// counted must block until the delete commits and then fail on the missing
// parent, not be deleted by the cascade uncounted. Driven through
// DeleteFramework itself, not the closure (#3172 item 9).
func TestDeleteFramework_ConcurrentRepointBlocksUntilCommit(t *testing.T) {
	pool := safetySetup(t)
	ctx := context.Background()
	ids := seedStray(t, pool)
	ratingID := uuid.NewString()
	mustExec(t, pool, `INSERT INTO csf_tier_ratings (id, tenant_id, framework_version_id, tier, rated_by) VALUES ($1, $2, $3, (enum_range(NULL::csf_tier))[1], 'racer')`, ratingID, ids.tenant, ids.sampleVersionID)
	t.Cleanup(func() {
		_, _ = pool.Exec(context.Background(), `DELETE FROM csf_tier_ratings WHERE id = $1`, ratingID)
	})

	plan, err := frameworkversion.DeleteFramework(ctx, pool, safetySlug, frameworkversion.DeleteOptions{})
	if err != nil {
		t.Fatalf("dry run: %v", err)
	}

	repointed := make(chan error, 1)
	var blocked bool
	hook := hookBeginner{pool: pool, afterPlan: func() {
		go func() {
			_, err := pool.Exec(context.Background(), `UPDATE csf_tier_ratings SET framework_version_id = $1 WHERE id = $2`, ids.versionID, ratingID)
			repointed <- err
		}()
		select {
		case err := <-repointed:
			t.Errorf("the repoint returned (%v) while the delete held the framework; the closure rows are not locked", err)
		case <-time.After(750 * time.Millisecond):
			blocked = true
		}
	}}
	done, err := frameworkversion.DeleteFramework(ctx, hook, safetySlug, frameworkversion.DeleteOptions{
		Execute: true, ConfirmDigest: plan.Digest, DeleteTenantData: true, OSUser: "test",
	})
	if err != nil || !done.Deleted {
		t.Fatalf("delete: plan %+v, err %v", done, err)
	}
	if !blocked {
		t.Fatal("the repoint was not observed blocking")
	}
	select {
	case err := <-repointed:
		var pgErr *pgconn.PgError
		if !errors.As(err, &pgErr) || pgErr.Code != "23503" {
			t.Fatalf("the blocked repoint: err = %v, want a foreign-key violation (the parent is gone)", err)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("the blocked repoint never returned after the delete committed")
	}
	var fv string
	if err := pool.QueryRow(ctx, `SELECT framework_version_id::text FROM csf_tier_ratings WHERE id = $1`, ratingID).Scan(&fv); err != nil || fv != ids.sampleVersionID {
		t.Fatalf("the rating was deleted or moved: version %q, err %v", fv, err)
	}
}

// An SCF anchor that lands on the framework after the pre-lock check passes
// is found by the locked plan, and refuses (#3172 item 7).
func TestDeleteFramework_AnchorAddedAfterThePreLockCheckRefuses(t *testing.T) {
	pool := safetySetup(t)
	ctx := context.Background()
	ids := seedStray(t, pool)
	added := false
	hook := hookBeginner{pool: pool, afterAnchorScan: func() {
		if added {
			return // the anchor lands once, between the first run's check and its plan
		}
		added = true
		mustExec(t, pool, `INSERT INTO scf_anchors (id, framework_version_id, scf_id, family, title) VALUES ($1, $2, 'ZZZ-02', 'ZZZ', 'late anchor')`, uuid.NewString(), ids.versionID)
	}}
	plan, err := frameworkversion.DeleteFramework(ctx, hook, safetySlug, frameworkversion.DeleteOptions{DeleteTenantData: true})
	if err == nil || !strings.Contains(err.Error(), "owns 1 SCF anchors") {
		t.Fatalf("err = %v, want the SCF-anchor refusal from the locked plan", err)
	}
	if len(plan.Blockers) == 0 {
		t.Errorf("Blockers is empty: %+v", plan)
	}
	if _, err := frameworkversion.DeleteFramework(ctx, hook, safetySlug, frameworkversion.DeleteOptions{Execute: true, ConfirmDigest: plan.Digest, DeleteTenantData: true}); err == nil {
		t.Fatal("an execute run deleted a framework that owns SCF anchors")
	}
	if frameworkCount(t, pool) != 1 {
		t.Fatal("a refused delete removed the framework")
	}
}

// Every reason is named in one run: an active overlay edge and a ledger row.
func TestDeleteFramework_RefusalNamesEveryReason(t *testing.T) {
	pool := safetySetup(t)
	ctx := context.Background()
	ids := seedStray(t, pool)
	mustExec(t, pool, `INSERT INTO fw_to_scf_overlay_edges (id, tenant_id, framework_requirement_id, scf_anchor_id, relationship_type, strength, rationale, source_ref, status, created_by)
		VALUES ($1, $2, $3, $4, 'intersects_with', 0.5, 'fixture', 'fixture', 'active', 'test')`, uuid.NewString(), ids.tenant, ids.requirementID, ids.sampleAnchorID)
	mustExec(t, pool, postureTargetSQL, ids.tenant, ids.versionID, "test")

	plan, err := frameworkversion.DeleteFramework(ctx, pool, safetySlug, frameworkversion.DeleteOptions{DeleteTenantData: true})
	if err == nil || !strings.Contains(err.Error(), "active tenant overlay edge") || !strings.Contains(err.Error(), "never deleted from") || !strings.Contains(err.Error(), "framework_posture_targets: 1") {
		t.Fatalf("err = %v, want both the active overlay edge and the ledger row named", err)
	}
	if len(plan.Blockers) != 2 {
		t.Fatalf("Blockers = %q, want two", plan.Blockers)
	}
	if _, err := deleteAll(ctx, pool, plan.Digest); err == nil || errors.Is(err, frameworkversion.ErrDeleteNotConfirmed) {
		t.Fatalf("execute: err = %v, want the blockers, ahead of the confirmation", err)
	}
	if frameworkCount(t, pool) != 1 {
		t.Fatal("a refused delete removed the framework")
	}
}

// The ledger proof is by row identity. A count balances when a delete removes
// one ledger row and a writer appends another between the plan and the check;
// the identity check does not (#3172 item 3). A caller that ignored
// Blockers() is the only way a ledger row reaches the delete, so this drives
// the closure directly.
func TestClosure_LedgerProofIsIdentityNotCount(t *testing.T) {
	pool := safetySetup(t)
	ctx := context.Background()
	ids := seedStray(t, pool)
	mustExec(t, pool, postureTargetSQL, ids.tenant, ids.versionID, "stray")
	t.Cleanup(func() {
		_, _ = pool.Exec(context.Background(), `DELETE FROM framework_posture_targets WHERE tenant_id = $1 AND updated_by IN ('stray', 'appended')`, ids.tenant)
	})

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
	if len(closure.Plan().Blockers()) == 0 {
		t.Fatalf("the fixture is wrong: no blocker in %+v", closure.Plan().Tables)
	}
	// A writer appends a ledger row on another version: the table's tenant
	// count is back to what it was once the stray's row is gone.
	mustExec(t, pool, postureTargetSQL, ids.tenant, ids.sampleVersionID, "appended")

	err = closure.Delete(ctx, tx)
	if err == nil || !strings.Contains(err.Error(), "removed 1 tenant row(s) from ledger table framework_posture_targets") {
		t.Fatalf("err = %v, want the ledger-proof failure naming framework_posture_targets", err)
	}
}

// The purge record keeps tenant rows per table with their tenants apart from
// catalog rows, and an unbound-row purge's record is unchanged (#3172 item 6).
func TestDeleteFramework_PurgeRecordSplitsTenantAndCatalogRows(t *testing.T) {
	pool := safetySetup(t)
	ctx := context.Background()
	ids := seedStray(t, pool)
	other := dbtest.SeedTenant(t, pool, "csf_tier_ratings")
	mustExec(t, pool, `INSERT INTO csf_tier_ratings (id, tenant_id, framework_version_id, tier, rated_by) VALUES ($1, $2, $3, (enum_range(NULL::csf_tier))[1], 'test')`, uuid.NewString(), ids.tenant, ids.versionID)
	mustExec(t, pool, `INSERT INTO csf_tier_ratings (id, tenant_id, framework_version_id, tier, rated_by) VALUES ($1, $2, $3, (enum_range(NULL::csf_tier))[2], 'test')`, uuid.NewString(), other, ids.versionID)

	plan, err := frameworkversion.DeleteFramework(ctx, pool, safetySlug, frameworkversion.DeleteOptions{DeleteTenantData: true})
	if err != nil {
		t.Fatalf("dry run: %v", err)
	}
	done, err := deleteAll(ctx, pool, plan.Digest)
	if err != nil || !done.Deleted {
		t.Fatalf("delete: plan %+v, err %v", done, err)
	}
	var tenantJSON, catalogJSON, purgedJSON []byte
	if err := pool.QueryRow(ctx, `SELECT tenant_purged, catalog_purged, purged FROM tenant_data_purges WHERE id = $1`, done.AuditID).Scan(&tenantJSON, &catalogJSON, &purgedJSON); err != nil {
		t.Fatal(err)
	}
	var tenantRows []tenantpurge.TenantCount
	if err := json.Unmarshal(tenantJSON, &tenantRows); err != nil {
		t.Fatalf("tenant_purged %s: %v", tenantJSON, err)
	}
	var ratings *tenantpurge.TenantCount
	for i := range tenantRows {
		if tenantRows[i].Table == "frameworks" || tenantRows[i].Table == "framework_versions" {
			t.Errorf("tenant_purged lists catalog table %s: %s", tenantRows[i].Table, tenantJSON)
		}
		if tenantRows[i].Table == "csf_tier_ratings" {
			ratings = &tenantRows[i]
		}
	}
	want := []string{ids.tenant, other}
	sort.Strings(want)
	if ratings == nil || ratings.Rows != 2 || strings.Join(ratings.TenantIDs, ",") != strings.Join(want, ",") {
		t.Fatalf("tenant_purged csf_tier_ratings = %+v, want 2 rows across tenants %v; record %s", ratings, want, tenantJSON)
	}
	var catalog []tenantpurge.Count
	if err := json.Unmarshal(catalogJSON, &catalog); err != nil {
		t.Fatalf("catalog_purged %s: %v", catalogJSON, err)
	}
	var sawFrameworks bool
	for _, c := range catalog {
		sawFrameworks = sawFrameworks || (c.Table == "frameworks" && c.Rows == 1)
		if c.Table == "csf_tier_ratings" {
			t.Errorf("catalog_purged lists tenant-only table csf_tier_ratings: %s", catalogJSON)
		}
	}
	if !sawFrameworks {
		t.Errorf("catalog_purged = %s, want frameworks: 1", catalogJSON)
	}
}

// Tenant rows reach the stray through control_import_batches, then
// control_import_rows, then control_import_candidates: three hops, two keys
// into the same parent, and a cascade off an SCF anchor outside the closure.
// Each is counted exactly, and the delete removes the chain (#3172 item 9).
func TestDeleteFramework_BatchRowsCandidatesPath(t *testing.T) {
	pool := safetySetup(t)
	ctx := context.Background()
	ids := seedStray(t, pool)
	t.Cleanup(func() {
		_, _ = pool.Exec(context.Background(), `DELETE FROM control_import_batches WHERE tenant_id = $1`, ids.tenant)
	})
	batchID, rowID := uuid.NewString(), uuid.NewString()
	mustExec(t, pool, `INSERT INTO control_import_batches (id, tenant_id, framework_slug, framework_version_id, framework_version, source_filename, source_format) VALUES ($1, $2, $3, $4, '1', 'chain.csv', 'csv')`, batchID, ids.tenant, safetySlug, ids.versionID)
	mustExec(t, pool, `INSERT INTO control_import_rows (id, tenant_id, batch_id, row_number, org_control_id, title, description) VALUES ($1, $2, $3, 1, 'C-1', 't', 'd')`, rowID, ids.tenant, batchID)
	mustExec(t, pool, `INSERT INTO control_import_candidates (tenant_id, batch_id, row_id, rank, scf_anchor_id, scf_id, title, source) VALUES ($1, $2, $3, 1, $4, 'AST-01', 't', 'crosswalk')`, ids.tenant, batchID, rowID, ids.sampleAnchorID)

	plan, err := frameworkversion.DeleteFramework(ctx, pool, safetySlug, frameworkversion.DeleteOptions{DeleteTenantData: true})
	if err != nil {
		t.Fatalf("dry run: %v (plan %+v)", err, plan.Plan.Tables)
	}
	for _, table := range []string{"control_import_batches", "control_import_rows", "control_import_candidates"} {
		if rows, tenantRows, ok := planTable(plan, table); !ok || rows != 1 || tenantRows != 1 {
			t.Errorf("plan: %s rows=%d tenant=%d listed=%v, want exactly 1 tenant row; plan %+v", table, rows, tenantRows, ok, plan.Plan.Tables)
		}
	}
	done, err := deleteAll(ctx, pool, plan.Digest)
	if err != nil || !done.Deleted {
		t.Fatalf("delete: plan %+v, err %v", done, err)
	}
	var n int
	if err := pool.QueryRow(ctx, `SELECT (SELECT count(*) FROM control_import_batches WHERE id = $1) + (SELECT count(*) FROM control_import_rows WHERE id = $2) + (SELECT count(*) FROM control_import_candidates WHERE row_id = $2)`, batchID, rowID).Scan(&n); err != nil || n != 0 {
		t.Fatalf("chain rows left after the delete: %d (err %v)", n, err)
	}
	var sampleAnchors int
	if err := pool.QueryRow(ctx, `SELECT count(*) FROM scf_anchors WHERE id = $1`, ids.sampleAnchorID).Scan(&sampleAnchors); err != nil || sampleAnchors != 1 {
		t.Fatalf("the SCF anchor outside the closure was touched: %d (err %v)", sampleAnchors, err)
	}
}
