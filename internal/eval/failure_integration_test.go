//go:build integration

// #3263: a live evaluation that fails or times out is recorded next to the
// control's last good state, and the next success clears it. Real Postgres.
package eval_test

import (
	"context"
	"encoding/json"
	"errors"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/mgoodric/security-atlas/internal/control"
	"github.com/mgoodric/security-atlas/internal/db/advisorylock"
	"github.com/mgoodric/security-atlas/internal/dbtest"
	"github.com/mgoodric/security-atlas/internal/eval"
)

const failurePassRego = "package evidence.query\n\nresult := \"pass\"\n"

func queryJSON(language, expression string) string {
	b, _ := json.Marshal([]map[string]string{{"id": "q", "language": language, "expression": expression}})
	return string(b)
}

func setQueries(t *testing.T, admin *pgxpool.Pool, ctrl uuid.UUID, queries string) {
	t.Helper()
	if _, err := admin.Exec(context.Background(),
		`UPDATE controls SET evidence_queries = $2::jsonb WHERE id = $1`, ctrl, queries); err != nil {
		t.Fatalf("set queries: %v", err)
	}
}

// failureOf returns the control's recorded failure.
func failureOf(ctx context.Context, t *testing.T, eng *eval.Engine, ctrl uuid.UUID) *eval.Failure {
	t.Helper()
	f, err := eng.EvaluationFailure(ctx, ctrl)
	if err != nil {
		t.Fatalf("EvaluationFailure: %v", err)
	}
	return f
}

func stateOf(ctx context.Context, t *testing.T, eng *eval.Engine, ctrl uuid.UUID) []eval.State {
	t.Helper()
	states, err := eng.ControlState(ctx, ctrl, "", eval.FarFuture)
	if err != nil {
		t.Fatalf("ControlState: %v", err)
	}
	return states
}

func TestEvaluationFailure_TimeoutKeepsLastGoodStateAndSuccessClears(t *testing.T) {
	// Passes the static guard (no qualified names) and runs past the limit.
	slowSQL := `SELECT bool_and(n + m > 0) FROM evidence,
		generate_series(1, 100000) a(n), generate_series(1, 100000) b(m)`
	for language, runaway := range map[string]string{"rego": eval.RunawayRegoForTest, "sql": slowSQL} {
		t.Run(language, func(t *testing.T) {
			admin := dbtest.NewMigratePool(t)
			app := dbtest.NewAppPool(t)
			tenant := freshTenant(t, admin)
			ctx := ctxFor(t, tenant)
			eng := newEngine(app)
			ctrl := seedControl(t, admin, tenant, "automated", "monthly", queryJSON("rego", failurePassRego))
			seedEvidence(t, admin, tenant, ctrl, "pass", time.Now().UTC().Add(-time.Hour))
			if _, err := eng.EvaluateControl(ctx, ctrl, eval.TriggerManual, eval.FarFuture); err != nil {
				t.Fatalf("first evaluation: %v", err)
			}
			if f := failureOf(ctx, t, eng, ctrl); f != nil {
				t.Fatalf("failure after a success: %+v", f)
			}

			setQueries(t, admin, ctrl, queryJSON(language, runaway))
			_, err := eng.EvaluateControl(ctx, ctrl, eval.TriggerScheduled, eval.FarFuture)
			if !errors.Is(err, eval.ErrTimeout) || errors.Is(err, eval.ErrUnevaluable) {
				t.Fatalf("err = %v; want a timeout", err)
			}
			first := failureOf(ctx, t, eng, ctrl)
			if first == nil || first.Reason != eval.FailureTimeout || first.Message == "" || time.Since(first.FailedAt) > time.Minute {
				t.Fatalf("recorded failure = %+v", first)
			}
			if states := stateOf(ctx, t, eng, ctrl); len(states) != 1 || states[0].Result != eval.ResultPass {
				t.Fatalf("states = %+v; want the last good pass", states)
			}
			if n := countEvaluations(t, admin, tenant); n != 1 {
				t.Fatalf("control_evaluations rows = %d; a failure must add none", n)
			}

			// A second failure keeps the start of the run of failures.
			setQueries(t, admin, ctrl, queryJSON("rego", "not rego"))
			if _, err := eng.EvaluateControl(ctx, ctrl, eval.TriggerIngest, eval.FarFuture); !errors.Is(err, eval.ErrUnevaluable) {
				t.Fatalf("err = %v; want unevaluable", err)
			}
			second := failureOf(ctx, t, eng, ctrl)
			if second == nil || second.Reason != eval.FailureUnevaluable || !second.Since.Equal(first.Since) || !second.FailedAt.After(first.FailedAt) {
				t.Fatalf("second failure = %+v after %+v", second, first)
			}

			setQueries(t, admin, ctrl, queryJSON("rego", failurePassRego))
			if _, err := eng.EvaluateControl(ctx, ctrl, eval.TriggerScheduled, eval.FarFuture); err != nil {
				t.Fatalf("recovery: %v", err)
			}
			if f := failureOf(ctx, t, eng, ctrl); f != nil {
				t.Fatalf("failure survived a success: %+v", f)
			}
		})
	}
}

