//go:build integration

package grouprole_test

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"os"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/mgoodric/security-atlas/internal/auth/grouprole"
	"github.com/mgoodric/security-atlas/internal/auth/users"
)

// holdRosterLock takes the tenant's admin-roster lock (the tenant row, FOR
// NO KEY UPDATE, as users.LockAdmins takes it) in a transaction the test
// controls, and returns a release func.
func holdRosterLock(t *testing.T, tenantID uuid.UUID) func() {
	t.Helper()
	ctx := context.Background()
	tx, err := adminPool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin holder: %v", err)
	}
	if _, err := tx.Exec(ctx, `SELECT id FROM tenants WHERE id = $1 FOR NO KEY UPDATE`, tenantID); err != nil {
		_ = tx.Rollback(ctx)
		t.Fatalf("hold roster lock: %v", err)
	}
	released := false
	release := func() {
		if !released {
			released = true
			_ = tx.Rollback(ctx)
		}
	}
	t.Cleanup(release)
	return release
}

// rosterWaiters counts atlas_app backends blocked on the roster lock. It
// polls through the app pool: a role sees the query text of its own
// sessions in pg_stat_activity.
func rosterWaiters(t *testing.T) int {
	t.Helper()
	var n int
	if err := appPool.QueryRow(context.Background(),
		`SELECT count(*) FROM pg_stat_activity
		  WHERE wait_event_type = 'Lock'
		    AND query ILIKE '%FOR NO KEY UPDATE%'
		    AND pid <> pg_backend_pid()`).Scan(&n); err != nil {
		t.Fatalf("poll pg_stat_activity: %v", err)
	}
	return n
}

