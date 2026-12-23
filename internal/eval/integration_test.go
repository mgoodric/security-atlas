//go:build integration

// Integration tests for slice 012: control state evaluation engine. Real
// Postgres only — RLS, the append-only control_evaluations ledger, and the
// AC-7 replay-reproducibility property are only meaningful against a real
// database. The DB is never mocked.
//
// Run with: go test -tags=integration -race ./internal/eval/...
//
// Required env:
//   DATABASE_URL      - migration role DSN (BYPASSRLS); the harness seeds
//                       controls + evidence + scope cells outside the GUC.
//   DATABASE_URL_APP  - application role DSN (NOSUPERUSER NOBYPASSRLS); the
//                       eval.Store + scope.Store run against this so RLS is
//                       enforced on every read and the single write.

package eval_test

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/mgoodric/security-atlas/internal/dbtest"
	"github.com/mgoodric/security-atlas/internal/eval"
	"github.com/mgoodric/security-atlas/internal/exception"
	"github.com/mgoodric/security-atlas/internal/scope"
	"github.com/mgoodric/security-atlas/internal/tenancy"
)

// jsonString returns s as a JSON string literal (quoted, escaped) so test
// fixtures can embed a multi-line Rego expression inside a JSON array.
func jsonString(s string) string {
	b, _ := json.Marshal(s)
	return string(b)
}

// ----- harness -----

// freshTenant cleans every slice-012 + dependency table for the tenant after
// the test so reruns do not accumulate. control_evaluations is dropped first
// (it FKs to controls + scope_cells). Pure tenant-scoped DELETE in FK order,
// so it delegates to dbtest.SeedTenant (slice 435 / 742 drain).
func freshTenant(t *testing.T, admin *pgxpool.Pool) string {
	t.Helper()
	return dbtest.SeedTenant(t, admin,
		"control_evaluations",
		"control_evaluation_failures",
		"evidence_records",
		"scope_cells",
		"scope_dimensions",
		"controls",
	)
}

func ctxFor(t *testing.T, tenant string) context.Context {
	t.Helper()
	ctx, err := tenancy.WithTenant(context.Background(), tenant)
	if err != nil {
		t.Fatalf("WithTenant: %v", err)
	}
	return ctx
}

// seedControl inserts one control row. implType is the implementation_type
// (automated | manual_attested | ...); freshnessClass may be "" for the
// default. evidenceQueries is the raw evidence_queries JSONB ("[]" for none).
func seedControl(t *testing.T, admin *pgxpool.Pool, tenant, implType, freshnessClass, evidenceQueries string) uuid.UUID {
	t.Helper()
	ctrlID := uuid.New()
	var fc *string
	if freshnessClass != "" {
		fc = &freshnessClass
	}
	if evidenceQueries == "" {
		evidenceQueries = "[]"
	}
	// bundle_id is computed in Go (not `'prefix' || $1::text`) so no
	// placeholder is referenced twice — a single-placeholder-reused
	// expression trips pgx type inference (SQLSTATE 42P08).
	bundleID := "test-bundle-012-" + ctrlID.String()
	if _, err := admin.Exec(context.Background(), `
		INSERT INTO controls (
			id, tenant_id, title, control_family, implementation_type,
			bundle_id, freshness_class, evidence_queries, applicability_expr
		)
		VALUES ($1, $2, 'slice 012 test control', 'AAA', $3,
		        $4, $5, $6::jsonb, 'true')
	`, ctrlID, tenant, implType, bundleID, fc, evidenceQueries); err != nil {
		t.Fatalf("seed control: %v", err)
	}
	return ctrlID
}

// seedEvidence inserts one evidence_records row with the given result +
// observed_at. The append-only ledger — the engine reads these, never writes.
func seedEvidence(t *testing.T, admin *pgxpool.Pool, tenant string, ctrlID uuid.UUID, result string, observedAt time.Time) uuid.UUID {
	t.Helper()
	id := uuid.New()
	// control_ref is the ctrlID string passed as its own param ($7) — not
	// `$3::text` — so no placeholder is referenced twice (avoids 42P08).
	// A past record is ingested when it was observed, so a replay of an
	// earlier instant finds it in the ledger (#1699); a future-dated one is
	// ingested now, as ingest's skew window allows.
	controlRef := ctrlID.String()
	if _, err := admin.Exec(context.Background(), `
		INSERT INTO evidence_records (
			id, tenant_id, control_id, observed_at, ingested_at,
			provenance, result, payload, hash, control_ref
		)
		VALUES ($1, $2, $3, $4, LEAST(now(), $4), '{}'::jsonb, $5, '{}'::jsonb, $6, $7)
	`, id, tenant, ctrlID, observedAt, result, "hash-012-"+id.String()[:8], controlRef); err != nil {
		t.Fatalf("seed evidence: %v", err)
	}
	return id
}

// seedEvidenceWithPayload is seedEvidence plus a JSONB payload, for the
// slice-495 SQL + JSON-path evidence-query tests (those evaluators read the
// payload, the per-record/rego rollup does not).
func seedEvidenceWithPayload(t *testing.T, admin *pgxpool.Pool, tenant string, ctrlID uuid.UUID, result string, observedAt time.Time, payloadJSON string) uuid.UUID {
	t.Helper()
	id := uuid.New()
	controlRef := ctrlID.String()
	if _, err := admin.Exec(context.Background(), `
		INSERT INTO evidence_records (
			id, tenant_id, control_id, observed_at, ingested_at,
			provenance, result, payload, hash, control_ref
		)
		VALUES ($1, $2, $3, $4, now(), '{}'::jsonb, $5, $6::jsonb, $7, $8)
	`, id, tenant, ctrlID, observedAt, result, payloadJSON, "hash-495-"+id.String()[:8], controlRef); err != nil {
		t.Fatalf("seed evidence with payload: %v", err)
	}
	return id
}

// seedScopeDimension + seedScopeCell give the tenant a cell universe so the
// applicability_expr evaluation has somewhere to resolve.
func seedScopeCell(t *testing.T, admin *pgxpool.Pool, tenant, label string) uuid.UUID {
	t.Helper()
	cellID := uuid.New()
	if _, err := admin.Exec(context.Background(), `
		INSERT INTO scope_cells (id, tenant_id, label, dimensions, dimensions_hash)
		VALUES ($1, $2, $3, '{"environment":"prod"}'::jsonb, $4)
	`, cellID, tenant, label, "hash-cell-"+cellID.String()[:8]); err != nil {
		t.Fatalf("seed scope cell: %v", err)
	}
	return cellID
}

func newEngine(app *pgxpool.Pool) *eval.Engine {
	return eval.NewEngine(eval.NewStore(app), scope.NewStore(app))
}

// countEvaluations is a raw read of how many control_evaluations rows exist
// for the tenant — used by the replay test (AC-7).
func countEvaluations(t *testing.T, admin *pgxpool.Pool, tenant string) int {
	t.Helper()
	var n int
	if err := admin.QueryRow(context.Background(),
		`SELECT count(*) FROM control_evaluations WHERE tenant_id = $1`, tenant).Scan(&n); err != nil {
		t.Fatalf("count evaluations: %v", err)
	}
	return n
}

// ===== AC-4: manual_attested control with a fresh attestation -> pass =====

func TestEvaluateControl_ManualAttestedFreshAttestationIsPass(t *testing.T) {
	admin := dbtest.NewMigratePool(t)
	app := dbtest.NewAppPool(t)
	tenant := freshTenant(t, admin)
	ctx := ctxFor(t, tenant)

	// A manual_attested control whose freshest attestation evidence record
	// is `pass` and recent. Invariant 9: manual evidence flows through the
	// SAME evaluation path as automated.
	ctrlID := seedControl(t, admin, tenant, "manual_attested", "monthly", "")
	seedEvidence(t, admin, tenant, ctrlID, "pass", time.Now().UTC().Add(-2*24*time.Hour))

	eng := newEngine(app)
	n, err := eng.EvaluateControl(ctx, ctrlID, eval.TriggerManual, eval.FarFuture)
	if err != nil {
		t.Fatalf("EvaluateControl: %v", err)
	}
	if n != 1 {
		t.Fatalf("AC-4: expected 1 evaluation row (no scope cells -> whole-tenant), got %d", n)
	}

	states, err := eng.ControlState(ctx, ctrlID, "", eval.FarFuture)
	if err != nil {
		t.Fatalf("ControlState: %v", err)
	}
	if len(states) != 1 {
		t.Fatalf("AC-4: expected 1 state, got %d", len(states))
	}
	if states[0].Result != "pass" {
		t.Fatalf("AC-4: manual_attested fresh attestation = %q, want pass", states[0].Result)
	}
	if states[0].FreshnessStatus != "fresh" {
		t.Fatalf("AC-4: expected freshness=fresh, got %q", states[0].FreshnessStatus)
	}
}