func TestEvaluationFailure_WhatIsNotRecorded(t *testing.T) {
	admin := dbtest.NewMigratePool(t)
	app := dbtest.NewAppPool(t)
	tenant := freshTenant(t, admin)
	ctx := ctxFor(t, tenant)
	eng := newEngine(app)
	ctrl := seedControl(t, admin, tenant, "automated", "monthly", queryJSON("rego", "not rego"))

	// A replay of a past instant says nothing about the control now.
	if _, err := eng.EvaluateControl(ctx, ctrl, eval.TriggerReplay, time.Now().UTC().Add(-time.Hour)); err == nil {
		t.Fatal("replay: no error")
	}
	gone, cancel := context.WithCancel(ctx)
	cancel()
	if _, err := eng.EvaluateControl(gone, ctrl, eval.TriggerManual, eval.FarFuture); err == nil {
		t.Fatal("cancelled caller: no error")
	}
	if f := failureOf(ctx, t, eng, ctrl); f != nil {
		t.Fatalf("recorded %+v", f)
	}

	// A control that never evaluated has a failure and no state.
	if _, err := eng.EvaluateControl(ctx, ctrl, eval.TriggerManual, eval.FarFuture); err == nil {
		t.Fatal("live: no error")
	}
	if f := failureOf(ctx, t, eng, ctrl); f == nil || len(stateOf(ctx, t, eng, ctrl)) != 0 {
		t.Fatalf("failure = %+v; want one, beside no state", f)
	}

	// Another tenant sees nothing.
	other := ctxFor(t, freshTenant(t, admin))
	if f := failureOf(other, t, eng, ctrl); f != nil {
		t.Fatalf("other tenant read %+v", f)
	}
}