// waitRosterWaiters waits until want backends are queued on the lock. done
// carries the waiting calls' results: one arriving first fails at once.
func waitRosterWaiters[T any](t *testing.T, want int, done <-chan T) {
	t.Helper()
	deadline := time.Now().Add(15 * time.Second)
	for time.Now().Before(deadline) {
		if len(done) > 0 {
			t.Fatalf("finished without waiting on the admin-roster lock: %+v", <-done)
		}
		if rosterWaiters(t) >= want {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatalf("fewer than %d backends waiting on the admin-roster lock within 15s", want)
}

// deriveOIDC runs one sign-in derivation under a deadline.
func deriveOIDC(t *testing.T, r *grouprole.Resolver, tenant, idp uuid.UUID, user string, groups ...string) (grouprole.DeriveResult, error) {
	t.Helper()
	ctx, cancel := context.WithTimeout(tenantCtx(t, tenant), 20*time.Second)
	defer cancel()
	return r.Derive(ctx, grouprole.DeriveInput{
		UserID: user, IDPConfigID: idp, Groups: groups, Source: grouprole.SourceOIDC,
	})
}

// #2273: a sign-in that changes no roles takes no lock, so concurrent ones
// finish while another transaction holds the admin-roster lock.
func TestDerive_NoChangeSkipsRosterLock_2273(t *testing.T) {
	requireAdminPool(t)
	tenant := seedTenant(t, "gr-nolock")
	idp := seedIDPConfig(t, tenant, "nolock-idp")
	seedMapping(t, tenant, idp, "Viewers", "viewer")
	seedMapping(t, tenant, idp, "Admins", "admin")
	r := grouprole.NewResolver(appPool)
	// A lock wait would fail the sign-in long before the test's deadline.
	r.SetSignInLockWait(100 * time.Millisecond)
	cases := map[string][]string{
		seedMember(t, tenant, "active"): {"Viewers"},
		seedMember(t, tenant, "active"): {"Admins", "Viewers"},
		seedMember(t, tenant, "active"): nil,
		seedMember(t, tenant, "active"): {"Unmapped"},
	}
	for u, groups := range cases {
		if _, err := deriveOIDC(t, r, tenant, idp, u, groups...); err != nil {
			t.Fatalf("seed derive: %v", err)
		}
	}

	release := holdRosterLock(t, tenant)
	defer release()

	errs := make(chan error, len(cases))
	for u, groups := range cases {
		go func() {
			res, err := deriveOIDC(t, r, tenant, idp, u, groups...)
			if err == nil && len(res.Granted)+len(res.Revoked) != 0 {
				err = fmt.Errorf("granted=%v revoked=%v, want no change", res.Granted, res.Revoked)
			}
			errs <- err
		}()
	}
	for range cases {
		if err := <-errs; err != nil {
			t.Fatalf("sign-in with no change: %v", err)
		}
	}
}

// #3512: a grant and a revoke that cannot remove an admin wait their turn too.
func TestDerive_EveryChangeTakesRosterLock_3512(t *testing.T) {
	requireAdminPool(t)
	for name, tc := range map[string]struct {
		before, after []string
		want          map[string]string
	}{
		"grant":            {nil, []string{"Viewers"}, map[string]string{"viewer": "group-derived"}},
		"non-admin revoke": {[]string{"Viewers"}, nil, map[string]string{}},
	} {
		for _, source := range []grouprole.Source{grouprole.SourceOIDC, grouprole.SourceSCIM} {
			t.Run(name+" "+string(source), func(t *testing.T) {
				tenant := seedTenant(t, "gr-turns")
				seedMapping(t, tenant, uuid.Nil, "Viewers", "viewer")
				r := grouprole.NewResolver(appPool)
				user := seedMember(t, tenant, "active")
				derive := func(groups []string) error {
					_, err := r.Derive(tenantCtx(t, tenant), grouprole.DeriveInput{
						UserID: user, Groups: groups, Source: source,
					})
					return err
				}
				if err := derive(tc.before); err != nil {
					t.Fatalf("seed derive: %v", err)
				}
				release := holdRosterLock(t, tenant)
				done := make(chan error, 1)
				go func() { done <- derive(tc.after) }()
				waitRosterWaiters(t, 1, done)
				release()
				if err := <-done; err != nil {
					t.Fatalf("derive: %v", err)
				}
				if got := rolesFor(t, tenant, user); !maps.Equal(got, tc.want) {
					t.Fatalf("roles = %v, want %v", got, tc.want)
				}
			})
		}
	}
}

// changeBeforeTurn starts a sign-in that has a grant to make, waits until it
// is queued on the admin-roster lock, applies change in the transaction that
// holds the lock, commits, and returns the sign-in's outcome.
func changeBeforeTurn(t *testing.T, tenant, idp uuid.UUID, user string, groups []string, change func(context.Context, pgx.Tx) error) (grouprole.DeriveResult, error) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	tx, err := adminPool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin holder: %v", err)
	}
	defer func() { _ = tx.Rollback(context.Background()) }()
	if _, err := tx.Exec(ctx, `SELECT id FROM tenants WHERE id = $1 FOR NO KEY UPDATE`, tenant); err != nil {
		t.Fatalf("hold roster lock: %v", err)
	}
	r := grouprole.NewResolver(appPool)
	r.SetSignInLockWait(15 * time.Second)
	type outcome struct {
		res grouprole.DeriveResult
		err error
	}
	done := make(chan outcome, 1)
	go func() {
		res, err := deriveOIDC(t, r, tenant, idp, user, groups...)
		done <- outcome{res, err}
	}()
	waitRosterWaiters(t, 1, done)
	if err := change(ctx, tx); err != nil {
		t.Fatalf("change under lock: %v", err)
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatalf("commit holder: %v", err)
	}
	o := <-done
	return o.res, o.err
}

func auditRows(t *testing.T, tenant uuid.UUID) int {
	t.Helper()
	var n int
	if err := adminPool.QueryRow(context.Background(),
		`SELECT count(*) FROM group_role_audit_log WHERE tenant_id = $1`, tenant).Scan(&n); err != nil {
		t.Fatalf("count audit rows: %v", err)
	}
	return n
}

// #3512: the plan comes from what is read under the lock, so a role this source
// came to derive before the sign-in's turn is not granted or recorded again.
func TestDerive_PlansFromReadUnderLock_3512(t *testing.T) {
	requireAdminPool(t)
	tenant := seedTenant(t, "gr-reread")
	idp := seedIDPConfig(t, tenant, "reread-idp")
	seedMapping(t, tenant, idp, "Viewers", "viewer")
	user := seedMember(t, tenant, "active")

	res, err := changeBeforeTurn(t, tenant, idp, user, []string{"Viewers"}, func(ctx context.Context, tx pgx.Tx) error {
		if _, err := tx.Exec(ctx,
			`INSERT INTO user_roles (tenant_id, user_id, role, granted_by, origin)
			 VALUES ($1, $2, 'viewer', 'group:oidc', 'group-derived')`, tenant, user); err != nil {
			return err
		}
		_, err := tx.Exec(ctx,
			`INSERT INTO user_role_group_sources (tenant_id, user_id, role, idp_config_id)
			 VALUES ($1, $2, 'viewer', $3)`, tenant, user, idp)
		return err
	})
	if err != nil {
		t.Fatalf("derive: %v", err)
	}
	if len(res.Granted) != 0 || auditRows(t, tenant) != 0 {
		t.Fatalf("granted=%v audit rows=%d, want nothing", res.Granted, auditRows(t, tenant))
	}
}

