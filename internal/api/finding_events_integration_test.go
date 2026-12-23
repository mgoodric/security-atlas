//go:build integration

// #3385 — rating and closing audit findings over HTTP, through the production
// authz middleware, plus the database rules on audit_finding_events.
//
// Requires DATABASE_URL_APP (atlas_app, RLS) and DATABASE_URL (migrate role).
package api_test

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/mgoodric/security-atlas/internal/api"
	"github.com/mgoodric/security-atlas/internal/api/testjwt"
	"github.com/mgoodric/security-atlas/internal/audit/auditor"
	"github.com/mgoodric/security-atlas/internal/audit/notes"
	auditperiod "github.com/mgoodric/security-atlas/internal/audit/period"
	"github.com/mgoodric/security-atlas/internal/authz"
	"github.com/mgoodric/security-atlas/internal/dbtest"
)

func findingCall(t *testing.T, method, url, bearer string, body any) (int, string) {
	t.Helper()
	var rd io.Reader
	if body != nil {
		b, err := json.Marshal(body)
		if err != nil {
			t.Fatalf("marshal: %v", err)
		}
		rd = bytes.NewReader(b)
	}
	req, err := http.NewRequestWithContext(context.Background(), method, url, rd)
	if err != nil {
		t.Fatalf("new request: %v", err)
	}
	req.Header.Set("Authorization", "Bearer "+bearer)
	req.Header.Set("Content-Type", "application/json")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("%s %s: %v", method, url, err)
	}
	defer func() { _ = resp.Body.Close() }()
	b, _ := io.ReadAll(resp.Body)
	return resp.StatusCode, string(b)
}

// reopenPeriod undoes a freeze as the table owner, in the order of
// docs/runbooks/audit-period-reopen.md, so the period can be cleaned up.
func reopenPeriod(t *testing.T, admin *pgxpool.Pool, id uuid.UUID) {
	t.Helper()
	ctx := context.Background()
	err := pgx.BeginTxFunc(ctx, admin, pgx.TxOptions{}, func(tx pgx.Tx) error {
		for _, stmt := range []struct {
			sql  string
			args []any
		}{
			{sql: `ALTER TABLE audit_periods DISABLE TRIGGER audit_periods_freeze_immutable_trg`},
			{`UPDATE audit_periods SET status = 'open', frozen_at = NULL, frozen_hash = NULL, frozen_by = NULL WHERE id = $1`, []any{id}},
			{sql: `SET CONSTRAINTS audit_periods_frozen_has_controls_trg IMMEDIATE`},
			{sql: `ALTER TABLE audit_periods ENABLE TRIGGER audit_periods_freeze_immutable_trg`},
			{sql: `ALTER TABLE audit_period_frozen_controls DISABLE TRIGGER audit_period_frozen_controls_immutable_trg`},
			{`DELETE FROM audit_period_frozen_controls WHERE audit_period_id = $1`, []any{id}},
			{sql: `ALTER TABLE audit_period_frozen_controls ENABLE TRIGGER audit_period_frozen_controls_immutable_trg`},
		} {
			if _, err := tx.Exec(ctx, stmt.sql, stmt.args...); err != nil {
				return err
			}
		}
		return nil
	})
	if err != nil {
		t.Errorf("reopen period: %v", err)
	}
}