// A stored 'fresh' must not outlive the evidence when no evaluation has
// succeeded since: the state read and the controls list, its filter included,
// say stale, with or without a recorded failure.
func TestEvaluationFailure_ExpiredEvidenceIsNotFresh(t *testing.T) {
	admin := dbtest.NewMigratePool(t)
	app := dbtest.NewAppPool(t)
	tenant := freshTenant(t, admin)
	ctx := ctxFor(t, tenant)
	eng := newEngine(app)
	ctrl := seedControl(t, admin, tenant, "automated", "monthly", queryJSON("rego", failurePassRego))
	seedEvidence(t, admin, tenant, ctrl, "pass", time.Now().UTC().Add(-time.Hour))
	if _, err := eng.EvaluateControl(ctx, ctrl, eval.TriggerManual, eval.FarFuture); err != nil {
		t.Fatalf("evaluate: %v", err)
	}
	// Time passes with no further evaluation: what that run saw is now older
	// than the 90-day window.
	if _, err := admin.Exec(context.Background(),
		`UPDATE control_evaluations SET last_observed_at = now() - interval '91 days' WHERE control_id = $1`, ctrl); err != nil {
		t.Fatal(err)
	}
	list := func(freshness string) int64 {
		t.Helper()
		_, total, err := control.NewStore(app).ListWithState(ctx, 10, 0, control.ListFilter{Freshness: freshness})
		if err != nil {
			t.Fatalf("list: %v", err)
		}
		return total
	}
	if got := stateOf(ctx, t, eng, ctrl)[0].FreshnessStatus; got != eval.FreshnessStale || list("stale") != 1 {
		t.Fatalf("before any failure: freshness %q, %d stale", got, list("stale"))
	}

	setQueries(t, admin, ctrl, queryJSON("rego", "not rego"))
	if _, err := eng.EvaluateControl(ctx, ctrl, eval.TriggerScheduled, eval.FarFuture); err == nil {
		t.Fatal("no error")
	}
	if got := stateOf(ctx, t, eng, ctrl)[0].FreshnessStatus; got != eval.FreshnessStale {
		t.Errorf("state freshness = %q; want stale", got)
	}
	rows, total, err := control.NewStore(app).ListWithState(ctx, 10, 0, control.ListFilter{Freshness: "stale"})
	if err != nil {
		t.Fatal(err)
	}
	if total != 1 || len(rows) != 1 || rows[0].StateFreshnessStatus == nil || *rows[0].StateFreshnessStatus != "stale" ||
		rows[0].FailureReason == nil || *rows[0].FailureReason != eval.FailureUnevaluable || !rows[0].FailureSince.Valid {
		t.Fatalf("list = %+v (total %d); want one stale row carrying the failure", rows, total)
	}
	if list("fresh") != 0 {
		t.Errorf("the control is still listed as fresh")
	}
}

// The third language: a JSON-path query that cannot run is recorded the same
// way. Its time limit is unit-tested (TestEvalJSONPathQuery_SpentDeadlineIsATimeout).
func TestEvaluationFailure_JSONPath(t *testing.T) {
	admin := dbtest.NewMigratePool(t)
	app := dbtest.NewAppPool(t)
	tenant := freshTenant(t, admin)
	ctx := ctxFor(t, tenant)
	eng := newEngine(app)
	ctrl := seedControl(t, admin, tenant, "automated", "monthly", queryJSON("jsonpath", "$.ok"))
	seedEvidenceWithPayload(t, admin, tenant, ctrl, "pass", time.Now().UTC().Add(-time.Hour), `{"ok":true}`)
	evaluate := func() error {
		_, err := eng.EvaluateControl(ctx, ctrl, eval.TriggerManual, eval.FarFuture)
		return err
	}
	if err := evaluate(); err != nil {
		t.Fatalf("first evaluation: %v", err)
	}

	setQueries(t, admin, ctrl, queryJSON("jsonpath", "$.["))
	if err := evaluate(); !errors.Is(err, eval.ErrJSONPathQuery) {
		t.Fatalf("err = %v; want a jsonpath failure", err)
	}
	if f := failureOf(ctx, t, eng, ctrl); f == nil || f.Reason != eval.FailureUnevaluable {
		t.Fatalf("recorded failure = %+v", f)
	}
	if states := stateOf(ctx, t, eng, ctrl); len(states) != 1 || states[0].Result != eval.ResultPass {
		t.Fatalf("states = %+v; want the last good pass", states)
	}

	setQueries(t, admin, ctrl, queryJSON("jsonpath", "$.ok"))
	if err := evaluate(); err != nil {
		t.Fatalf("recovery: %v", err)
	}
	if f := failureOf(ctx, t, eng, ctrl); f != nil {
		t.Fatalf("failure survived a success: %+v", f)
	}
}

