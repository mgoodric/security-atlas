//go:build integration

// #3284 — the in-app switch hides its kind from the app's list and unread
// count, not from the other channels, which count a hidden row once; and the
// list's cursor does not skip
// rows that are marked read between two pages.

package me_test

import (
	"context"
	"errors"
	"net/http"
	"slices"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/mgoodric/security-atlas/internal/dbtest"
	"github.com/mgoodric/security-atlas/internal/notify/email"
	"github.com/mgoodric/security-atlas/internal/notify/slack"
	"github.com/mgoodric/security-atlas/internal/notify/webhook"
	"github.com/mgoodric/security-atlas/internal/tenancy"
)

// switchableKinds is every notification type with a Settings switch, keyed to
// its preference event; fixedKinds is every other type the platform writes.
var (
	switchableKinds = map[string]string{
		"audit_period_assignment": "audit_period_assignment",
		"policy_ack_due":          "policy_ack_due",
		"risk_review_overdue":     "risk_review_overdue",
		"control.drift":           "control_drift",
		"audit_note.reply":        "audit_note_reply",
		"evidence.staleness":      "evidence_staleness",
		"control.owner_assigned":  "control_owner_assigned",
	}
	fixedKinds = []string{
		"decision.overdue",
		"access_review_due",
		"security_training.overdue",
		"personnel_security.offboarding_overdue",
		"backup.failure",
		"tenant.last_admin_deprovisioned",
	}
)

// sink counts sends. fail makes the next send fail; during runs inside a
// send, after the digest has read its rows.
type sink struct {
	sent   int
	fail   bool
	during func()
}

func (s *sink) deliver() error {
	if s.during != nil {
		s.during()
		s.during = nil
	}
	if s.fail {
		s.fail = false
		return errors.New("send failed")
	}
	s.sent++
	return nil
}
func (s *sink) Send(context.Context, email.Message) error { return s.deliver() }
func (s *sink) Post(context.Context, []byte) error        { return s.deliver() }

func inAppTenant(t *testing.T, admin *pgxpool.Pool) string {
	t.Helper()
	return dbtest.SeedTenant(t, admin,
		"email_delivery_log", "channel_delivery_log", "email_channel_optin",
		"slack_channel_optin", "webhook_channel_optin",
		"user_notification_preferences", "notifications", "users")
}

func inAppExec(t *testing.T, admin *pgxpool.Pool, sql string, args ...any) {
	t.Helper()
	if _, err := admin.Exec(context.Background(), sql, args...); err != nil {
		t.Fatalf("seed: %v", err)
	}
}

func inAppUser(t *testing.T, admin *pgxpool.Pool, tenant string) uuid.UUID {
	t.Helper()
	id := uuid.New()
	inAppExec(t, admin, `INSERT INTO users (id, tenant_id, email, display_name, status, time_zone)
		VALUES ($1, $2, $3, 'Test User', 'active', '')`, id, tenant, id.String()+"@example.test")
	return id
}

func inAppNotify(t *testing.T, admin *pgxpool.Pool, tenant string, user uuid.UUID, kind string, createdAt time.Time, readAt *time.Time) string {
	t.Helper()
	id := uuid.New()
	inAppExec(t, admin, `INSERT INTO notifications (id, tenant_id, recipient_user_id, type, payload, created_at, read_at)
		VALUES ($1, $2, $3, $4, '{}'::jsonb, $5, $6)`, id, tenant, user.String(), kind, createdAt, readAt)
	return id.String()
}

func turnOffInApp(t *testing.T, admin *pgxpool.Pool, tenant string, user uuid.UUID, event string) {
	t.Helper()
	inAppExec(t, admin, `INSERT INTO user_notification_preferences (tenant_id, user_id, event, channel, enabled)
		VALUES ($1, $2, $3, 'in_app', false)`, tenant, user, event)
}

func listTypes(body map[string]any) []string {
	rows, _ := body["notifications"].([]any)
	out := make([]string, 0, len(rows))
	for _, r := range rows {
		s, _ := r.(map[string]any)["type"].(string)
		out = append(out, s)
	}
	slices.Sort(out)
	return out
}