// #3512: so does the role set the mappings resolve to.
func TestDerive_ResolvesMappingsUnderLock_3512(t *testing.T) {
	requireAdminPool(t)
	for name, del := range map[string]string{
		"mapping removed":    `DELETE FROM oidc_idp_group_mappings WHERE tenant_id = $1 AND idp_config_id = $2`,
		"sso config deleted": `DELETE FROM oidc_idp_configs WHERE tenant_id = $1 AND id = $2`,
	} {
		t.Run(name, func(t *testing.T) {
			tenant := seedTenant(t, "gr-unmapped")
			idp := seedIDPConfig(t, tenant, "unmapped-idp")
			seedMapping(t, tenant, idp, "Viewers", "viewer")
			user := seedMember(t, tenant, "active")

			res, err := changeBeforeTurn(t, tenant, idp, user, []string{"Viewers"}, func(ctx context.Context, tx pgx.Tx) error {
				_, err := tx.Exec(ctx, del, tenant, idp)
				return err
			})
			if err != nil {
				t.Fatalf("derive: %v", err)
			}
			if len(res.Granted) != 0 || len(rolesFor(t, tenant, user)) != 0 {
				t.Fatalf("granted=%v roles=%v, want none", res.Granted, rolesFor(t, tenant, user))
			}
		})
	}
}

// #3512: the account is checked under the lock, and one that may not sign in
// gets no roles.
func TestDerive_ChecksAccountUnderLock_3512(t *testing.T) {
	requireAdminPool(t)
	for name, disable := range map[string]string{
		"membership revoked": `UPDATE users SET status = 'disabled' WHERE tenant_id = $1 AND id = $2`,
		"deprovisioned":      `UPDATE users SET active = false WHERE tenant_id = $1 AND id = $2`,
	} {
		t.Run(name, func(t *testing.T) {
			tenant := seedTenant(t, "gr-disabled")
			idp := seedIDPConfig(t, tenant, "disabled-idp")
			seedMapping(t, tenant, idp, "Viewers", "viewer")
			user := seedMember(t, tenant, "active")

			_, err := changeBeforeTurn(t, tenant, idp, user, []string{"Viewers"}, func(ctx context.Context, tx pgx.Tx) error {
				_, err := tx.Exec(ctx, disable, tenant, user)
				return err
			})
			if !errors.Is(err, users.ErrSignInNotAllowed) {
				t.Fatalf("err = %v, want ErrSignInNotAllowed", err)
			}
			if got := rolesFor(t, tenant, user); len(got) != 0 || auditRows(t, tenant) != 0 {
				t.Fatalf("roles=%v audit rows=%d, want nothing", got, auditRows(t, tenant))
			}
		})
	}
}

// #3512: a sign-in waits a limited time for its turn and writes nothing when
// the limit passes.
func TestDerive_SignInWaitIsLimited_3512(t *testing.T) {
	requireAdminPool(t)
	tenant := seedTenant(t, "gr-limit")
	seedMapping(t, tenant, uuid.Nil, "Viewers", "viewer")
	r := grouprole.NewResolver(appPool)
	r.SetSignInLockWait(200 * time.Millisecond)
	user := seedMember(t, tenant, "active")

	release := holdRosterLock(t, tenant)
	defer release()

	_, err := deriveOIDC(t, r, tenant, uuid.Nil, user, "Viewers")
	if !errors.Is(err, users.ErrRosterBusy) {
		t.Fatalf("err = %v, want ErrRosterBusy", err)
	}
	if got := rolesFor(t, tenant, user); len(got) != 0 || auditRows(t, tenant) != 0 {
		t.Fatalf("roles=%v audit rows=%d, want nothing", got, auditRows(t, tenant))
	}
}