// A run that fails records nothing when a newer evaluation landed while it
// ran, and records when the last one is from just before it. The failing run
// takes its full time limit, so the two dates tell the run's duration apart
// from "now".
func TestEvaluationFailure_SlowFailureDoesNotOverwriteNewerSuccess(t *testing.T) {
	for name, c := range map[string]struct {
		success string
		want    bool
	}{
		"success inside the failed run": {"interval '2 seconds'", false},
		"success just before it":        {"- interval '1 second'", true},
	} {
		t.Run(name, func(t *testing.T) {
			admin := dbtest.NewMigratePool(t)
			app := dbtest.NewAppPool(t)
			tenant := freshTenant(t, admin)
			ctx := ctxFor(t, tenant)
			eng := newEngine(app)
			ctrl := seedControl(t, admin, tenant, "automated", "monthly", queryJSON("rego", failurePassRego))
			seedEvidence(t, admin, tenant, ctrl, "pass", time.Now().UTC().Add(-time.Hour))
			if _, err := eng.EvaluateControl(ctx, ctrl, eval.TriggerManual, eval.FarFuture); err != nil {
				t.Fatalf("first evaluation: %v", err)
			}
			setQueries(t, admin, ctrl, queryJSON("rego", eval.RunawayRegoForTest))
			// Dated from here, the start of the run below.
			if _, err := admin.Exec(context.Background(),
				`UPDATE control_evaluations SET evaluated_at = clock_timestamp() + `+c.success+` WHERE control_id = $1`, ctrl); err != nil {
				t.Fatal(err)
			}
			if _, err := eng.EvaluateControl(ctx, ctrl, eval.TriggerManual, eval.FarFuture); !errors.Is(err, eval.ErrTimeout) {
				t.Fatalf("err = %v; want a timeout", err)
			}
			if got := failureOf(ctx, t, eng, ctrl) != nil; got != c.want {
				t.Fatalf("failure recorded = %v; want %v", got, c.want)
			}
		})
	}
}

// The two writers of a failure row take one lock per control, so a failure
// cannot miss a success that is committing: it waits, then looks.
func TestEvaluationFailure_WritersShareALock(t *testing.T) {
	admin := dbtest.NewMigratePool(t)
	app := dbtest.NewAppPool(t)
	tenant := freshTenant(t, admin)
	ctx := ctxFor(t, tenant)
	eng := newEngine(app)
	ctrl := seedControl(t, admin, tenant, "automated", "monthly", queryJSON("jsonpath", "$.ok"))
	seedEvidenceWithPayload(t, admin, tenant, ctrl, "pass", time.Now().UTC().Add(-time.Hour), `{"ok":true}`)

	// run evaluates while tx holds the control's lock, waits until the run is
	// queued on it, calls before, and commits.
	run := func(before func(pgx.Tx)) error {
		bg := context.Background()
		tx, err := admin.Begin(bg)
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = tx.Rollback(bg) }()
		if err := advisorylock.LockText(bg, tx, advisorylock.ControlEvaluationFailure, tenant+"|"+ctrl.String()); err != nil {
			t.Fatal(err)
		}
		done := make(chan error, 1)
		go func() {
			_, err := eng.EvaluateControl(ctx, ctrl, eval.TriggerManual, eval.FarFuture)
			done <- err
		}()
		for start, waiting := time.Now(), 0; waiting == 0; time.Sleep(10 * time.Millisecond) {
			if err := admin.QueryRow(bg, `SELECT count(*) FROM pg_locks
				WHERE locktype = 'advisory' AND classid = $1 AND NOT granted`,
				int32(advisorylock.ControlEvaluationFailure)).Scan(&waiting); err != nil {
				t.Fatal(err)
			}
			if time.Since(start) > 3*time.Second {
				t.Fatal("the evaluation never waited for the lock")
			}
		}
		before(tx)
		if err := tx.Commit(bg); err != nil {
			t.Fatal(err)
		}
		return <-done
	}

	// The success path.
	if err := run(func(pgx.Tx) {}); err != nil {
		t.Fatalf("evaluate: %v", err)
	}
	// The failure path: the newer success commits while the failure waits.
	setQueries(t, admin, ctrl, queryJSON("jsonpath", "$.["))
	err := run(func(tx pgx.Tx) {
		if _, err := tx.Exec(context.Background(),
			`UPDATE control_evaluations SET evaluated_at = now() + interval '1 minute' WHERE control_id = $1`, ctrl); err != nil {
			t.Fatal(err)
		}
	})
	if !errors.Is(err, eval.ErrJSONPathQuery) {
		t.Fatalf("err = %v; want a jsonpath failure", err)
	}
	if f := failureOf(ctx, t, eng, ctrl); f != nil {
		t.Fatalf("recorded over a newer success: %+v", f)
	}
}