func TestNotifications_InAppOff_HidesKindFromList(t *testing.T) {
	admin := dbtest.NewMigratePool(t)
	app := dbtest.NewAppPool(t)
	tenant := inAppTenant(t, admin)
	ts := notifSubjectServer(t, app, tenant)

	all := slices.Clone(fixedKinds)
	for kind := range switchableKinds {
		all = append(all, kind)
	}
	for off, event := range switchableKinds {
		t.Run(off, func(t *testing.T) {
			user := inAppUser(t, admin, tenant)
			for _, kind := range all {
				inAppNotify(t, admin, tenant, user, kind, time.Now(), nil)
			}
			turnOffInApp(t, admin, tenant, user, event)

			want := slices.DeleteFunc(slices.Clone(all), func(k string) bool { return k == off })
			slices.Sort(want)
			status, body := callAs(t, http.MethodGet, ts.URL+"/v1/me/notifications", "user:"+user.String(), nil)
			if status != http.StatusOK {
				t.Fatalf("list: status %d body=%v", status, body)
			}
			if got := listTypes(body); !slices.Equal(got, want) {
				t.Fatalf("listed %v; want %v", got, want)
			}
			if body["unread_count"] != float64(len(want)) {
				t.Fatalf("unread_count = %v; want %d", body["unread_count"], len(want))
			}
		})
	}
}

// channels runs one digest on each channel. A send that fails is left to the
// sink to report; any other error is fatal.
var channels = map[string]func(context.Context, *pgxpool.Pool, *sink, uuid.UUID) error{
	"email": func(ctx context.Context, app *pgxpool.Pool, s *sink, user uuid.UUID) error {
		_, err := email.NewChannel(app, s, "").DeliverDigest(ctx, user, user.String())
		return err
	},
	"slack": func(ctx context.Context, app *pgxpool.Pool, s *sink, user uuid.UUID) error {
		_, err := slack.NewChannel(app, s, "").DeliverDigest(ctx, user, user.String())
		return err
	},
	"webhook": func(ctx context.Context, app *pgxpool.Pool, s *sink, user uuid.UUID) error {
		_, err := webhook.NewChannel(app, s, "").DeliverDigest(ctx, user, user.String())
		return err
	},
}

// deliver runs one digest and returns how many were sent.
func deliver(t *testing.T, app *pgxpool.Pool, tenant, channel string, s *sink, user uuid.UUID) int {
	t.Helper()
	ctx, err := tenancy.WithTenant(context.Background(), tenant)
	if err != nil {
		t.Fatalf("tenant ctx: %v", err)
	}
	before, failing := s.sent, s.fail
	if err := channels[channel](ctx, app, s, user); (err != nil) != failing {
		t.Fatalf("%s digest: err=%v, send set to fail=%v", channel, err, failing)
	}
	return s.sent - before
}

// nextDay frees the day's claim: the claim is keyed by UTC day, and moving
// its key aside leaves it as yesterday's.
func nextDay(t *testing.T, admin *pgxpool.Pool, tenant string) {
	t.Helper()
	for _, table := range []string{"email_delivery_log", "channel_delivery_log"} {
		inAppExec(t, admin, `UPDATE `+table+` SET digest_key = digest_key || ':' || id::text WHERE tenant_id = $1`, tenant)
	}
}

func optedInUser(t *testing.T, admin *pgxpool.Pool, tenant string) uuid.UUID {
	t.Helper()
	user := inAppUser(t, admin, tenant)
	for _, table := range []string{"email_channel_optin", "slack_channel_optin", "webhook_channel_optin"} {
		inAppExec(t, admin, `INSERT INTO `+table+` (tenant_id, user_id, enabled, updated_at)
			VALUES ($1, $2, true, now())`, tenant, user)
	}
	return user
}

// In-app off leaves the other channels on: each sends the hidden row once,
// sends nothing more until something new arrives, and tries again after a
// failed send.
func TestNotifications_InAppOff_DigestsCountHiddenRowsOnce(t *testing.T) {
	admin := dbtest.NewMigratePool(t)
	app := dbtest.NewAppPool(t)

	for channel := range channels {
		for kind, event := range switchableKinds {
			t.Run(channel+"/"+kind, func(t *testing.T) {
				tenant := inAppTenant(t, admin)
				user := optedInUser(t, admin, tenant)
				turnOffInApp(t, admin, tenant, user, event)
				s := &sink{}
				add := func() { inAppNotify(t, admin, tenant, user, kind, dbNow(t, admin), nil) }
				step := func(what string, want int) {
					t.Helper()
					if got := deliver(t, app, tenant, channel, s, user); got != want {
						t.Fatalf("%s: %d digests sent; want %d", what, got, want)
					}
					nextDay(t, admin, tenant)
				}

				add()
				step("first ever", 1)
				step("nothing new", 0)
				add()
				s.fail = true
				step("send fails", 0)
				step("tried again", 1)
				add()
				s.during = add
				step("row written during the send", 1)
				step("that row, the next day", 1)
				step("nothing new again", 0)
			})
		}
	}
}