// #3512: a lock_timeout set on the database or role, shorter than the sign-in
// limit, gets the same refusal.
func TestDerive_SignInLockTimeoutIsBusy_3512(t *testing.T) {
	requireAdminPool(t)
	tenant := seedTenant(t, "gr-locktimeout")
	seedMapping(t, tenant, uuid.Nil, "Viewers", "viewer")
	user := seedMember(t, tenant, "active")
	cfg, err := pgxpool.ParseConfig(os.Getenv("DATABASE_URL_APP"))
	if err != nil {
		t.Fatalf("parse config: %v", err)
	}
	cfg.ConnConfig.RuntimeParams["lock_timeout"] = "200"
	pool, err := pgxpool.NewWithConfig(context.Background(), cfg)
	if err != nil {
		t.Fatalf("pool: %v", err)
	}
	defer pool.Close()
	r := grouprole.NewResolver(pool)
	r.SetSignInLockWait(15 * time.Second)

	release := holdRosterLock(t, tenant)
	defer release()

	_, err = deriveOIDC(t, r, tenant, uuid.Nil, user, "Viewers")
	if !errors.Is(err, users.ErrRosterBusy) {
		t.Fatalf("err = %v, want ErrRosterBusy", err)
	}
	if got := rolesFor(t, tenant, user); len(got) != 0 {
		t.Fatalf("roles = %v, want none", got)
	}
}

// backendBlockedBy waits until a backend is blocked by pid and returns it.
func backendBlockedBy[T any](ctx context.Context, t *testing.T, pid int, done <-chan T) int {
	t.Helper()
	for {
		if len(done) > 0 {
			t.Fatalf("finished without waiting: %+v", <-done)
		}
		var blocked int
		if err := adminPool.QueryRow(ctx,
			`SELECT coalesce(min(pid), 0) FROM pg_stat_activity WHERE $1 = ANY(pg_blocking_pids(pid))`,
			pid).Scan(&blocked); err != nil {
			t.Fatalf("wait for a backend blocked by %d: %v", pid, err)
		}
		if blocked != 0 {
			return blocked
		}
		time.Sleep(10 * time.Millisecond)
	}
}

// #3512: the limit is on the whole wait, not on each step of it. The sign-in
// queues behind a second waiter, which gets the lock partway through the
// sign-in's limit and keeps it.
func TestDerive_SignInWaitLimitCoversTheWholeQueue_3512(t *testing.T) {
	requireAdminPool(t)
	const limit = 2 * time.Second
	tenant := seedTenant(t, "gr-queue")
	seedMapping(t, tenant, uuid.Nil, "Viewers", "viewer")
	r := grouprole.NewResolver(appPool)
	r.SetSignInLockWait(limit)
	user := seedMember(t, tenant, "active")
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()

	lockTx := func() (pgx.Tx, int) {
		tx, err := adminPool.Begin(ctx)
		if err != nil {
			t.Fatalf("begin: %v", err)
		}
		var pid int
		if err := tx.QueryRow(ctx, `SELECT pg_backend_pid()`).Scan(&pid); err != nil {
			t.Fatalf("backend pid: %v", err)
		}
		return tx, pid
	}
	const lock = `SELECT id FROM tenants WHERE id = $1 FOR NO KEY UPDATE`
	holder, holderPID := lockTx()
	defer func() { _ = holder.Rollback(context.Background()) }()
	if _, err := holder.Exec(ctx, lock, tenant); err != nil {
		t.Fatalf("hold roster lock: %v", err)
	}
	second, _ := lockTx()
	secondGot := make(chan error, 1)
	secondDone := false
	go func() {
		_, err := second.Exec(ctx, lock, tenant)
		secondGot <- err
	}()
	defer func() {
		if !secondDone {
			cancel()
			<-secondGot
		}
		_ = second.Rollback(context.Background())
	}()
	secondPID := backendBlockedBy(ctx, t, holderPID, secondGot)

	done := make(chan error, 1)
	start := time.Now()
	go func() {
		_, err := deriveOIDC(t, r, tenant, uuid.Nil, user, "Viewers")
		done <- err
	}()
	signInPID := backendBlockedBy(ctx, t, secondPID, done)
	for waited := false; !waited; {
		if len(done) > 0 {
			t.Fatalf("sign-in finished early: %v", <-done)
		}
		if err := adminPool.QueryRow(ctx,
			`SELECT clock_timestamp() - query_start > $2 * interval '1 millisecond'
			   FROM pg_stat_activity WHERE pid = $1`,
			signInPID, (limit * 7 / 10).Milliseconds()).Scan(&waited); err != nil {
			t.Fatalf("poll pg_stat_activity: %v", err)
		}
		time.Sleep(10 * time.Millisecond)
	}
	if err := holder.Rollback(ctx); err != nil {
		t.Fatalf("release holder: %v", err)
	}
	if err := <-secondGot; err != nil {
		t.Fatalf("second waiter: %v", err)
	}
	secondDone = true

	if err := <-done; !errors.Is(err, users.ErrRosterBusy) {
		t.Fatalf("err = %v, want ErrRosterBusy", err)
	}
	// A limit that started again at the second wait would end at 3.4s at the
	// earliest: the 1.4s before the release, then a whole limit.
	if got := time.Since(start); got > limit*16/10 {
		t.Fatalf("sign-in waited %v, limit %v", got, limit)
	}
}