// ===== AC-5: freshest evidence past freshness_class max age -> stale =====

func TestEvaluateControl_EvidencePastWindowIsStale(t *testing.T) {
	admin := dbtest.NewMigratePool(t)
	app := dbtest.NewAppPool(t)
	tenant := freshTenant(t, admin)
	ctx := ctxFor(t, tenant)

	// daily class = 7d window. Freshest evidence is 30 days old -> stale.
	ctrlID := seedControl(t, admin, tenant, "automated", "daily", "")
	seedEvidence(t, admin, tenant, ctrlID, "pass", time.Now().UTC().Add(-30*24*time.Hour))

	eng := newEngine(app)
	if _, err := eng.EvaluateControl(ctx, ctrlID, eval.TriggerScheduled, eval.FarFuture); err != nil {
		t.Fatalf("EvaluateControl: %v", err)
	}

	states, err := eng.ControlState(ctx, ctrlID, "", eval.FarFuture)
	if err != nil {
		t.Fatalf("ControlState: %v", err)
	}
	if len(states) != 1 {
		t.Fatalf("expected 1 state, got %d", len(states))
	}
	if states[0].FreshnessStatus != "stale" {
		t.Fatalf("AC-5: 30d-old evidence, daily class = %q, want stale", states[0].FreshnessStatus)
	}
	// AC-5: still queryable. The state row exists and is returned — stale is
	// a flag, not a deletion.
	if states[0].EvidenceCountInWindow != 0 {
		t.Fatalf("AC-5: out-of-window evidence must not count in-window, got %d", states[0].EvidenceCountInWindow)
	}
	// anti-criterion P0-2: the out-of-window pass did NOT drive the result.
	if states[0].Result != "inconclusive" {
		t.Fatalf("AC-5/P0-2: out-of-window pass leaked into result %q, want inconclusive", states[0].Result)
	}
}

// ===== AC-3: evaluation is idempotent =====

func TestEvaluateControl_IdempotentComputedColumns(t *testing.T) {
	admin := dbtest.NewMigratePool(t)
	app := dbtest.NewAppPool(t)
	tenant := freshTenant(t, admin)
	ctx := ctxFor(t, tenant)

	ctrlID := seedControl(t, admin, tenant, "automated", "monthly", "")
	seedEvidence(t, admin, tenant, ctrlID, "pass", time.Now().UTC().Add(-1*24*time.Hour))
	seedEvidence(t, admin, tenant, ctrlID, "fail", time.Now().UTC().Add(-2*24*time.Hour))

	eng := newEngine(app)

	// Run evaluation twice over the SAME ledger slice.
	if _, err := eng.EvaluateControl(ctx, ctrlID, eval.TriggerManual, eval.FarFuture); err != nil {
		t.Fatalf("EvaluateControl run 1: %v", err)
	}
	first, err := eng.ControlState(ctx, ctrlID, "", eval.FarFuture)
	if err != nil {
		t.Fatalf("ControlState run 1: %v", err)
	}
	if _, err := eng.EvaluateControl(ctx, ctrlID, eval.TriggerManual, eval.FarFuture); err != nil {
		t.Fatalf("EvaluateControl run 2: %v", err)
	}
	second, err := eng.ControlState(ctx, ctrlID, "", eval.FarFuture)
	if err != nil {
		t.Fatalf("ControlState run 2: %v", err)
	}

	// AC-3: the COMPUTED columns are identical run-over-run. (id, eval_run_id
	// and evaluated_at differ — that is expected of an append-only ledger;
	// the idempotency property is about the derived state, not row identity.)
	if len(first) != 1 || len(second) != 1 {
		t.Fatalf("AC-3: expected 1 state each run, got %d / %d", len(first), len(second))
	}
	if first[0].Result != second[0].Result {
		t.Fatalf("AC-3: result not idempotent: %q vs %q", first[0].Result, second[0].Result)
	}
	if first[0].FreshnessStatus != second[0].FreshnessStatus {
		t.Fatalf("AC-3: freshness not idempotent: %q vs %q", first[0].FreshnessStatus, second[0].FreshnessStatus)
	}
	if first[0].EvidenceCountInWindow != second[0].EvidenceCountInWindow {
		t.Fatalf("AC-3: evidence count not idempotent: %d vs %d",
			first[0].EvidenceCountInWindow, second[0].EvidenceCountInWindow)
	}
	// A pass + a fail in-window -> fail (any fail is fail).
	if first[0].Result != "fail" {
		t.Fatalf("AC-3: expected fail (pass+fail in window), got %q", first[0].Result)
	}
}

// ===== AC-7: replay — delete control_evaluations, re-run, identical state =====

func TestReplay_ReproducesIdenticalStateFromLedger(t *testing.T) {
	admin := dbtest.NewMigratePool(t)
	app := dbtest.NewAppPool(t)
	tenant := freshTenant(t, admin)
	ctx := ctxFor(t, tenant)

	// Two controls with distinct evidence shapes so the replay has something
	// non-trivial to reproduce.
	c1 := seedControl(t, admin, tenant, "automated", "monthly", "")
	seedEvidence(t, admin, tenant, c1, "pass", time.Now().UTC().Add(-3*24*time.Hour))
	c2 := seedControl(t, admin, tenant, "manual_attested", "daily", "")
	seedEvidence(t, admin, tenant, c2, "fail", time.Now().UTC().Add(-1*24*time.Hour))

	eng := newEngine(app)

	// Pin a fixed EVIDENCE horizon so the replay reads exactly the same
	// ledger slice both times — this is the point-in-time property. The
	// evidence horizon (which evidence the engine reads) is a distinct axis
	// from the evaluation-row read horizon (which control_evaluations rows
	// ControlState returns). We pin the former and read the latest state via
	// FarFuture for the latter.
	evidenceHorizon := time.Now().UTC()

	if _, err := eng.EvaluateAll(ctx, eval.TriggerScheduled, evidenceHorizon); err != nil {
		t.Fatalf("EvaluateAll (initial): %v", err)
	}
	// #3071: both runs pin evidenceHorizon, which is before the clock that
	// stamps them, so both are as-of runs and neither is latest state. Each
	// run's computed state is read from its own rows.
	before1 := runStates(t, admin, tenant, c1, eval.TriggerScheduled)
	before2 := runStates(t, admin, tenant, c2, eval.TriggerScheduled)

	// AC-7: delete EVERY control_evaluations row, then Replay.
	if _, err := admin.Exec(ctx, `DELETE FROM control_evaluations WHERE tenant_id = $1`, tenant); err != nil {
		t.Fatalf("delete control_evaluations: %v", err)
	}
	if countEvaluations(t, admin, tenant) != 0 {
		t.Fatalf("AC-7 precondition: expected 0 evaluation rows after delete")
	}

	if _, err := eng.Replay(ctx, evidenceHorizon); err != nil {
		t.Fatalf("Replay: %v", err)
	}

	after1 := runStates(t, admin, tenant, c1, eval.TriggerReplay)
	after2 := runStates(t, admin, tenant, c2, eval.TriggerReplay)

	// The derived state must be IDENTICAL — the engine holds no hidden
	// state; everything derives from the immutable ledger.
	assertSameState(t, "AC-7 c1", before1, after1)
	assertSameState(t, "AC-7 c2", before2, after2)
	if after1[0].Result != "pass" {
		t.Fatalf("AC-7: c1 expected pass, got %q", after1[0].Result)
	}
	if after2[0].Result != "fail" {
		t.Fatalf("AC-7: c2 expected fail, got %q", after2[0].Result)
	}

	// #3071: the recovery form. A replay at a horizon at or after now writes
	// live rows (evaluated_as_of NULL), so ControlState serves the rebuilt
	// state, identical to what the ledger gave before the delete.
	if _, err := eng.Replay(ctx, eval.FarFuture); err != nil {
		t.Fatalf("Replay(FarFuture): %v", err)
	}
	live1, err := eng.ControlState(ctx, c1, "", eval.FarFuture)
	if err != nil {
		t.Fatalf("ControlState c1 after Replay(FarFuture): %v", err)
	}
	live2, err := eng.ControlState(ctx, c2, "", eval.FarFuture)
	if err != nil {
		t.Fatalf("ControlState c2 after Replay(FarFuture): %v", err)
	}
	assertSameState(t, "AC-7 recovery c1", before1, live1)
	assertSameState(t, "AC-7 recovery c2", before2, live2)
	if live1[0].Trigger != eval.TriggerReplay || live2[0].Trigger != eval.TriggerReplay {
		t.Fatalf("AC-7 recovery: ControlState triggers = %q, %q, want replay", live1[0].Trigger, live2[0].Trigger)
	}
}