// A kind the app shows still counts every day until it is read.
func TestNotifications_InAppOn_DigestsRepeatUnread(t *testing.T) {
	admin := dbtest.NewMigratePool(t)
	app := dbtest.NewAppPool(t)
	tenant := inAppTenant(t, admin)
	for channel := range channels {
		user := optedInUser(t, admin, tenant)
		inAppNotify(t, admin, tenant, user, "audit_note.reply", dbNow(t, admin), nil)
		s := &sink{}
		for day := range 2 {
			if got := deliver(t, app, tenant, channel, s, user); got != 1 {
				t.Fatalf("%s day %d: %d digests sent; want 1", channel, day, got)
			}
			nextDay(t, admin, tenant)
		}
	}
}

// dbNow is the database's clock, which stamps both rows and claims.
func dbNow(t *testing.T, admin *pgxpool.Pool) time.Time {
	t.Helper()
	var now time.Time
	if err := admin.QueryRow(context.Background(), `SELECT clock_timestamp()`).Scan(&now); err != nil {
		t.Fatalf("db now: %v", err)
	}
	return now
}

func TestNotifications_CursorSkipsNothingWhenRowsAreRead(t *testing.T) {
	admin := dbtest.NewMigratePool(t)
	app := dbtest.NewAppPool(t)
	tenant := inAppTenant(t, admin)
	ts := notifSubjectServer(t, app, tenant)
	user := inAppUser(t, admin, tenant)
	cred := "user:" + user.String()

	// Five unread rows written in one instant, so ties cross page edges, and
	// two read rows whose read order is the reverse of their age.
	at := time.Date(2026, 5, 1, 12, 0, 0, 123456000, time.UTC)
	var unread []string
	for range 5 {
		unread = append(unread, inAppNotify(t, admin, tenant, user, "backup.failure", at, nil))
	}
	slices.Sort(unread)
	soon, later := at.Add(time.Hour), at.Add(2*time.Hour)
	newerRead := inAppNotify(t, admin, tenant, user, "backup.failure", at.Add(-time.Hour), &soon)
	olderRead := inAppNotify(t, admin, tenant, user, "backup.failure", at.Add(-2*time.Hour), &later)

	page := func(cursor string) ([]string, string) {
		t.Helper()
		status, body := callAs(t, http.MethodGet, ts.URL+"/v1/me/notifications?limit=2&cursor="+cursor, cred, nil)
		if status != http.StatusOK {
			t.Fatalf("list: status %d body=%v", status, body)
		}
		rows, _ := body["notifications"].([]any)
		ids := make([]string, 0, len(rows))
		for _, r := range rows {
			id, _ := r.(map[string]any)["id"].(string)
			ids = append(ids, id)
		}
		next, _ := body["next_cursor"].(string)
		return ids, next
	}

	seen, cursor := page("")
	// Every row of the first page is read before the next is asked for,
	// including the row the cursor stands on.
	for _, id := range seen {
		if status, body := callAs(t, http.MethodPatch, ts.URL+"/v1/me/notifications/"+id+"/read", cred, nil); status != http.StatusOK {
			t.Fatalf("mark read: status %d body=%v", status, body)
		}
	}
	for cursor != "" {
		var ids []string
		ids, cursor = page(cursor)
		seen = append(seen, ids...)
	}
	// The two rows just read come round again, newest first, ahead of the
	// older read rows.
	want := slices.Concat(unread, unread[:2], []string{newerRead, olderRead})
	if !slices.Equal(seen, want) {
		t.Fatalf("paged %v; want %v", seen, want)
	}

	if status, _ := callAs(t, http.MethodGet, ts.URL+"/v1/me/notifications?cursor=nope", cred, nil); status != http.StatusBadRequest {
		t.Fatalf("malformed cursor: status %d; want 400", status)
	}
	outOfRange := "0_-9000000000000000000_" + uuid.NewString()
	if status, _ := callAs(t, http.MethodGet, ts.URL+"/v1/me/notifications?cursor="+outOfRange, cred, nil); status != http.StatusBadRequest {
		t.Fatalf("out-of-range cursor: status %d; want 400", status)
	}
}
