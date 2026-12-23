//go:build integration

// #3227: Explain is served on a GET, so it is bounded: whatever a control's
// queries do, the caller gets an answer and the connection comes back.

package eval_test

import (
	"bytes"
	"context"
	"encoding/json"
	"log/slog"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/mgoodric/security-atlas/internal/db/dbx"
	"github.com/mgoodric/security-atlas/internal/dbtest"
	"github.com/mgoodric/security-atlas/internal/eval"
	"github.com/mgoodric/security-atlas/internal/tenancy"
)

func regoControl(t *testing.T, admin *pgxpool.Pool, tenant, module string) uuid.UUID {
	t.Helper()
	queries, err := json.Marshal([]map[string]string{{"id": "q", "language": "rego", "expression": module}})
	if err != nil {
		t.Fatal(err)
	}
	id := seedControl(t, admin, tenant, "automated", "monthly", string(queries))
	seedEvidenceWithPayload(t, admin, tenant, id, "pass", time.Now().UTC().Add(-time.Hour), `{}`)
	return id
}

func connectionsReleased(t *testing.T, pool *pgxpool.Pool) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for pool.Stat().AcquiredConns() != 0 {
		if time.Now().After(deadline) {
			t.Fatalf("%d connections still acquired", pool.Stat().AcquiredConns())
		}
		time.Sleep(10 * time.Millisecond)
	}
}

func TestExplain_Deadlines(t *testing.T) {
	admin := dbtest.NewMigratePool(t)
	app := dbtest.NewAppPool(t)
	tenant := freshTenant(t, admin)
	ctx := ctxFor(t, tenant)
	runaway := regoControl(t, admin, tenant, eval.RunawayRegoForTest)

	var logged bytes.Buffer
	previous := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(&logged, nil)))
	t.Cleanup(func() { slog.SetDefault(previous) })

	check := func(name string, x eval.Explanation, err error) {
		t.Helper()
		if err != nil || !x.Unevaluable || x.Result != "" || len(x.Queries) != 1 || x.Queries[0].Result != eval.QueryResultError {
			t.Fatalf("%s: %+v, %v; want an unevaluable explanation", name, x, err)
		}
		connectionsReleased(t, app)
	}

	x, err := newEngine(app).Explain(ctx, runaway, time.Time{})
	check("per-query limit", x, err)
	if !strings.Contains(logged.String(), runaway.String()) || !strings.Contains(logged.String(), "timed out after") {
		t.Errorf("the dropped query error is not logged: %q", logged.String())
	}

	short := newEngine(app)
	eval.SetExplainBudgetForTest(short, time.Second)
	started := time.Now()
	x, err = short.Explain(ctx, runaway, time.Time{})
	check("overall budget", x, err)
	if took := time.Since(started); took > 4*time.Second {
		t.Errorf("overall budget of 1s took %s", took)
	}

	// A budget spent before any query runs is still an answer.
	eval.SetExplainBudgetForTest(short, time.Nanosecond)
	x, err = short.Explain(ctx, runaway, time.Time{})
	if err != nil || !x.Unevaluable {
		t.Fatalf("expired before loading: %+v, %v", x, err)
	}
	connectionsReleased(t, app)

	// A caller who has gone away is an error, not an answer.
	gone, cancel := context.WithCancel(ctx)
	cancel()
	if _, err := newEngine(app).Explain(gone, runaway, time.Time{}); err == nil {
		t.Errorf("cancelled caller: no error")
	}
	connectionsReleased(t, app)
}

func TestEvaluate_SlowButValidRegoStillEvaluates(t *testing.T) {
	admin := dbtest.NewMigratePool(t)
	app := dbtest.NewAppPool(t)
	tenant := freshTenant(t, admin)
	ctx := ctxFor(t, tenant)
	ctrl := regoControl(t, admin, tenant, eval.SlowRegoForTest)

	eng := newEngine(app)
	// Manual is what POST /evaluate runs; EvaluateAll is the scheduled sweep.
	if _, err := eng.EvaluateControl(ctx, ctrl, eval.TriggerManual, eval.FarFuture); err != nil {
		t.Fatalf("manual: %v", err)
	}
	if _, err := eng.EvaluateAll(ctx, eval.TriggerScheduled, eval.FarFuture); err != nil {
		t.Fatalf("scheduled: %v", err)
	}
	var passes int
	if err := admin.QueryRow(context.Background(),
		`SELECT count(*) FROM control_evaluations WHERE tenant_id = $1 AND control_id = $2 AND result = 'pass'`,
		tenant, ctrl).Scan(&passes); err != nil || passes != 2 {
		t.Fatalf("passing evaluations = %d, %v; want 2", passes, err)
	}
}

// Only the window's payloads are read; older rows still say there was
// evidence, and when.
func TestListEvidenceForControlAsOf_PayloadSince(t *testing.T) {
	admin := dbtest.NewMigratePool(t)
	app := dbtest.NewAppPool(t)
	tenant := freshTenant(t, admin)
	ctx := ctxFor(t, tenant)
	ctrl := seedControl(t, admin, tenant, "automated", "monthly", "[]")
	now := time.Now().UTC()
	seedEvidenceWithPayload(t, admin, tenant, ctrl, "pass", now.Add(-time.Hour), `{"n":1}`)
	seedEvidenceWithPayload(t, admin, tenant, ctrl, "pass", now.AddDate(-1, 0, 0), `{"n":2}`)

	tx, err := app.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback(context.Background()) }()
	if err := tenancy.ApplyTenant(ctx, tx); err != nil {
		t.Fatal(err)
	}
	list := func(since pgtype.Timestamptz) []dbx.ListEvidenceForControlAsOfRow {
		rows, err := dbx.New(tx).ListEvidenceForControlAsOf(ctx, dbx.ListEvidenceForControlAsOfParams{
			TenantID: pgtype.UUID{Bytes: uuid.MustParse(tenant), Valid: true}, ControlID: pgtype.UUID{Bytes: ctrl, Valid: true},
			ControlRef: ctrl.String(), ObservedAt: pgtype.Timestamptz{Time: eval.FarFuture, Valid: true}, PayloadSince: since,
		})
		if err != nil {
			t.Fatal(err)
		}
		return rows
	}
	rows := list(pgtype.Timestamptz{Time: now.AddDate(0, 0, -30), Valid: true})
	if len(rows) != 2 || len(rows[0].Payload) == 0 || len(rows[1].Payload) != 0 {
		t.Fatalf("windowed rows = %+v; want both rows, the old one without its payload", rows)
	}
	if rows := list(pgtype.Timestamptz{}); len(rows) != 2 || len(rows[1].Payload) == 0 {
		t.Fatalf("unbounded rows lost a payload: %+v", rows)
	}
}