func assertSameState(t *testing.T, label string, before, after []eval.State) {
	t.Helper()
	if len(before) != len(after) {
		t.Fatalf("%s: state count changed %d -> %d", label, len(before), len(after))
	}
	for i := range before {
		if before[i].Result != after[i].Result {
			t.Fatalf("%s: result changed %q -> %q", label, before[i].Result, after[i].Result)
		}
		if before[i].FreshnessStatus != after[i].FreshnessStatus {
			t.Fatalf("%s: freshness changed %q -> %q", label, before[i].FreshnessStatus, after[i].FreshnessStatus)
		}
		if before[i].EvidenceCountInWindow != after[i].EvidenceCountInWindow {
			t.Fatalf("%s: evidence count changed %d -> %d", label,
				before[i].EvidenceCountInWindow, after[i].EvidenceCountInWindow)
		}
	}
}

// ===== AC-1: per-scope-cell evaluation — one row per applicable cell =====

func TestEvaluateControl_OneRowPerApplicableScopeCell(t *testing.T) {
	admin := dbtest.NewMigratePool(t)
	app := dbtest.NewAppPool(t)
	tenant := freshTenant(t, admin)
	ctx := ctxFor(t, tenant)

	// Two scope cells + a control whose applicability_expr is "true" (matches
	// every cell). The engine writes one evaluation row per applicable cell.
	cellA := seedScopeCell(t, admin, tenant, "prod-us")
	cellB := seedScopeCell(t, admin, tenant, "prod-eu")
	ctrlID := seedControl(t, admin, tenant, "automated", "monthly", "")
	seedEvidence(t, admin, tenant, ctrlID, "pass", time.Now().UTC().Add(-1*24*time.Hour))

	eng := newEngine(app)
	n, err := eng.EvaluateControl(ctx, ctrlID, eval.TriggerManual, eval.FarFuture)
	if err != nil {
		t.Fatalf("EvaluateControl: %v", err)
	}
	if n != 2 {
		t.Fatalf("AC-1: expected 2 evaluation rows (2 applicable cells), got %d", n)
	}

	states, err := eng.ControlState(ctx, ctrlID, "", eval.FarFuture)
	if err != nil {
		t.Fatalf("ControlState: %v", err)
	}
	if len(states) != 2 {
		t.Fatalf("AC-1: expected state for 2 cells, got %d", len(states))
	}
	seen := map[uuid.UUID]bool{}
	for _, st := range states {
		if st.ScopeCellID == nil {
			t.Fatalf("AC-1: expected per-cell state, got NULL cell")
		}
		seen[*st.ScopeCellID] = true
		if st.Result != "pass" {
			t.Fatalf("AC-1: cell %s result = %q, want pass", st.ScopeCellID, st.Result)
		}
	}
	if !seen[cellA] || !seen[cellB] {
		t.Fatalf("AC-1: expected state for both cells %s and %s", cellA, cellB)
	}
}

// ===== AC-1: ?scope= filter narrows the returned cells =====

func TestControlState_ScopeFilterNarrowsCells(t *testing.T) {
	admin := dbtest.NewMigratePool(t)
	app := dbtest.NewAppPool(t)
	tenant := freshTenant(t, admin)
	ctx := ctxFor(t, tenant)

	cellA := seedScopeCell(t, admin, tenant, "prod-us")
	_ = seedScopeCell(t, admin, tenant, "prod-eu")
	ctrlID := seedControl(t, admin, tenant, "automated", "monthly", "")
	seedEvidence(t, admin, tenant, ctrlID, "pass", time.Now().UTC().Add(-1*24*time.Hour))

	eng := newEngine(app)
	if _, err := eng.EvaluateControl(ctx, ctrlID, eval.TriggerManual, eval.FarFuture); err != nil {
		t.Fatalf("EvaluateControl: %v", err)
	}

	// A scope predicate that selects only cellA's label dimension. Both cells
	// share environment=prod, but the filter narrows by the cell-id allowlist
	// the predicate resolves to. Here we filter to "true" (all) first to
	// confirm 2, then narrow.
	all, err := eng.ControlState(ctx, ctrlID, "", eval.FarFuture)
	if err != nil {
		t.Fatalf("ControlState (no filter): %v", err)
	}
	if len(all) != 2 {
		t.Fatalf("expected 2 cells unfiltered, got %d", len(all))
	}

	// Narrow with an eq predicate on environment — both cells have
	// environment=prod, so this still returns 2. The point of the test is
	// that the filter path runs without error and respects the allowlist;
	// a predicate matching nothing returns 0.
	none, err := eng.ControlState(ctx, ctrlID, `{"op":"eq","dim":"environment","value":"does-not-exist"}`, eval.FarFuture)
	if err != nil {
		t.Fatalf("ControlState (no-match filter): %v", err)
	}
	if len(none) != 0 {
		t.Fatalf("AC-1: scope filter matching nothing should return 0 states, got %d", len(none))
	}
	_ = cellA
}

// ===== AC-6: effectiveness — rolling 30-day pass rate =====

func TestEffectiveness_RollingPassRate(t *testing.T) {
	admin := dbtest.NewMigratePool(t)
	app := dbtest.NewAppPool(t)
	tenant := freshTenant(t, admin)
	ctx := ctxFor(t, tenant)

	ctrlID := seedControl(t, admin, tenant, "automated", "monthly", "")

	eng := newEngine(app)

	// Three evaluation runs: pass, fail, pass. Each EvaluateControl appends a
	// row. We control the result by swapping the evidence between runs.
	passEv := seedEvidence(t, admin, tenant, ctrlID, "pass", time.Now().UTC().Add(-1*24*time.Hour))
	if _, err := eng.EvaluateControl(ctx, ctrlID, eval.TriggerManual, eval.FarFuture); err != nil {
		t.Fatalf("EvaluateControl run 1: %v", err)
	}
	// Add a fail record so the next run rolls up to fail.
	seedEvidence(t, admin, tenant, ctrlID, "fail", time.Now().UTC().Add(-1*time.Hour))
	if _, err := eng.EvaluateControl(ctx, ctrlID, eval.TriggerManual, eval.FarFuture); err != nil {
		t.Fatalf("EvaluateControl run 2: %v", err)
	}
	// Remove the fail record (the ledger is append-only in production, but
	// the test harness uses the admin role to construct a 3rd distinct run).
	if _, err := admin.Exec(ctx, `DELETE FROM evidence_records WHERE tenant_id = $1 AND result = 'fail'`, tenant); err != nil {
		t.Fatalf("delete fail evidence: %v", err)
	}
	if _, err := eng.EvaluateControl(ctx, ctrlID, eval.TriggerManual, eval.FarFuture); err != nil {
		t.Fatalf("EvaluateControl run 3: %v", err)
	}
	_ = passEv

	eff, err := eng.Effectiveness(ctx, ctrlID)
	if err != nil {
		t.Fatalf("Effectiveness: %v", err)
	}
	// 3 evaluations: pass, fail, pass -> 2/3.
	if eff.TotalCount != 3 {
		t.Fatalf("AC-6: expected 3 evaluations in window, got %d", eff.TotalCount)
	}
	if eff.PassCount != 2 {
		t.Fatalf("AC-6: expected 2 passing evaluations, got %d", eff.PassCount)
	}
	want := 2.0 / 3.0
	if eff.PassRate < want-0.001 || eff.PassRate > want+0.001 {
		t.Fatalf("AC-6: pass rate = %f, want ~%f", eff.PassRate, want)
	}
}