// #3512: the limit is for sign-ins. A SCIM re-derivation waits past it.
func TestDerive_SCIMWaitIsNotLimited_3512(t *testing.T) {
	requireAdminPool(t)
	tenant := seedTenant(t, "gr-scimwait")
	seedMapping(t, tenant, uuid.Nil, "Viewers", "viewer")
	r := grouprole.NewResolver(appPool)
	r.SetSignInLockWait(50 * time.Millisecond)
	user := seedMember(t, tenant, "active")

	release := holdRosterLock(t, tenant)
	defer release()

	done := make(chan error, 1)
	go func() {
		_, err := r.Derive(tenantCtx(t, tenant), grouprole.DeriveInput{
			UserID: user, Groups: []string{"Viewers"}, Source: grouprole.SourceSCIM,
		})
		done <- err
	}()
	// Wait until the database says the re-derivation has been blocked for
	// well past the sign-in limit.
	deadline := time.Now().Add(15 * time.Second)
	for waited := false; !waited; {
		if len(done) > 0 {
			t.Fatalf("SCIM re-derivation did not keep waiting: %v", <-done)
		}
		if time.Now().After(deadline) {
			t.Fatalf("SCIM re-derivation not seen waiting within 15s")
		}
		if err := appPool.QueryRow(context.Background(),
			`SELECT EXISTS (SELECT 1 FROM pg_stat_activity
			  WHERE wait_event_type = 'Lock' AND query ILIKE '%FOR NO KEY UPDATE%'
			    AND pid <> pg_backend_pid() AND now() - query_start > interval '500 milliseconds')`,
		).Scan(&waited); err != nil {
			t.Fatalf("poll pg_stat_activity: %v", err)
		}
		time.Sleep(10 * time.Millisecond)
	}
	release()
	if err := <-done; err != nil {
		t.Fatalf("derive: %v", err)
	}
}

// #2273: the lock is still taken when the plan revokes admin, and the
// last-admin guard still holds when the tenant's only two admins lose their
// admin group at the same time. Both logins queue on the roster lock; when
// it is released exactly one revoke runs and the other is suppressed.
func TestDerive_ConcurrentAdminRevokesKeepOneAdmin_2273(t *testing.T) {
	requireAdminPool(t)
	tenant := seedTenant(t, "gr-twoadmin-race")
	idp := seedIDPConfig(t, tenant, "race-idp")
	seedMapping(t, tenant, idp, "Admins", "admin")
	r := grouprole.NewResolver(appPool)
	userA := seedMember(t, tenant, "active")
	userB := seedMember(t, tenant, "active")
	for _, u := range []string{userA, userB} {
		if _, err := r.Derive(tenantCtx(t, tenant), grouprole.DeriveInput{
			UserID: u, IDPConfigID: idp, Groups: []string{"Admins"}, Source: grouprole.SourceOIDC,
		}); err != nil {
			t.Fatalf("seed admin %s: %v", u, err)
		}
	}

	release := holdRosterLock(t, tenant)
	type outcome struct {
		res grouprole.DeriveResult
		err error
	}
	out := make(chan outcome, 2)
	for _, u := range []string{userA, userB} {
		go func(u string) {
			res, err := r.Derive(tenantCtx(t, tenant), grouprole.DeriveInput{
				UserID: u, IDPConfigID: idp, Groups: nil, Source: grouprole.SourceOIDC,
			})
			out <- outcome{res, err}
		}(u)
	}
	// Both admin-revoking logins must be queued on the roster lock.
	waitRosterWaiters(t, 2, out)
	release()

	revoked, suppressed := 0, 0
	for range 2 {
		o := <-out
		if o.err != nil {
			t.Fatalf("derive: %v", o.err)
		}
		revoked += len(o.res.Revoked)
		suppressed += len(o.res.SuppressedRevokes)
	}
	if revoked != 1 || suppressed != 1 {
		t.Fatalf("revoked=%d suppressed=%d, want 1 and 1", revoked, suppressed)
	}
	var admins int
	if err := adminPool.QueryRow(context.Background(),
		`SELECT count(*) FROM user_roles WHERE tenant_id = $1 AND role = 'admin'`, tenant).Scan(&admins); err != nil {
		t.Fatalf("count admins: %v", err)
	}
	if admins != 1 {
		t.Fatalf("tenant has %d admins after two concurrent revokes, want 1", admins)
	}
}