// A control that ran past its time limit is not run again for each new record;
// the sweep and Evaluate now still run it, and a success lets ingest back in.
func TestEvaluationFailure_TimeoutIsNotRetriedOnIngest(t *testing.T) {
	admin := dbtest.NewMigratePool(t)
	app := dbtest.NewAppPool(t)
	tenant := freshTenant(t, admin)
	ctx := ctxFor(t, tenant)
	eng := newEngine(app)
	ctrl := seedControl(t, admin, tenant, "automated", "monthly", queryJSON("rego", eval.RunawayRegoForTest))
	seedEvidence(t, admin, tenant, ctrl, "pass", time.Now().UTC().Add(-time.Hour))

	if _, err := eng.EvaluateOnIngest(ctx, ctrl); !errors.Is(err, eval.ErrTimeout) {
		t.Fatalf("first ingest: err = %v; want a timeout", err)
	}
	first := failureOf(ctx, t, eng, ctrl)
	if first == nil {
		t.Fatal("no failure recorded")
	}
	start := time.Now()
	if _, err := eng.EvaluateOnIngest(ctx, ctrl); !errors.Is(err, eval.ErrTimeout) {
		t.Fatalf("second ingest: err = %v; want a timeout", err)
	}
	if took := time.Since(start); took > 2*time.Second {
		t.Fatalf("second ingest ran the query again: %s", took)
	}
	if f := failureOf(ctx, t, eng, ctrl); f == nil || !f.FailedAt.Equal(first.FailedAt) {
		t.Fatalf("a skip changed the recorded failure: %+v", f)
	}

	// Evaluate now and the sweep do run it: mended, both clear the failure.
	setQueries(t, admin, ctrl, queryJSON("rego", failurePassRego))
	if _, err := eng.EvaluateControl(ctx, ctrl, eval.TriggerScheduled, eval.FarFuture); err != nil {
		t.Fatalf("scheduled: %v", err)
	}
	if n, err := eng.EvaluateOnIngest(ctx, ctrl); err != nil || n == 0 {
		t.Fatalf("ingest after a success: n=%d err=%v", n, err)
	}
}

// An explanation loads the window's rows, or the one older row that tells
// stale from no evidence, never the history.
func TestExplain_LoadsNoHistory(t *testing.T) {
	admin := dbtest.NewMigratePool(t)
	app := dbtest.NewAppPool(t)
	tenant := freshTenant(t, admin)
	ctx := ctxFor(t, tenant)
	eng := newEngine(app)
	ctrl := seedControl(t, admin, tenant, "automated", "monthly", "[]")
	now := time.Now().UTC()
	old := now.Add(-200 * 24 * time.Hour)
	for i := range 3 {
		seedEvidence(t, admin, tenant, ctrl, "pass", old.Add(-time.Duration(i)*time.Hour))
	}
	rows := func() int {
		n, err := eval.ExplainRowsForTest(ctx, eng, ctrl, now.Add(-90*24*time.Hour), time.Now().UTC().Add(time.Second))
		if err != nil {
			t.Fatal(err)
		}
		return n
	}
	explain := func() eval.Explanation {
		out, err := eng.Explain(ctx, ctrl, time.Time{})
		if err != nil {
			t.Fatal(err)
		}
		return out
	}

	if got := explain(); rows() != 1 || got.Freshness != eval.FreshnessStale || got.LastStaleAt == nil ||
		got.LastStaleAt.Sub(old).Abs() > time.Second {
		t.Fatalf("old evidence only: rows=%d %+v", rows(), got)
	}
	// An older row ingested after the instant is not in the ledger then.
	if _, err := admin.Exec(context.Background(),
		`UPDATE evidence_records SET ingested_at = now() + interval '1 hour' WHERE control_id = $1`, ctrl); err != nil {
		t.Fatal(err)
	}
	if got := explain(); rows() != 0 || got.Freshness != eval.FreshnessNoEvidence {
		t.Fatalf("late-ingested rows only: rows=%d %+v", rows(), got)
	}
	// A record dated ahead is read, as the live run reads it.
	seedEvidence(t, admin, tenant, ctrl, "pass", now.Add(time.Minute))
	if got := explain(); rows() != 1 || got.Freshness != eval.FreshnessFresh || got.RecordTotal != 1 {
		t.Fatalf("future-dated record: rows=%d %+v", rows(), got)
	}
}