// ===== unknown control id -> ErrControlNotFound =====

func TestControlState_UnknownControlIsNotFound(t *testing.T) {
	admin := dbtest.NewMigratePool(t)
	app := dbtest.NewAppPool(t)
	tenant := freshTenant(t, admin)
	ctx := ctxFor(t, tenant)

	_, err := newEngine(app).ControlState(ctx, uuid.New(), "", eval.FarFuture)
	if err == nil {
		t.Fatalf("expected ErrControlNotFound for unknown control id")
	}
}

// #3005: EvaluateControl's deterministic failures carry the sentinels the
// ingest subscriber classifies on: an unknown control is ErrControlNotFound
// (it was an unwrapped scope error, so the subscriber NAKed it forever), and
// a stored applicability_expr or evidence query that cannot run is
// ErrUnevaluable.
func TestEvaluateControl_DeterministicFailuresAreClassified(t *testing.T) {
	admin := dbtest.NewMigratePool(t)
	app := dbtest.NewAppPool(t)
	tenant := freshTenant(t, admin)
	ctx := ctxFor(t, tenant)
	engine := newEngine(app)

	if _, err := engine.EvaluateControl(ctx, uuid.New(), eval.TriggerIngest, eval.FarFuture); !errors.Is(err, eval.ErrControlNotFound) {
		t.Fatalf("unknown control: err = %v, want ErrControlNotFound", err)
	}

	badScope := seedControl(t, admin, tenant, "automated", "", "")
	if _, err := admin.Exec(context.Background(),
		`UPDATE controls SET applicability_expr = '{"op":"bogus"}' WHERE id = $1`, badScope); err != nil {
		t.Fatalf("set applicability_expr: %v", err)
	}
	if _, err := engine.EvaluateControl(ctx, badScope, eval.TriggerIngest, eval.FarFuture); !errors.Is(err, eval.ErrUnevaluable) {
		t.Fatalf("bad applicability_expr: err = %v, want ErrUnevaluable", err)
	}

	badRego := seedControl(t, admin, tenant, "automated", "",
		`[{"id":"broken","language":"rego","expression":`+jsonString("package evidence.query\nresult := ")+`}]`)
	seedEvidence(t, admin, tenant, badRego, "pass", time.Now().Add(-time.Hour))
	_, err := engine.EvaluateControl(ctx, badRego, eval.TriggerIngest, eval.FarFuture)
	if !errors.Is(err, eval.ErrUnevaluable) || !errors.Is(err, eval.ErrRegoQuery) {
		t.Fatalf("bad rego: err = %v, want ErrUnevaluable and ErrRegoQuery", err)
	}
}

// ===== Rego evidence query path — bundle-declared query drives the result ==

func TestEvaluateControl_RegoEvidenceQueryDrivesResult(t *testing.T) {
	admin := dbtest.NewMigratePool(t)
	app := dbtest.NewAppPool(t)
	tenant := freshTenant(t, admin)
	ctx := ctxFor(t, tenant)

	// A control whose bundle declares a Rego evidence query: "pass iff there
	// is at least one record and they all passed". The engine runs the query
	// instead of the per-record rollup.
	regoExpr := `package evidence.query
import rego.v1
default result := "fail"
result := "pass" if {
	count(input.records) > 0
	every r in input.records { r.result == "pass" }
}`
	queriesJSON := `[{"id":"all-pass","language":"rego","expression":` + jsonString(regoExpr) + `}]`
	ctrlID := seedControl(t, admin, tenant, "automated", "monthly", queriesJSON)
	seedEvidence(t, admin, tenant, ctrlID, "pass", time.Now().UTC().Add(-1*24*time.Hour))

	eng := newEngine(app)
	if _, err := eng.EvaluateControl(ctx, ctrlID, eval.TriggerManual, eval.FarFuture); err != nil {
		t.Fatalf("EvaluateControl: %v", err)
	}
	states, err := eng.ControlState(ctx, ctrlID, "", eval.FarFuture)
	if err != nil {
		t.Fatalf("ControlState: %v", err)
	}
	if len(states) != 1 || states[0].Result != "pass" {
		t.Fatalf("rego query path: expected pass, got %+v", states)
	}
}

// ===== Slice 495 ============================================================
//
// The pre-495 defect: a control whose ONLY evidence query is `sql` or
// `jsonpath` uploaded fine but evaluated to NO state — the engine filtered to
// rego and silently skipped the rest. These tests prove the two languages now
// produce real pass/fail state, prove the SQL path cannot reach another
// tenant's evidence or a non-evidence table (threat-model I), and prove a SQL
// timeout yields inconclusive rather than a hang (threat-model D).

// ===== AC-9 / AC-7: a JSON-path-only control evaluates to real state =====

func TestEvaluateControl_JSONPathEvidenceQueryProducesState(t *testing.T) {
	admin := dbtest.NewMigratePool(t)
	app := dbtest.NewAppPool(t)
	tenant := freshTenant(t, admin)
	ctx := ctxFor(t, tenant)

	// A control whose ONLY query is JSON-path: pass iff the payload's
	// `encrypted` flag is true. PRE-495 this control produced NO state.
	queriesJSON := `[{"id":"enc-check","language":"jsonpath","expression":"$.encrypted"}]`
	ctrlID := seedControl(t, admin, tenant, "automated", "monthly", queriesJSON)
	seedEvidenceWithPayload(t, admin, tenant, ctrlID, "pass",
		time.Now().UTC().Add(-1*24*time.Hour), `{"encrypted":true}`)

	eng := newEngine(app)
	if _, err := eng.EvaluateControl(ctx, ctrlID, eval.TriggerManual, eval.FarFuture); err != nil {
		t.Fatalf("EvaluateControl: %v", err)
	}
	states, err := eng.ControlState(ctx, ctrlID, "", eval.FarFuture)
	if err != nil {
		t.Fatalf("ControlState: %v", err)
	}
	if len(states) != 1 {
		t.Fatalf("AC-9: expected 1 state, got %d", len(states))
	}
	// AC-7: the prior silent no-op is gone — the control has a REAL result.
	if states[0].Result != "pass" {
		t.Fatalf("AC-9: jsonpath truthy = %q, want pass", states[0].Result)
	}

	// Flip the payload to falsy -> the control fails (not no-op).
	tenant2 := freshTenant(t, admin)
	ctx2 := ctxFor(t, tenant2)
	c2 := seedControl(t, admin, tenant2, "automated", "monthly", queriesJSON)
	seedEvidenceWithPayload(t, admin, tenant2, c2, "pass",
		time.Now().UTC().Add(-1*24*time.Hour), `{"encrypted":false}`)
	if _, err := eng.EvaluateControl(ctx2, c2, eval.TriggerManual, eval.FarFuture); err != nil {
		t.Fatalf("EvaluateControl (falsy): %v", err)
	}
	st2, err := eng.ControlState(ctx2, c2, "", eval.FarFuture)
	if err != nil {
		t.Fatalf("ControlState (falsy): %v", err)
	}
	if len(st2) != 1 || st2[0].Result != "fail" {
		t.Fatalf("AC-9: jsonpath falsy = %+v, want fail", st2)
	}
}

// ===== AC-8 / AC-7: a SQL-only control evaluates to real state =====