func TestFindingEvents_WhoMayRateAndClose(t *testing.T) {
	admin := dbtest.NewMigratePool(t)
	app := dbtest.NewAppPool(t)
	tenant := dbtest.SeedTenant(t, admin)
	otherTenant := dbtest.SeedTenant(t, admin)
	tid := uuid.MustParse(tenant)

	period := seedNotePeriod(t, admin, tenant)
	elsewhere := seedNotePeriod(t, admin, tenant)
	foreignPeriod := seedNotePeriod(t, admin, otherTenant)
	t.Cleanup(func() {
		// LIFO: runs before seedNotePeriod removes the notes.
		for _, tn := range []string{tenant, otherTenant} {
			if _, err := admin.Exec(context.Background(), `DELETE FROM audit_finding_events WHERE tenant_id = $1`, tn); err != nil {
				t.Logf("cleanup: %v", err)
			}
		}
	})

	users := map[string]authz.Role{
		"admin": authz.RoleAdmin, "engineer": authz.RoleGRCEngineer, "author": authz.RoleGRCEngineer,
		"assigned": authz.RoleAuditor, "unassigned": authz.RoleAuditor, "owner": authz.RoleControlOwner,
	}
	subjects, roles := map[string]string{}, noteSubjectRoles{}
	ids := map[string]uuid.UUID{}
	for name, role := range users {
		ids[name] = uuid.New()
		subjects[name] = "user:" + ids[name].String()
		roles[subjects[name]] = []authz.Role{role}
	}
	assignments := auditor.NewStore(app)
	for name, p := range map[string]uuid.UUID{"assigned": period, "unassigned": elsewhere} {
		if err := assignments.Assign(dbtest.WithTenantCtx(t, tenant), ids[name].String(), p, "test"); err != nil {
			t.Fatalf("assign %s: %v", name, err)
		}
	}

	engine, err := authz.NewEngine(context.Background(), roles)
	if err != nil {
		t.Fatalf("authz.NewEngine: %v", err)
	}
	engine = engine.WithAttrsResolver(auditor.NewDBAttrsResolver(app))
	srv := api.New(api.Config{})
	srv.AttachDB(app)
	srv.AttachAuthz(engine, authz.NewAuditWriter(app))
	bearer := map[string]string{}
	for name := range users {
		claims := testjwt.OwnerFor(tid, []string{string(users[name])})
		claims.Subject = subjects[name]
		bearer[name] = srv.IssueTestJWT(t, claims)
	}
	ts := httptest.NewServer(srv.HTTPHandlerForTests())
	t.Cleanup(ts.Close)

	store := notes.NewStore(app)
	control := uuid.NewString()
	note := func(tn string, p uuid.UUID, author, visibility string, parent *uuid.UUID) uuid.UUID {
		t.Helper()
		created, err := store.CreateV2(dbtest.WithTenantCtx(t, tn), notes.CreateInput{
			AuditPeriodID: p, AuthorUserID: author, ScopeType: "finding", ScopeID: control,
			Body: "access review skipped", Visibility: visibility, ParentNoteID: parent,
		})
		if err != nil {
			t.Fatalf("seed note: %v", err)
		}
		return created.Note.ID
	}
	// The author's id is stored bare; they sign in as "user:<uuid>".
	finding := note(tenant, period, ids["author"].String(), "shared", nil)
	second := note(tenant, period, ids["author"].String(), "shared", nil)
	contested := note(tenant, period, ids["author"].String(), "shared", nil)
	frozen := note(tenant, elsewhere, ids["author"].String(), "shared", nil)
	reply := note(tenant, period, ids["author"].String(), "shared", &finding)
	private := note(tenant, period, subjects["assigned"], "auditor_only", nil)
	foreign := note(otherTenant, foreignPeriod, "someone", "shared", nil)

	record := func(who string, id uuid.UUID, kind, severity, reason string) (int, string) {
		t.Helper()
		return findingCall(t, http.MethodPost, ts.URL+"/v1/audit-notes/"+id.String()+"/finding-events", bearer[who],
			map[string]string{"kind": kind, "severity": severity, "reason": reason})
	}
	for _, tc := range []struct {
		name, who             string
		id                    uuid.UUID
		kind, severity, cause string
		want                  int
		message               string
	}{
		{"engineer, another's finding", "engineer", finding, "severity", "P0", "", http.StatusForbidden, "Only an admin, the finding's author"},
		{"engineer cannot close it either", "engineer", finding, "closed", "", "done", http.StatusForbidden, "Only an admin"},
		{"control owner", "owner", finding, "severity", "P0", "", http.StatusForbidden, ""},
		{"auditor of another period", "unassigned", finding, "severity", "P0", "", http.StatusForbidden, ""},
		{"author rates", "author", finding, "severity", "P1", "", http.StatusCreated, `"severity":"P1"`},
		{"raising needs no reason", "assigned", finding, "severity", "P0", "", http.StatusCreated, `"severity":"P0"`},
		{"lowering needs a reason", "assigned", finding, "severity", "P2", " ", http.StatusBadRequest, "reason is required"},
		{"lowering with a reason", "assigned", finding, "severity", "P2", "compensating control", http.StatusCreated, `"severity":"P2"`},
		{"unknown severity", "admin", finding, "severity", "P4", "", http.StatusBadRequest, "P0, P1, P2 or P3"},
		{"close needs a reason", "author", finding, "closed", "", "", http.StatusBadRequest, "reason is required"},
		{"author closes", "author", finding, "closed", "", "review completed", http.StatusCreated, `"closed_at":`},
		{"one close only", "admin", finding, "closed", "", "again", http.StatusConflict, "already closed"},
		{"a closed rating is fixed", "admin", finding, "severity", "P0", "", http.StatusConflict, "severity can no longer change"},
		{"admin closes another's", "admin", second, "closed", "", "auditor has left", http.StatusCreated, `"closed_at":`},
		{"rated once after the close", "admin", second, "severity", "P1", "", http.StatusCreated, `"severity":"P1"`},
		{"and then fixed", "admin", second, "severity", "P0", "", http.StatusConflict, "severity can no longer change"},
		{"a reply is not a finding", "admin", reply, "severity", "P0", "", http.StatusBadRequest, "top-level finding"},
		{"a private note is not a finding", "assigned", private, "severity", "P0", "", http.StatusBadRequest, "top-level finding"},
		{"another's private note", "admin", private, "severity", "P0", "", http.StatusNotFound, ""},
		{"another tenant's note", "admin", foreign, "severity", "P0", "", http.StatusNotFound, ""},
		{"no such note", "admin", uuid.New(), "closed", "", "x", http.StatusNotFound, ""},
	} {
		status, body := record(tc.who, tc.id, tc.kind, tc.severity, tc.cause)
		if status != tc.want || !strings.Contains(body, tc.message) {
			t.Fatalf("%s: status %d body=%s; want %d containing %q", tc.name, status, body, tc.want, tc.message)
		}
	}

	// At once: one close wins, then one rating after it.
	race := func(kind, severity, reason string) {
		t.Helper()
		const n = 4
		statuses := make(chan int, n)
		for range n {
			go func() {
				status, _ := record("admin", contested, kind, severity, reason)
				statuses <- status
			}()
		}
		got := map[int]int{}
		for range n {
			got[<-statuses]++
		}
		if got[http.StatusCreated] != 1 || got[http.StatusConflict] != n-1 {
			t.Errorf("%d concurrent %s events: statuses %v, want one 201 and the rest 409", n, kind, got)
		}
	}
	race("closed", "", "done")
	race("severity", "P2", "")

	// A frozen period still takes ratings and closes (decision D6).
	if _, err := auditperiod.NewStore(app).Freeze(dbtest.WithTenantCtx(t, tenant), elsewhere, "test", time.Now()); err != nil {
		t.Fatalf("freeze: %v", err)
	}
	// Before seedNotePeriod's cleanup, which cannot delete a frozen period.
	t.Cleanup(func() { reopenPeriod(t, admin, elsewhere) })
	for kind, severity := range map[string]string{"severity": "P3", "closed": ""} {
		if status, body := record("author", frozen, kind, severity, "after the freeze"); status != http.StatusCreated {
			t.Errorf("%s in a frozen period: %d %s", kind, status, body)
		}
	}

	thread := func(who string) string {
		t.Helper()
		status, body := findingCall(t, http.MethodGet, ts.URL+"/v1/audit-notes/thread?audit_period_id="+period.String()+
			"&scope_type=finding&scope_id="+control, bearer[who], nil)
		if status != http.StatusOK {
			t.Fatalf("thread as %s: %d %s", who, status, body)
		}
		return body
	}
	for _, who := range []string{"engineer", "assigned", "admin"} {
		body := thread(who)
		for _, want := range []string{`"severity":"P2"`, `"reason":"compensating control"`, `"actor":"` + subjects["assigned"] + `"`, `"closed_at":`} {
			if !strings.Contains(body, want) {
				t.Errorf("thread as %s: missing %s in %s", who, want, body)
			}
		}
	}
}

