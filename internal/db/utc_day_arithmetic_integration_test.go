//go:build integration

// #3278 — days are added in UTC, not in the session TimeZone. Each case runs
// with the session in a daylight saving zone, on fixed dates whose window
// starts and ends in different offsets, once across each change.
//
// #3290 — a DATE is a UTC day. Those cases run with the session east and west
// of UTC.
//
// Lives in internal/db/ so the local `just test-integration` package set runs
// it as well as CI.

package db_test

import (
	"context"
	"errors"
	"os"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgtype"

	"github.com/mgoodric/security-atlas/internal/db/dbx"
)

const (
	exceptionCapUp   = "../../migrations/sql/20261338000000_exception_max_365d_utc.sql"
	exceptionCapDown = "../../migrations/sql/20261338000000_exception_max_365d_utc.down.sql"
)

func utc(y int, m time.Month, d, hh, mm int) time.Time {
	return time.Date(y, m, d, hh, mm, 0, 0, time.UTC)
}

// dstTx opens an always-rolled-back migrate-role transaction in a daylight
// saving zone, with a tenant id, a control and a user to hang rows on.
func dstTx(t *testing.T) (ctx context.Context, tx pgx.Tx, tenant, control, user uuid.UUID) {
	t.Helper()
	if adminPool == nil {
		t.Skip("DATABASE_URL not set; the test needs the migrate role")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	t.Cleanup(cancel)
	tx, err := adminPool.Begin(ctx)
	if err != nil {
		t.Fatalf("admin Begin: %v", err)
	}
	t.Cleanup(func() { _ = tx.Rollback(context.Background()) })
	mustExec(ctx, t, tx, `SET LOCAL TimeZone = 'America/Los_Angeles'`)
	tenant, user = uuid.New(), uuid.New()
	mustExec(ctx, t, tx, `INSERT INTO users (id, tenant_id, email, display_name) VALUES ($1, $2, $3, 'utc 3278')`,
		user, tenant, "utc3278-"+user.String()+"@test.invalid")
	control = dstControl(ctx, t, tx, tenant, "automated", nil)
	return ctx, tx, tenant, control, user
}

func mustExec(ctx context.Context, t *testing.T, tx pgx.Tx, sql string, args ...any) {
	t.Helper()
	if _, err := tx.Exec(ctx, sql, args...); err != nil {
		t.Fatalf("exec %.60q: %v", sql, err)
	}
}

func dstControl(ctx context.Context, t *testing.T, tx pgx.Tx, tenant uuid.UUID, impl string, freshness *string) uuid.UUID {
	t.Helper()
	id := uuid.New()
	mustExec(ctx, t, tx, `
		INSERT INTO controls (id, tenant_id, title, control_family, implementation_type,
			bundle_id, evidence_queries, applicability_expr, freshness_class, lifecycle_state)
		VALUES ($1, $2, 'utc 3278', 'AAA', $3, $4, '[]'::jsonb, 'true', $5, 'active')`,
		id, tenant, impl, "utc-3278-"+id.String(), freshness)
	return id
}

func timestamptz(v time.Time) pgtype.Timestamptz { return pgtype.Timestamptz{Time: v, Valid: true} }

func calendarWindow(ctx context.Context, t *testing.T, tx pgx.Tx, tenant uuid.UUID, from, to, now time.Time) []dbx.ListCalendarEventsRow {
	t.Helper()
	rows, err := dbx.New(tx).ListCalendarEvents(ctx, dbx.ListCalendarEventsParams{
		TenantID: pgtype.UUID{Bytes: tenant, Valid: true},
		FromTs:   timestamptz(from),
		ToTs:     timestamptz(to),
		NowTs:    timestamptz(now),
		RowLimit: 100,
	})
	if err != nil {
		t.Fatalf("ListCalendarEvents: %v", err)
	}
	return rows
}

func calendarRows(ctx context.Context, t *testing.T, tx pgx.Tx, tenant uuid.UUID, now time.Time) map[string]dbx.ListCalendarEventsRow {
	t.Helper()
	out := map[string]dbx.ListCalendarEventsRow{}
	for _, r := range calendarWindow(ctx, t, tx, tenant, utc(2020, 1, 1, 0, 0), utc(2035, 1, 1, 0, 0), now) {
		out[r.RelatedEntityID] = r
	}
	return out
}

func assertStartsAt(t *testing.T, what string, rows map[string]dbx.ListCalendarEventsRow, id uuid.UUID, want time.Time) {
	t.Helper()
	r, ok := rows[id.String()]
	if !ok {
		t.Errorf("%s: no calendar event", what)
		return
	}
	if !r.StartsAt.Time.Equal(want) {
		t.Errorf("%s: starts_at = %s, want %s", what, r.StartsAt.Time.UTC(), want)
	}
}

func TestCalendarDueDates_IgnoreSessionTimeZone(t *testing.T) {
	for name, c := range map[string]struct{ evaluated, acknowledged time.Time }{
		"spring change": {utc(2027, 1, 15, 12, 0), utc(2026, 3, 10, 12, 0)},
		"autumn change": {utc(2027, 9, 1, 12, 0), utc(2026, 11, 3, 12, 0)},
	} {
		t.Run(name, func(t *testing.T) {
			ctx, tx, tenant, _, user := dstTx(t)
			quarterly := "quarterly" // 120 days
			control := dstControl(ctx, t, tx, tenant, "manual_periodic", &quarterly)
			mustExec(ctx, t, tx, `
				INSERT INTO control_evaluations (id, tenant_id, control_id, eval_run_id, evaluated_at,
					result, freshness_status, evidence_count_in_window, trigger)
				VALUES ($1, $2, $3, $4, $5, 'pass', 'fresh', 1, 'manual')`,
				uuid.New(), tenant, control, uuid.New(), c.evaluated)
			policy := uuid.New()
			mustExec(ctx, t, tx, `
				INSERT INTO policies (id, tenant_id, title, version, status, effective_date,
					body_md, owner_role, approver_role, created_by, published_at, published_by)
				VALUES ($1, $2, 'utc 3278', '1.0.0', 'published', now()::date,
					'# body', 'security_lead', 'ciso', 'tester', now(), 'tester')`, policy, tenant)
			ack := uuid.New()
			mustExec(ctx, t, tx, `
				INSERT INTO policy_acknowledgments (id, tenant_id, policy_id, policy_version_id,
					user_id, acknowledged_at, ack_token)
				VALUES ($1, $2, $3, $3, $4, $5, $6)`,
				ack, tenant, policy, user, c.acknowledged, "utc3278-"+ack.String())

			rows := calendarRows(ctx, t, tx, tenant, utc(2027, 1, 20, 0, 0))
			assertStartsAt(t, "control due date", rows, control, c.evaluated.Add(120*24*time.Hour))
			assertStartsAt(t, "acknowledgement lapse", rows, policy, c.acknowledged.Add(365*24*time.Hour))
		})
	}
}

// The control's due-soon horizon (14 days) and the offboarding one (1 day),
// each probed 30 minutes inside and outside.
func TestCalendarDueSoon_IgnoresSessionTimeZone(t *testing.T) {
	for name, c := range map[string]struct{ controlNow, offboardingNow time.Time }{
		"spring change": {utc(2027, 3, 7, 12, 0), utc(2027, 3, 13, 12, 0)},
		"autumn change": {utc(2027, 10, 31, 12, 0), utc(2027, 11, 6, 12, 0)},
	} {
		t.Run(name, func(t *testing.T) {
			ctx, tx, tenant, _, _ := dstTx(t)
			daily := "daily" // 7 days
			control := func(dueIn time.Duration) uuid.UUID {
				id := dstControl(ctx, t, tx, tenant, "manual_periodic", &daily)
				mustExec(ctx, t, tx, `
					INSERT INTO control_evaluations (id, tenant_id, control_id, eval_run_id, evaluated_at,
						result, freshness_status, evidence_count_in_window, trigger)
					VALUES ($1, $2, $3, $4, $5, 'pass', 'fresh', 1, 'manual')`,
					uuid.New(), tenant, id, uuid.New(), c.controlNow.Add(dueIn-7*24*time.Hour))
				return id
			}
			offboarding := func(dueIn time.Duration) uuid.UUID {
				id := uuid.New()
				mustExec(ctx, t, tx, `
					INSERT INTO personnel_security_checklists
						(id, tenant_id, workflow_kind, source, person_external_id, due_at)
					VALUES ($1, $2, 'offboarding', 'manual', $3, $4)`,
					id, tenant, "p-"+id.String(), c.offboardingNow.Add(dueIn))
				return id
			}
			const half = 30 * time.Minute
			controlIn, controlOut := control(14*24*time.Hour-half), control(14*24*time.Hour+half)
			offIn, offOut := offboarding(24*time.Hour-half), offboarding(24*time.Hour+half)

			assertStatus := func(rows map[string]dbx.ListCalendarEventsRow, what string, id uuid.UUID, want string) {
				t.Helper()
				if got := rows[id.String()].Status; got != want {
					t.Errorf("%s: status = %q, want %q", what, got, want)
				}
			}
			rows := calendarRows(ctx, t, tx, tenant, c.controlNow)
			assertStatus(rows, "control inside 14 days", controlIn, "due-soon")
			assertStatus(rows, "control outside 14 days", controlOut, "upcoming")
			rows = calendarRows(ctx, t, tx, tenant, c.offboardingNow)
			assertStatus(rows, "offboarding inside 1 day", offIn, "due-soon")
			assertStatus(rows, "offboarding outside 1 day", offOut, "upcoming")
		})
	}
}

func TestChangeRollupLast30Days_IgnoresSessionTimeZone(t *testing.T) {
	for name, asOf := range map[string]time.Time{
		"spring change": utc(2027, 3, 20, 12, 0),
		"autumn change": utc(2027, 11, 20, 12, 0),
	} {
		t.Run(name, func(t *testing.T) {
			ctx, tx, tenant, _, user := dstTx(t)
			cutoff := asOf.Add(-30 * 24 * time.Hour)
			for _, verified := range []time.Time{cutoff.Add(30 * time.Minute), cutoff.Add(-30 * time.Minute)} {
				mustExec(ctx, t, tx, `
					INSERT INTO changes (tenant_id, title, proposed_by, status,
						approver_id, approved_at, implemented_by, implemented_at, verified_by, verified_at)
					VALUES ($1, 'utc 3278', $2, 'verified', $2, $3, $2, $3, $2, $3)`,
					tenant, user, verified)
			}
			got, err := dbx.New(tx).ChangeRollup(ctx, dbx.ChangeRollupParams{
				TenantID: pgtype.UUID{Bytes: tenant, Valid: true},
				AsOf:     pgtype.Timestamptz{Time: asOf, Valid: true},
			})
			if err != nil {
				t.Fatalf("ChangeRollup: %v", err)
			}
			if got.VerifiedLast30Days != 1 {
				t.Errorf("verified_last_30_days = %d, want 1 (the one 30 minutes inside)", got.VerifiedLast30Days)
			}
		})
	}
}

// One zone on each side of UTC.
var eastAndWestOfUTC = []string{"Asia/Tokyo", "America/Los_Angeles"}

func TestCalendarDateEvents_LandOnTheirUTCDay(t *testing.T) {
	for _, zone := range eastAndWestOfUTC {
		t.Run(zone, func(t *testing.T) {
			ctx, tx, tenant, _, _ := dstTx(t)
			mustExec(ctx, t, tx, `SELECT set_config('TimeZone', $1, true)`, zone)
			periodEnd, renewal := utc(2027, 6, 30, 0, 0), utc(2027, 9, 15, 0, 0)
			period := dateAuditPeriod(ctx, t, tx, tenant, utc(2027, 4, 1, 0, 0), periodEnd)
			vendor := uuid.New()
			mustExec(ctx, t, tx, `INSERT INTO vendors (id, tenant_id, name, renewal_date) VALUES ($1, $2, 'utc 3290', $3)`,
				vendor, tenant, renewal)

			for eventID, day := range map[string]time.Time{
				period.String():              periodEnd,
				"renewal-" + vendor.String(): renewal,
			} {
				find := func(from time.Time) (dbx.ListCalendarEventsRow, bool) {
					for _, r := range calendarWindow(ctx, t, tx, tenant, from, from.Add(24*time.Hour), day) {
						if r.EventID == eventID {
							return r, true
						}
					}
					return dbx.ListCalendarEventsRow{}, false
				}
				if r, ok := find(day); !ok {
					t.Errorf("%s: not in the window of its own UTC day", eventID)
				} else if !r.StartsAt.Time.Equal(day) {
					t.Errorf("%s: starts_at = %s, want %s", eventID, r.StartsAt.Time.UTC(), day)
				}
				if _, ok := find(day.Add(-24 * time.Hour)); ok {
					t.Errorf("%s: in the window of the day before", eventID)
				}
				if _, ok := find(day.Add(24 * time.Hour)); ok {
					t.Errorf("%s: in the window of the day after", eventID)
				}
			}
		})
	}
}

func dateAuditPeriod(ctx context.Context, t *testing.T, tx pgx.Tx, tenant uuid.UUID, start, end time.Time) uuid.UUID {
	t.Helper()
	framework, version, period := uuid.New(), uuid.New(), uuid.New()
	mustExec(ctx, t, tx, `INSERT INTO frameworks (id, tenant_id, slug, name, issuer) VALUES ($1, $2, $3, 'utc 3290', 'test')`,
		framework, tenant, "utc-3290-"+framework.String())
	mustExec(ctx, t, tx, `INSERT INTO framework_versions (id, tenant_id, framework_id, version) VALUES ($1, $2, $3, '1')`,
		version, tenant, framework)
	mustExec(ctx, t, tx, `
		INSERT INTO audit_periods (id, tenant_id, name, framework_version_id, period_start, period_end,
			status, frozen_at, frozen_hash, frozen_by, created_by)
		VALUES ($1, $2, 'utc 3290', $3, $4, $5, 'frozen', now(), '\x00', 'tester', 'tester')`,
		period, tenant, version, start, end)
	return period
}

func TestFrozenPeriodOverlap_CountsUTCDays(t *testing.T) {
	start, end := utc(2027, 4, 1, 0, 0), utc(2027, 6, 30, 0, 0)
	after := end.Add(24 * time.Hour) // the first instant past the last day
	for _, zone := range eastAndWestOfUTC {
		t.Run(zone, func(t *testing.T) {
			ctx, tx, tenant, _, _ := dstTx(t)
			mustExec(ctx, t, tx, `SELECT set_config('TimeZone', $1, true)`, zone)
			dateAuditPeriod(ctx, t, tx, tenant, start, end)

			for name, w := range map[string]struct {
				from     time.Time
				overlaps bool
			}{
				"the hour before the first day": {start.Add(-time.Hour), false},
				"the first hour":                {start, true},
				"the last hour":                 {after.Add(-time.Hour), true},
				"the hour after the last day":   {after, false},
			} {
				got, err := dbx.New(tx).MinFrozenAtOverlappingWindow(ctx, dbx.MinFrozenAtOverlappingWindowParams{
					TenantID:   pgtype.UUID{Bytes: tenant, Valid: true},
					WindowFrom: timestamptz(w.from),
					WindowTo:   timestamptz(w.from.Add(time.Hour)),
				})
				if err != nil {
					t.Fatalf("MinFrozenAtOverlappingWindow: %v", err)
				}
				if got.Valid != w.overlaps {
					t.Errorf("%s: overlaps = %t, want %t", name, got.Valid, w.overlaps)
				}
			}
		})
	}
}

// writeException runs one write inside a savepoint and reports the constraint
// that refused it ("" when it was accepted).
func writeException(ctx context.Context, t *testing.T, tx pgx.Tx, sql string, args ...any) string {
	t.Helper()
	sp, err := tx.Begin(ctx)
	if err != nil {
		t.Fatalf("savepoint: %v", err)
	}
	if _, err := sp.Exec(ctx, sql, args...); err != nil {
		_ = sp.Rollback(ctx)
		var pgErr *pgconn.PgError
		if errors.As(err, &pgErr) && pgErr.Code == "23514" {
			return pgErr.ConstraintName
		}
		t.Fatalf("exec %.60q: %v", sql, err)
	}
	if err := sp.Commit(ctx); err != nil {
		t.Fatalf("release savepoint: %v", err)
	}
	return ""
}

const insertExceptionSQL = `
	INSERT INTO exceptions (id, tenant_id, control_id, scope_cell_predicate, justification, requested_by, requested_at, expires_at)
	VALUES ($1, $2, $3, '{}'::jsonb, 'utc 3278', 'requester', $4, $5)`

const capName = "exceptions_max_365d"

// Each request date is one where 365 session-zone days are not 8760 hours.
var exceptionCapCases = map[string]time.Time{
	"a year an hour short in the zone": utc(2027, 3, 13, 12, 0),
	"a year an hour long in the zone":  utc(2027, 11, 6, 12, 0),
}

func TestExceptionCap_IsCountedInUTC(t *testing.T) {
	for name, requested := range exceptionCapCases {
		t.Run(name, func(t *testing.T) {
			ctx, tx, tenant, control, _ := dstTx(t)
			limit := requested.Add(365 * 24 * time.Hour)
			if got := writeException(ctx, t, tx, insertExceptionSQL, uuid.New(), tenant, control, requested, limit); got != "" {
				t.Errorf("expires_at at the cap refused by %q", got)
			}
			if got := writeException(ctx, t, tx, insertExceptionSQL, uuid.New(), tenant, control, requested, limit.Add(time.Minute)); got != capName {
				t.Errorf("expires_at a minute over the cap: refused by %q, want %q", got, capName)
			}
		})
	}
}

func TestExceptionCap_AppliesWhenOnlyRequestedAtMoves(t *testing.T) {
	ctx, tx, tenant, control, _ := dstTx(t)
	requested := exceptionCapCases["a year an hour short in the zone"]
	id := uuid.New()
	if got := writeException(ctx, t, tx, insertExceptionSQL, id, tenant, control, requested, requested.Add(365*24*time.Hour)); got != "" {
		t.Fatalf("expires_at at the cap refused by %q", got)
	}
	if got := writeException(ctx, t, tx, `UPDATE exceptions SET requested_at = requested_at - INTERVAL '1 minute' WHERE id = $1`, id); got != capName {
		t.Errorf("moving requested_at back: refused by %q, want %q", got, capName)
	}
}

// The restored CHECK counts in the session zone, so it refuses a row at the UTC
// cap whose year is an hour short there. The down file must still run over it
// (NOT VALID), and the row can then no longer be updated.
func TestExceptionCapDown_RunsOverARowTheCheckRefuses(t *testing.T) {
	down, err := os.ReadFile(exceptionCapDown)
	if err != nil {
		t.Fatalf("read down migration: %v", err)
	}
	ctx, tx, tenant, control, _ := dstTx(t)
	requested := exceptionCapCases["a year an hour short in the zone"]
	limit := requested.Add(365 * 24 * time.Hour)
	id := uuid.New()
	if got := writeException(ctx, t, tx, insertExceptionSQL, id, tenant, control, requested, limit); got != "" {
		t.Fatalf("expires_at at the cap refused by %q", got)
	}

	mustExec(ctx, t, tx, string(down))

	var expires time.Time
	if err := tx.QueryRow(ctx, `SELECT expires_at FROM exceptions WHERE id = $1`, id).Scan(&expires); err != nil {
		t.Fatalf("read expires_at: %v", err)
	}
	if !expires.Equal(limit) {
		t.Errorf("expires_at = %s, want it unchanged at %s", expires.UTC(), limit)
	}
	if got := writeException(ctx, t, tx, `UPDATE exceptions SET status = 'approved', approved_by = 'approver', approved_at = now() WHERE id = $1`, id); got != capName {
		t.Errorf("status update after the rollback: refused by %q, want %q", got, capName)
	}
}

// A row the old session-zone CHECK admitted, an hour over in UTC, must not
// block the upgrade, must keep its dates, and must still move through its
// lifecycle. Its dates cannot be moved while over the cap.
func TestExceptionCapMigration_KeepsRowsOverTheCap(t *testing.T) {
	up, err := os.ReadFile(exceptionCapUp)
	if err != nil {
		t.Fatalf("read up migration: %v", err)
	}
	down, err := os.ReadFile(exceptionCapDown)
	if err != nil {
		t.Fatalf("read down migration: %v", err)
	}
	ctx, tx, tenant, control, _ := dstTx(t)
	mustExec(ctx, t, tx, string(down))

	requested := exceptionCapCases["a year an hour long in the zone"]
	over := requested.Add(365*24*time.Hour + time.Hour)
	id := uuid.New()
	if got := writeException(ctx, t, tx, insertExceptionSQL, id, tenant, control, requested, over); got != "" {
		t.Fatalf("the old CHECK refused the row (%q); the test needs one it admits", got)
	}

	mustExec(ctx, t, tx, string(up))

	var expires time.Time
	if err := tx.QueryRow(ctx, `SELECT expires_at FROM exceptions WHERE id = $1`, id).Scan(&expires); err != nil {
		t.Fatalf("read expires_at: %v", err)
	}
	if !expires.Equal(over) {
		t.Errorf("expires_at = %s, want it unchanged at %s", expires.UTC(), over)
	}
	if got := writeException(ctx, t, tx, `UPDATE exceptions SET status = 'approved', approved_by = 'approver', approved_at = now() WHERE id = $1`, id); got != "" {
		t.Errorf("status update of the legacy row refused by %q", got)
	}
	if got := writeException(ctx, t, tx, `UPDATE exceptions SET expires_at = expires_at + INTERVAL '1 minute' WHERE id = $1`, id); got != capName {
		t.Errorf("extending the legacy row: refused by %q, want %q", got, capName)
	}
}