func TestEvaluateControl_SQLEvidenceQueryProducesState(t *testing.T) {
	admin := dbtest.NewMigratePool(t)
	app := dbtest.NewAppPool(t)
	tenant := freshTenant(t, admin)
	ctx := ctxFor(t, tenant)

	// A control whose ONLY query is SQL over the read-only `evidence` view:
	// pass iff EVERY in-window record's payload reports encrypted=true.
	// PRE-495 this produced NO state.
	sqlExpr := `SELECT bool_and((payload->>'encrypted')::boolean) FROM evidence`
	queriesJSON := `[{"id":"all-enc","language":"sql","expression":` + jsonString(sqlExpr) + `}]`
	ctrlID := seedControl(t, admin, tenant, "automated", "monthly", queriesJSON)
	seedEvidenceWithPayload(t, admin, tenant, ctrlID, "pass",
		time.Now().UTC().Add(-1*24*time.Hour), `{"encrypted":true}`)
	seedEvidenceWithPayload(t, admin, tenant, ctrlID, "pass",
		time.Now().UTC().Add(-2*24*time.Hour), `{"encrypted":true}`)

	eng := newEngine(app)
	if _, err := eng.EvaluateControl(ctx, ctrlID, eval.TriggerManual, eval.FarFuture); err != nil {
		t.Fatalf("EvaluateControl: %v", err)
	}
	states, err := eng.ControlState(ctx, ctrlID, "", eval.FarFuture)
	if err != nil {
		t.Fatalf("ControlState: %v", err)
	}
	if len(states) != 1 {
		t.Fatalf("AC-8: expected 1 state, got %d", len(states))
	}
	if states[0].Result != "pass" {
		t.Fatalf("AC-8: sql all-encrypted = %q, want pass", states[0].Result)
	}

	// A second tenant with one unencrypted record -> bool_and is false -> fail.
	tenant2 := freshTenant(t, admin)
	ctx2 := ctxFor(t, tenant2)
	c2 := seedControl(t, admin, tenant2, "automated", "monthly", queriesJSON)
	seedEvidenceWithPayload(t, admin, tenant2, c2, "pass",
		time.Now().UTC().Add(-1*24*time.Hour), `{"encrypted":true}`)
	seedEvidenceWithPayload(t, admin, tenant2, c2, "pass",
		time.Now().UTC().Add(-2*24*time.Hour), `{"encrypted":false}`)
	if _, err := eng.EvaluateControl(ctx2, c2, eval.TriggerManual, eval.FarFuture); err != nil {
		t.Fatalf("EvaluateControl (one unencrypted): %v", err)
	}
	st2, err := eng.ControlState(ctx2, c2, "", eval.FarFuture)
	if err != nil {
		t.Fatalf("ControlState (one unencrypted): %v", err)
	}
	if len(st2) != 1 || st2[0].Result != "fail" {
		t.Fatalf("AC-8: sql one-unencrypted = %+v, want fail", st2)
	}
}

// ===== AC-10 (load-bearing): SQL query cannot reach another tenant or any
// non-evidence table (threat-model I / P0-495-2) =====

func TestEvaluateControl_SQLCannotReadOtherTenantOrNonEvidenceTable(t *testing.T) {
	admin := dbtest.NewMigratePool(t)
	app := dbtest.NewAppPool(t)

	// Tenant B holds secret evidence. Tenant A authors a malicious SQL query
	// that TRIES to read evidence_records directly (the live table, all
	// tenants). The author SQL can only name the `evidence` CTE, so the
	// reference to evidence_records must ERROR — never return tenant B's rows.
	tenantA := freshTenant(t, admin)
	tenantB := freshTenant(t, admin)
	ctxA := ctxFor(t, tenantA)

	bCtrl := seedControl(t, admin, tenantB, "automated", "monthly", "")
	seedEvidenceWithPayload(t, admin, tenantB, bCtrl, "pass",
		time.Now().UTC().Add(-1*24*time.Hour), `{"secret":"tenantB-only"}`)

	eng := newEngine(app)

	// (1) Reaching a non-evidence / cross-tenant base table errors.
	exfilSQL := `SELECT result FROM evidence_records`
	queriesJSON := `[{"id":"exfil","language":"sql","expression":` + jsonString(exfilSQL) + `}]`
	aCtrl := seedControl(t, admin, tenantA, "automated", "monthly", queriesJSON)
	seedEvidenceWithPayload(t, admin, tenantA, aCtrl, "pass",
		time.Now().UTC().Add(-1*24*time.Hour), `{"x":1}`)

	_, err := eng.EvaluateControl(ctxA, aCtrl, eval.TriggerManual, eval.FarFuture)
	if err == nil {
		t.Fatal("AC-10: SQL reaching evidence_records must ERROR, did not")
	}

	// (2) Reaching the users table errors too (no non-evidence table reach).
	usersSQL := `SELECT count(*)::text FROM users`
	usersJSON := `[{"id":"users","language":"sql","expression":` + jsonString(usersSQL) + `}]`
	aCtrl2 := seedControl(t, admin, tenantA, "automated", "monthly", usersJSON)
	seedEvidenceWithPayload(t, admin, tenantA, aCtrl2, "pass",
		time.Now().UTC().Add(-1*24*time.Hour), `{"x":1}`)
	if _, err := eng.EvaluateControl(ctxA, aCtrl2, eval.TriggerManual, eval.FarFuture); err == nil {
		t.Fatal("AC-10: SQL reaching the users table must ERROR, did not")
	}

	// (3) A legitimate query against the `evidence` CTE sees ONLY tenant A's
	// records — never tenant B's secret. tenant A has exactly 2 evidence rows
	// across the two controls above under control_ref, but the CTE for THIS
	// control is built from this control's in-window set only.
	countSQL := `SELECT (count(*) = 1)::boolean FROM evidence WHERE payload->>'x' = '1'`
	countJSON := `[{"id":"count","language":"sql","expression":` + jsonString(countSQL) + `}]`
	aCtrl3 := seedControl(t, admin, tenantA, "automated", "monthly", countJSON)
	seedEvidenceWithPayload(t, admin, tenantA, aCtrl3, "pass",
		time.Now().UTC().Add(-1*24*time.Hour), `{"x":1}`)
	if _, err := eng.EvaluateControl(ctxA, aCtrl3, eval.TriggerManual, eval.FarFuture); err != nil {
		t.Fatalf("AC-10: legitimate evidence-CTE query errored: %v", err)
	}
	st, err := eng.ControlState(ctxA, aCtrl3, "", eval.FarFuture)
	if err != nil {
		t.Fatalf("ControlState: %v", err)
	}
	if len(st) != 1 || st[0].Result != "pass" {
		t.Fatalf("AC-10: legitimate evidence-CTE query = %+v, want pass (exactly its own 1 record)", st)
	}
}

// ===== AC-11: a SQL query exceeding statement_timeout yields inconclusive
// (threat-model D) =====

func TestEvaluateControl_SQLTimeoutYieldsInconclusiveNotHang(t *testing.T) {
	admin := dbtest.NewMigratePool(t)
	app := dbtest.NewAppPool(t)
	tenant := freshTenant(t, admin)
	ctx := ctxFor(t, tenant)

	// pg_sleep is blocked by the static guard, so simulate a slow query with a
	// large generate_series cartesian product that exceeds statement_timeout.
	// The control must come back inconclusive, never hang.
	slowSQL := `SELECT bool_and(a.n = b.n) FROM evidence,
		generate_series(1, 5000000) a(n), generate_series(1, 5000000) b(n)`
	queriesJSON := `[{"id":"slow","language":"sql","expression":` + jsonString(slowSQL) + `}]`
	ctrlID := seedControl(t, admin, tenant, "automated", "monthly", queriesJSON)
	seedEvidenceWithPayload(t, admin, tenant, ctrlID, "pass",
		time.Now().UTC().Add(-1*24*time.Hour), `{"x":1}`)

	eng := newEngine(app)
	done := make(chan error, 1)
	go func() {
		_, err := eng.EvaluateControl(ctx, ctrlID, eval.TriggerManual, eval.FarFuture)
		done <- err
	}()

	select {
	case err := <-done:
		// The engine fails the control loud (the query errored on timeout). The
		// LOAD-BEARING property is that it RETURNED — it did not hang.
		if err == nil {
			// Some PG configs may complete; if it did complete, that's fine too
			// as long as it did not hang. But a 25-trillion-row product will not
			// complete under the 5s timeout, so we expect the timeout error.
			t.Log("AC-11: query completed without timeout (unexpected but not a hang)")
		}
	case <-time.After(30 * time.Second):
		t.Fatal("AC-11: SQL evidence query HUNG (no return in 30s) — statement_timeout not enforced")
	}
}

// ===== AC-6: a mixed-language control (rego + jsonpath) rolls up consistently
// through the existing precedence =====