// The database holds the rules on its own, whatever the code does.
func TestFindingEvents_DatabaseRules(t *testing.T) {
	admin := dbtest.NewMigratePool(t)
	app := dbtest.NewAppPool(t)
	tenant := dbtest.SeedTenant(t, admin)
	otherTenant := dbtest.SeedTenant(t, admin)
	period := seedNotePeriod(t, admin, tenant)
	t.Cleanup(func() {
		_, _ = admin.Exec(context.Background(), `DELETE FROM audit_finding_events WHERE tenant_id = $1`, tenant)
	})

	ctx := dbtest.WithTenantCtx(t, tenant)
	created, err := notes.NewStore(app).CreateV2(ctx, notes.CreateInput{
		AuditPeriodID: period, AuthorUserID: "u", ScopeType: "finding", Body: "b",
	})
	if err != nil {
		t.Fatalf("seed note: %v", err)
	}
	id := created.Note.ID

	// exec runs sql as atlas_app with tenant tn set, and rolls back unless
	// it succeeds.
	exec := func(tn, sql string, args ...any) error {
		tx, err := app.Begin(ctx)
		if err != nil {
			t.Fatalf("begin: %v", err)
		}
		defer func() { _ = tx.Rollback(context.Background()) }()
		if _, err := tx.Exec(ctx, `SELECT set_config('app.current_tenant', $1, true)`, tn); err != nil {
			t.Fatalf("set tenant: %v", err)
		}
		if _, err := tx.Exec(ctx, sql, args...); err != nil {
			return err
		}
		return tx.Commit(ctx)
	}
	const closeSQL = `INSERT INTO audit_finding_events (id, tenant_id, note_id, kind, reason, actor)
		VALUES (gen_random_uuid(), $1, $2, 'closed', 'r', 'u')`
	// Another tenant naming this note, then this tenant: the first fails.
	if err := exec(otherTenant, closeSQL, otherTenant, id); err == nil {
		t.Error("another tenant recorded an event on this tenant's note")
	}
	if err := exec(tenant, closeSQL, tenant, id); err != nil {
		t.Fatalf("close: %v", err)
	}
	for name, sql := range map[string]string{
		"second close":  closeSQL,
		"backdating":    `INSERT INTO audit_finding_events (id, tenant_id, note_id, kind, severity, actor, created_at) VALUES (gen_random_uuid(), $1, $2, 'severity', 'P0', 'u', '2020-01-01')`,
		"update":        `UPDATE audit_finding_events SET reason = 'x' WHERE tenant_id = $1 AND note_id = $2`,
		"delete":        `DELETE FROM audit_finding_events WHERE tenant_id = $1 AND note_id = $2`,
		"bad severity":  `INSERT INTO audit_finding_events (id, tenant_id, note_id, kind, severity, actor) VALUES (gen_random_uuid(), $1, $2, 'severity', 'P9', 'u')`,
		"null severity": `INSERT INTO audit_finding_events (id, tenant_id, note_id, kind, actor) VALUES (gen_random_uuid(), $1, $2, 'severity', 'u')`,
	} {
		if err := exec(tenant, sql, tenant, id); err == nil {
			t.Errorf("%s: succeeded, want the database to refuse it", name)
		}
	}

	// The finding was closed unrated: one rating, then none, also when the
	// inserts race without the store's lock.
	const rateSQL = `INSERT INTO audit_finding_events (id, tenant_id, note_id, kind, severity, reason, actor)
		VALUES (gen_random_uuid(), $1, $2, 'severity', 'P1', 'r', 'u')`
	const n = 4
	errs := make(chan error, n)
	for range n {
		go func() { errs <- exec(tenant, rateSQL, tenant, id) }()
	}
	accepted := 0
	for range n {
		if err := <-errs; err == nil {
			accepted++
		} else if !strings.Contains(err.Error(), "severity is fixed") {
			t.Errorf("rating after close: %v", err)
		}
	}
	if accepted != 1 {
		t.Errorf("%d ratings accepted after the close, want 1", accepted)
	}
}