// #3393: the skip ends once no scheduled run has tried the control for two
// recompute intervals, and another timeout starts it again.
func TestEvaluationFailure_IngestRetriesAnOldTimeout(t *testing.T) {
	admin := dbtest.NewMigratePool(t)
	app := dbtest.NewAppPool(t)
	tenant := freshTenant(t, admin)
	ctx := ctxFor(t, tenant)
	eng := newEngine(app)
	ctrl := seedControl(t, admin, tenant, "automated", "monthly", queryJSON("rego", eval.RunawayRegoForTest))
	seedEvidence(t, admin, tenant, ctrl, "pass", time.Now().UTC().Add(-time.Hour))
	age := func(by time.Duration) {
		t.Helper()
		if _, err := admin.Exec(context.Background(), `
			UPDATE control_evaluation_failures
			SET failed_at = clock_timestamp() - make_interval(secs => $2), first_failed_at = clock_timestamp() - make_interval(secs => $2)
			WHERE control_id = $1`, ctrl, by.Seconds()); err != nil {
			t.Fatalf("age the failure: %v", err)
		}
	}
	// skipped reports whether ingest left the control alone.
	skipped := func() bool {
		t.Helper()
		before := failureOf(ctx, t, eng, ctrl)
		if _, err := eng.EvaluateOnIngest(ctx, ctrl); !errors.Is(err, eval.ErrTimeout) {
			t.Fatalf("ingest: err = %v; want a timeout", err)
		}
		return failureOf(ctx, t, eng, ctrl).FailedAt.Equal(before.FailedAt)
	}

	if _, err := eng.EvaluateOnIngest(ctx, ctrl); !errors.Is(err, eval.ErrTimeout) {
		t.Fatalf("first ingest: err = %v; want a timeout", err)
	}
	age(90 * time.Minute)
	if !skipped() {
		t.Fatal("ran a control whose next scheduled run is still due")
	}
	age(3 * time.Hour)
	if skipped() {
		t.Fatal("never tried again after two missed intervals")
	}
	if !skipped() {
		t.Fatal("ran again straight after another timeout")
	}

	// A very short interval still waits ten minutes.
	t.Setenv("ATLAS_EVAL_RECOMPUTE_INTERVAL", "1s")
	age(time.Minute)
	if !skipped() {
		t.Fatal("a short interval had ingest pay the time limit again within a minute")
	}

	// A longer interval waits longer.
	t.Setenv("ATLAS_EVAL_RECOMPUTE_INTERVAL", "24h")
	age(3 * time.Hour)
	if !skipped() {
		t.Fatal("ignored the configured interval")
	}
	age(49 * time.Hour)
	setQueries(t, admin, ctrl, queryJSON("rego", failurePassRego))
	if n, err := eng.EvaluateOnIngest(ctx, ctrl); err != nil || n == 0 {
		t.Fatalf("ingest after two missed daily runs: n=%d err=%v", n, err)
	}
	if f := failureOf(ctx, t, eng, ctrl); f != nil {
		t.Fatalf("failure not cleared: %+v", f)
	}
}