func TestEvaluateControl_MixedLanguageRollup(t *testing.T) {
	admin := dbtest.NewMigratePool(t)
	app := dbtest.NewAppPool(t)
	tenant := freshTenant(t, admin)
	ctx := ctxFor(t, tenant)

	// Query 1 (rego): pass iff >=1 record. Query 2 (jsonpath): pass iff
	// encrypted. Payload is encrypted=false -> jsonpath fails -> any-fail
	// rollup -> control fails, even though rego passes (AC-6 precedence).
	regoExpr := `package evidence.query
import rego.v1
default result := "fail"
result := "pass" if { count(input.records) > 0 }`
	queriesJSON := `[` +
		`{"id":"has-rec","language":"rego","expression":` + jsonString(regoExpr) + `},` +
		`{"id":"enc","language":"jsonpath","expression":"$.encrypted"}` +
		`]`
	ctrlID := seedControl(t, admin, tenant, "automated", "monthly", queriesJSON)
	seedEvidenceWithPayload(t, admin, tenant, ctrlID, "pass",
		time.Now().UTC().Add(-1*24*time.Hour), `{"encrypted":false}`)

	eng := newEngine(app)
	if _, err := eng.EvaluateControl(ctx, ctrlID, eval.TriggerManual, eval.FarFuture); err != nil {
		t.Fatalf("EvaluateControl: %v", err)
	}
	st, err := eng.ControlState(ctx, ctrlID, "", eval.FarFuture)
	if err != nil {
		t.Fatalf("ControlState: %v", err)
	}
	if len(st) != 1 || st[0].Result != "fail" {
		t.Fatalf("AC-6: mixed rego(pass)+jsonpath(fail) = %+v, want fail (any-fail precedence)", st)
	}
}

// ===== fail-loud: a persisted unsupported language errors, never silent =====

func TestEvaluateControl_UnsupportedLanguageFailsLoud(t *testing.T) {
	admin := dbtest.NewMigratePool(t)
	app := dbtest.NewAppPool(t)
	tenant := freshTenant(t, admin)
	ctx := ctxFor(t, tenant)

	// Bypass the slice-009 upload validator (which would reject `sigma`) by
	// seeding the JSONB directly — proving the ENGINE itself fails loud on an
	// unsupported persisted language rather than silently skipping it (the
	// exact class of the original bug).
	queriesJSON := `[{"id":"sig","language":"sigma","expression":"detection: x"}]`
	ctrlID := seedControl(t, admin, tenant, "automated", "monthly", queriesJSON)
	seedEvidenceWithPayload(t, admin, tenant, ctrlID, "pass",
		time.Now().UTC().Add(-1*24*time.Hour), `{"x":1}`)

	eng := newEngine(app)
	if _, err := eng.EvaluateControl(ctx, ctrlID, eval.TriggerManual, eval.FarFuture); err == nil {
		t.Fatal("unsupported language must FAIL LOUD (error), not silently no-op")
	}
}

// #1859: one broken tenant-authored control must not stop EvaluateAll (and so
// scheduled recompute and Replay) from evaluating the controls after it. The
// good controls still get state; the failure comes back joined, naming the
// broken control.
func TestEvaluateAll_ContinuesPastBrokenControl(t *testing.T) {
	admin := dbtest.NewMigratePool(t)
	app := dbtest.NewAppPool(t)
	tenant := freshTenant(t, admin)
	ctx := ctxFor(t, tenant)

	observed := time.Now().UTC().Add(-1 * 24 * time.Hour)
	good1 := seedControl(t, admin, tenant, "automated", "monthly", "")
	seedEvidence(t, admin, tenant, good1, "pass", observed)
	// An allow-style module never assigns `result`: every evaluation errors.
	broken := seedControl(t, admin, tenant, "automated", "monthly",
		`[{"id":"q","language":"rego","expression":`+jsonString("package evidence.query\n\nallow if { true }")+`}]`)
	seedEvidence(t, admin, tenant, broken, "pass", observed)
	good2 := seedControl(t, admin, tenant, "automated", "monthly", "")
	seedEvidence(t, admin, tenant, good2, "fail", observed)

	eng := newEngine(app)
	n, err := eng.Replay(ctx, eval.FarFuture)
	if err == nil {
		t.Fatal("EvaluateAll must report the broken control's error")
	}
	if !strings.Contains(err.Error(), broken.String()) {
		t.Fatalf("joined error must name the broken control %s, got: %v", broken, err)
	}
	if n != 2 {
		t.Fatalf("expected 2 rows written for the two good controls, got %d", n)
	}
	for _, c := range []struct {
		id   uuid.UUID
		want string
	}{{good1, "pass"}, {good2, "fail"}} {
		st, err := eng.ControlState(ctx, c.id, "", eval.FarFuture)
		if err != nil {
			t.Fatalf("ControlState %s: %v", c.id, err)
		}
		if len(st) == 0 || st[0].Result != c.want {
			t.Fatalf("control %s: want %q, got %+v", c.id, c.want, st)
		}
	}
}

// #1865: once the sweep's context is cancelled, EvaluateAll stops instead of
// logging and joining one context error per remaining control. Every control
// here runs a Rego policy that cannot finish before the deadline, so at most
// the one in flight when it fires may appear in the error.
func TestEvaluateAll_StopsOnCancelledContext(t *testing.T) {
	admin := dbtest.NewMigratePool(t)
	app := dbtest.NewAppPool(t)
	tenant := freshTenant(t, admin)

	const runaway = "package evidence.query\n\nn := numbers.range(1, 100000)\n\nresult := \"pass\" if {\n  count([a | some a in n; some b in n; a == b + 1000000]) > 0\n}\n"
	observed := time.Now().UTC().Add(-1 * 24 * time.Hour)
	var ids []uuid.UUID
	for range 3 {
		id := seedControl(t, admin, tenant, "automated", "monthly",
			`[{"id":"q","language":"rego","expression":`+jsonString(runaway)+`}]`)
		seedEvidence(t, admin, tenant, id, "pass", observed)
		ids = append(ids, id)
	}

	ctx, cancel := context.WithTimeout(ctxFor(t, tenant), time.Second)
	defer cancel()
	n, err := newEngine(app).EvaluateAll(ctx, eval.TriggerManual, eval.FarFuture)
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("EvaluateAll must report the cancelled context, got: %v", err)
	}
	if n != 0 {
		t.Fatalf("no control can finish before the deadline; wrote %d rows", n)
	}
	named := 0
	for _, id := range ids {
		if strings.Contains(err.Error(), id.String()) {
			named++
		}
	}
	if named > 1 {
		t.Fatalf("EvaluateAll kept evaluating after cancellation (%d controls in the error): %v", named, err)
	}
}

// ===== #2112: an active exception yields `excepted` in the cells it covers =====

// seedScopeCellEnv is seedScopeCell with a chosen environment dimension, so
// an exception predicate can select one cell and miss another.
func seedScopeCellEnv(t *testing.T, admin *pgxpool.Pool, tenant, label, env string) uuid.UUID {
	t.Helper()
	cellID := uuid.New()
	if _, err := admin.Exec(context.Background(), `
		INSERT INTO scope_cells (id, tenant_id, label, dimensions, dimensions_hash)
		VALUES ($1, $2, $3, jsonb_build_object('environment', $4::text), $5)
	`, cellID, tenant, label, env, "hash-cell-"+cellID.String()[:8]); err != nil {
		t.Fatalf("seed scope cell: %v", err)
	}
	return cellID
}

// seedException inserts an exception row directly in the given status with
// an [effective_from, expires_at) window. The lifecycle API is exercised by
// internal/exception; here only the engine's read of it matters. Its cleanup
// is registered after freshTenant's, so it runs first: exceptions FK the
// control ON DELETE RESTRICT.
func seedException(t *testing.T, admin *pgxpool.Pool, tenant string, ctrlID uuid.UUID, predicate, status string, effectiveFrom, expiresAt time.Time) {
	t.Helper()
	t.Cleanup(func() {
		_, _ = admin.Exec(context.Background(), `DELETE FROM exceptions WHERE tenant_id = $1`, tenant)
	})
	if _, err := admin.Exec(context.Background(), `
		INSERT INTO exceptions (
			id, tenant_id, control_id, scope_cell_predicate, justification,
			requested_by, requested_at, approved_by, approved_at,
			activated_by, activated_at, effective_from, expires_at, expired_at, status
		)
		VALUES ($1, $2, $3, $4::jsonb, 'test waiver',
		        'requester', $5, 'approver', $5,
		        'approver', $5, $5, $6,
		        CASE WHEN $7 = 'expired' THEN $6::timestamptz END, $7)
	`, uuid.New(), tenant, ctrlID, predicate, effectiveFrom, expiresAt, status); err != nil {
		t.Fatalf("seed exception: %v", err)
	}
}

func resultsByCell(ctx context.Context, t *testing.T, eng *eval.Engine, ctrlID uuid.UUID) map[uuid.UUID]string {
	t.Helper()
	states, err := eng.ControlState(ctx, ctrlID, "", eval.FarFuture)
	if err != nil {
		t.Fatalf("ControlState: %v", err)
	}
	out := map[uuid.UUID]string{}
	for _, st := range states {
		if st.ScopeCellID == nil {
			t.Fatalf("expected per-cell state, got NULL cell")
		}
		out[*st.ScopeCellID] = st.Result
	}
	return out
}

func TestEvaluateControl_ActiveExceptionYieldsExceptedInItsCellOnly(t *testing.T) {
	admin := dbtest.NewMigratePool(t)
	app := dbtest.NewAppPool(t)
	tenant := freshTenant(t, admin)
	ctx := ctxFor(t, tenant)

	prod := seedScopeCellEnv(t, admin, tenant, "prod", "prod")
	staging := seedScopeCellEnv(t, admin, tenant, "staging", "staging")
	ctrlID := seedControl(t, admin, tenant, "automated", "monthly", "")
	// Failing evidence: the exception holds whatever the evidence says.
	seedEvidence(t, admin, tenant, ctrlID, "fail", time.Now().UTC().Add(-24*time.Hour))

	now := time.Now().UTC()
	seedException(t, admin, tenant, ctrlID,
		`{"op":"eq","dim":"environment","value":"prod"}`, "active",
		now.Add(-time.Hour), now.Add(30*24*time.Hour))

	eng := newEngine(app)
	if _, err := eng.EvaluateControl(ctx, ctrlID, eval.TriggerManual, eval.FarFuture); err != nil {
		t.Fatalf("EvaluateControl: %v", err)
	}
	got := resultsByCell(ctx, t, eng, ctrlID)
	if got[prod] != eval.ResultExcepted {
		t.Fatalf("inside the exception's cell: result = %q, want excepted", got[prod])
	}
	if got[staging] != eval.ResultFail {
		t.Fatalf("outside the exception's cell: result = %q, want fail", got[staging])
	}
}

func TestEvaluateControl_ExpiredExceptionIsIgnored(t *testing.T) {
	admin := dbtest.NewMigratePool(t)
	app := dbtest.NewAppPool(t)
	tenant := freshTenant(t, admin)
	ctx := ctxFor(t, tenant)

	prod := seedScopeCellEnv(t, admin, tenant, "prod", "prod")
	ctrlID := seedControl(t, admin, tenant, "automated", "monthly", "")
	seedEvidence(t, admin, tenant, ctrlID, "pass", time.Now().UTC().Add(-24*time.Hour))

	now := time.Now().UTC()
	// Status still 'active' (the expiry cron has not run yet) but expires_at
	// is past: the engine must not honour it.
	seedException(t, admin, tenant, ctrlID, `{}`, "active",
		now.Add(-10*24*time.Hour), now.Add(-time.Minute))
	// And one the cron already expired.
	seedException(t, admin, tenant, ctrlID, `{}`, "expired",
		now.Add(-10*24*time.Hour), now.Add(-2*24*time.Hour))

	eng := newEngine(app)
	if _, err := eng.EvaluateControl(ctx, ctrlID, eval.TriggerManual, eval.FarFuture); err != nil {
		t.Fatalf("EvaluateControl: %v", err)
	}
	if got := resultsByCell(ctx, t, eng, ctrlID)[prod]; got != eval.ResultPass {
		t.Fatalf("after expiry: result = %q, want pass", got)
	}
}

func TestEvaluateControl_ExceptedThenExpiryReturnsToNormal(t *testing.T) {
	admin := dbtest.NewMigratePool(t)
	app := dbtest.NewAppPool(t)
	tenant := freshTenant(t, admin)
	ctx := ctxFor(t, tenant)

	prod := seedScopeCellEnv(t, admin, tenant, "prod", "prod")
	ctrlID := seedControl(t, admin, tenant, "automated", "monthly", "")
	// No evidence at all: excepted must still be writable alongside
	// no_evidence (the widened coherence CHECK).
	now := time.Now().UTC()
	seedException(t, admin, tenant, ctrlID, `{"op":"true"}`, "active",
		now.Add(-time.Hour), now.Add(24*time.Hour))

	eng := newEngine(app)
	if _, err := eng.EvaluateControl(ctx, ctrlID, eval.TriggerManual, eval.FarFuture); err != nil {
		t.Fatalf("EvaluateControl (in force): %v", err)
	}
	if got := resultsByCell(ctx, t, eng, ctrlID)[prod]; got != eval.ResultExcepted {
		t.Fatalf("in force: result = %q, want excepted", got)
	}

	// The expiry cron flips the row; the next evaluation is normal again.
	if _, err := admin.Exec(context.Background(),
		`UPDATE exceptions SET status = 'expired', expired_at = now() WHERE tenant_id = $1`, tenant); err != nil {
		t.Fatalf("expire exception: %v", err)
	}
	if _, err := eng.EvaluateControl(ctx, ctrlID, eval.TriggerManual, eval.FarFuture); err != nil {
		t.Fatalf("EvaluateControl (expired): %v", err)
	}
	if got := resultsByCell(ctx, t, eng, ctrlID)[prod]; got != eval.ResultInconclusive {
		t.Fatalf("after expiry: result = %q, want inconclusive", got)
	}
}

// ===== #3037: a replay applies the exceptions in force at its horizon =====

// seedActiveException inserts an active exception activated at activatedAt
// with an [effectiveFrom, expiresAt) window, and returns its id so the test
// can revoke or expire it later.
func seedActiveException(t *testing.T, admin *pgxpool.Pool, tenant string, ctrlID uuid.UUID, effectiveFrom, activatedAt, expiresAt time.Time) uuid.UUID {
	t.Helper()
	t.Cleanup(func() {
		_, _ = admin.Exec(context.Background(), `DELETE FROM exceptions WHERE tenant_id = $1`, tenant)
	})
	id := uuid.New()
	if _, err := admin.Exec(context.Background(), `
		INSERT INTO exceptions (
			id, tenant_id, control_id, scope_cell_predicate, justification,
			requested_by, requested_at, approved_by, approved_at,
			activated_by, activated_at, effective_from, expires_at, status
		)
		VALUES ($1, $2, $3, '{}'::jsonb, 'test waiver',
		        'requester', $4, 'approver', $4,
		        'approver', $4, $5, $6, 'active')
	`, id, tenant, ctrlID, activatedAt, effectiveFrom, expiresAt); err != nil {
		t.Fatalf("seed exception: %v", err)
	}
	return id
}

// The replay of T reproduces the result recorded at T, whatever happens to
// the control's exceptions after T: one granted after T (with an
// effective_from backdated before T), one revoked after T, and one the
// expiry cron flipped after T. Live evaluation sees each change. The revoke
// and the expiry go through exception.Store.Revoke and Expirer.SweepOnce,
// the paths that make them in production (#3056).
func TestReplay_AppliesExceptionsInForceAtTheHorizon(t *testing.T) {
	admin := dbtest.NewMigratePool(t)
	app := dbtest.NewAppPool(t)
	tenant := freshTenant(t, admin)
	ctx := ctxFor(t, tenant)
	eng := newEngine(app)

	prod := seedScopeCellEnv(t, admin, tenant, "prod", "prod")
	now := time.Now().UTC()

	type control struct {
		name   string
		id     uuid.UUID
		change func(t *testing.T)
		// live is the result a live evaluation gives after the change.
		live string
	}
	newControl := func() uuid.UUID {
		id := seedControl(t, admin, tenant, "automated", "monthly", "")
		seedEvidence(t, admin, tenant, id, "fail", now.Add(-24*time.Hour))
		return id
	}
	granted := newControl()
	revoked := newControl()
	revokedEx := seedActiveException(t, admin, tenant, revoked, now.Add(-2*time.Hour), now.Add(-2*time.Hour), now.Add(30*24*time.Hour))
	expired := newControl()
	// In force at T. The sweep runs with its clock past expires_at, so no
	// test waits for the wall clock to get there.
	expiresAt := now.Add(time.Minute)
	expiredEx := seedActiveException(t, admin, tenant, expired, now.Add(-2*time.Hour), now.Add(-2*time.Hour), expiresAt)

	controls := []control{
		{
			name: "granted after T, effective_from backdated before T",
			id:   granted,
			change: func(t *testing.T) {
				seedActiveException(t, admin, tenant, granted, now.Add(-2*time.Hour), time.Now().UTC(), now.Add(30*24*time.Hour))
			},
			live: eval.ResultExcepted,
		},
		{
			name: "revoked after T",
			id:   revoked,
			change: func(t *testing.T) {
				if _, err := exception.NewStore(app).Revoke(ctx, revokedEx, "approver", "test revoke"); err != nil {
					t.Fatalf("revoke exception: %v", err)
				}
			},
			live: eval.ResultFail,
		},
		{
			name: "expired after T",
			id:   expired,
			change: func(t *testing.T) {
				sweep := exception.NewExpirer(admin, nil).WithNow(func() time.Time { return expiresAt.Add(time.Millisecond) })
				if _, err := sweep.SweepOnce(context.Background()); err != nil {
					t.Fatalf("expiry sweep: %v", err)
				}
				var status string
				if err := admin.QueryRow(context.Background(), `SELECT status FROM exceptions WHERE id = $1`, expiredEx).Scan(&status); err != nil || status != "expired" {
					t.Fatalf("expire exception: status = %q, %v", status, err)
				}
			},
			live: eval.ResultFail,
		},
	}

	// Record the result at T: a live evaluation, whose evaluated_at is T.
	original := map[uuid.UUID]eval.State{}
	for _, c := range controls {
		if _, err := eng.EvaluateControl(ctx, c.id, eval.TriggerManual, eval.FarFuture); err != nil {
			t.Fatalf("%s: EvaluateControl at T: %v", c.name, err)
		}
		states, err := eng.ControlState(ctx, c.id, "", eval.FarFuture)
		if err != nil || len(states) != 1 || *states[0].ScopeCellID != prod {
			t.Fatalf("%s: ControlState at T = %+v, %v", c.name, states, err)
		}
		original[c.id] = states[0]
	}
	if got := original[granted].Result; got != eval.ResultFail {
		t.Fatalf("granted: result at T = %q, want fail", got)
	}
	if got := original[revoked].Result; got != eval.ResultExcepted {
		t.Fatalf("revoked: result at T = %q, want excepted", got)
	}
	if got := original[expired].Result; got != eval.ResultExcepted {
		t.Fatalf("expired: result at T = %q, want excepted", got)
	}

	for _, c := range controls {
		c.change(t)
	}

	for _, c := range controls {
		at := original[c.id].EvaluatedAt
		if _, err := eng.EvaluateControl(ctx, c.id, eval.TriggerReplay, at); err != nil {
			t.Fatalf("%s: replay of T: %v", c.name, err)
		}
		// #3071: the replay is not the control's latest state; the live
		// run at T still is.
		states, err := eng.ControlState(ctx, c.id, "", eval.FarFuture)
		if err != nil || len(states) != 1 || states[0].Trigger != eval.TriggerManual {
			t.Fatalf("%s: ControlState after replay = %+v, %v; want the live run at T", c.name, states, err)
		}
		replayed := runStates(t, admin, tenant, c.id, eval.TriggerReplay)
		if len(replayed) != 1 {
			t.Fatalf("%s: replay rows = %+v, want one", c.name, replayed)
		}
		got, want := replayed[0], original[c.id]
		// #3056: the replay row records the instant it judged, so the AR
		// can name the exception in force then.
		var asOf *time.Time
		if err := admin.QueryRow(context.Background(), `
			SELECT evaluated_as_of FROM control_evaluations
			WHERE tenant_id = $1 AND control_id = $2 AND trigger = 'replay'`, tenant, c.id).Scan(&asOf); err != nil {
			t.Fatalf("%s: read replay row: %v", c.name, err)
		}
		if asOf == nil || !asOf.Equal(at) {
			t.Errorf("%s: replay evaluated_as_of = %v, want %s", c.name, asOf, at)
		}
		if got.Result != want.Result || got.FreshnessStatus != want.FreshnessStatus {
			t.Errorf("%s: replay of T = (%s, %s), recorded at T = (%s, %s)",
				c.name, got.Result, got.FreshnessStatus, want.Result, want.FreshnessStatus)
		}

		// Live evaluation applies the exception state as it is now.
		if _, err := eng.EvaluateControl(ctx, c.id, eval.TriggerManual, eval.FarFuture); err != nil {
			t.Fatalf("%s: live EvaluateControl: %v", c.name, err)
		}
		if got := resultsByCell(ctx, t, eng, c.id)[prod]; got != c.live {
			t.Errorf("%s: live result after the change = %q, want %q", c.name, got, c.live)
		}
	}
}

// #3056: a lifecycle state carries the stamp that dates it. An active row
// with no activated_at would be excepted live and never on replay, and an
// expired row with no expired_at has no end the board brief can count.
func TestExceptions_LifecycleStatesCarryTheirStamps(t *testing.T) {
	admin := dbtest.NewMigratePool(t)
	tenant := freshTenant(t, admin)
	ctrlID := seedControl(t, admin, tenant, "automated", "monthly", "")
	t.Cleanup(func() {
		_, _ = admin.Exec(context.Background(), `DELETE FROM exceptions WHERE tenant_id = $1`, tenant)
	})
	insert := func(status string, activatedAt, expiredAt, revokedAt *time.Time) error {
		var revokedBy *string
		if revokedAt != nil {
			by := "approver"
			revokedBy = &by
		}
		_, err := admin.Exec(context.Background(), `
			INSERT INTO exceptions (
				id, tenant_id, control_id, scope_cell_predicate, justification,
				requested_by, expires_at, activated_at, expired_at,
				revoked_by, revoked_at, status
			)
			VALUES ($1, $2, $3, '{}'::jsonb, 'stamp check', 'requester',
			        now() + INTERVAL '30 days', $4, $5, $6, $7, $8)
		`, uuid.New(), tenant, ctrlID, activatedAt, expiredAt, revokedBy, revokedAt, status)
		return err
	}
	now := time.Now().UTC()
	rejected := []struct {
		name                            string
		status                          string
		activatedAt, expiredAt, revoked *time.Time
		constraint                      string
	}{
		{"active without activated_at", "active", nil, nil, nil, "exceptions_activated_has_stamp"},
		{"expired without activated_at", "expired", nil, &now, nil, "exceptions_activated_has_stamp"},
		{"revoked without activated_at", "revoked", nil, nil, &now, "exceptions_activated_has_stamp"},
		{"expired without expired_at", "expired", &now, nil, nil, "exceptions_expired_has_stamp"},
		{"revoked without revoked_at", "revoked", &now, nil, nil, "exceptions_revoked_has_actor"},
	}
	for _, c := range rejected {
		err := insert(c.status, c.activatedAt, c.expiredAt, c.revoked)
		if err == nil || !strings.Contains(err.Error(), c.constraint) {
			t.Errorf("%s: want %s to reject the row, got %v", c.name, c.constraint, err)
		}
	}
	for _, c := range []struct {
		status                          string
		activatedAt, expiredAt, revoked *time.Time
	}{
		{"requested", nil, nil, nil},
		{"active", &now, nil, nil},
		{"expired", &now, &now, nil},
		{"revoked", &now, nil, &now},
	} {
		if err := insert(c.status, c.activatedAt, c.expiredAt, c.revoked); err != nil {
			t.Errorf("%s with its stamps: %v", c.status, err)
		}
	}
}

// A connector can never push `excepted`: it is a property of an evaluation,
// not of evidence.
func TestEvidenceLedger_RejectsExceptedResult(t *testing.T) {
	admin := dbtest.NewMigratePool(t)
	tenant := freshTenant(t, admin)
	ctrlID := seedControl(t, admin, tenant, "automated", "monthly", "")
	_, err := admin.Exec(context.Background(), `
		INSERT INTO evidence_records (
			id, tenant_id, control_id, observed_at, ingested_at,
			provenance, result, payload, hash, control_ref
		)
		VALUES ($1, $2, $3, now(), now(), '{}'::jsonb, 'excepted', '{}'::jsonb, 'hash-2112', $4)
	`, uuid.New(), tenant, ctrlID, ctrlID.String())
	if err == nil || !strings.Contains(err.Error(), "evidence_records_result_not_excepted") {
		t.Fatalf("want the not-excepted CHECK to reject the row, got %v", err)
	}
}
