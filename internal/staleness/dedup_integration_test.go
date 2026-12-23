//go:build integration

// #3306: one alert per person per stale episode, one summary on the first run,
// one digest per week. The clock is pinned and the freshness read model is
// written directly, so no case depends on when the test runs.

package staleness_test

import (
	"context"
	"errors"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/mgoodric/security-atlas/internal/db/advisorylock"
	"github.com/mgoodric/security-atlas/internal/dbtest"
	"github.com/mgoodric/security-atlas/internal/freshness"
	"github.com/mgoodric/security-atlas/internal/staleness"
)

// monday is 2026-06-01, 10:00 UTC: just past a digest rollover.
var monday = time.Date(2026, 6, 1, 10, 0, 0, 0, time.UTC)

type freshState int

const (
	stateFresh freshState = iota
	stateStale
	stateNeverHadEvidence
)

func setFreshness(t *testing.T, admin *pgxpool.Pool, tenant string, ctrl uuid.UUID, st freshState) {
	t.Helper()
	var validUntil *time.Time
	switch st {
	case stateFresh:
		v := time.Date(2100, 1, 1, 0, 0, 0, 0, time.UTC)
		validUntil = &v
	case stateStale:
		v := time.Date(2020, 1, 1, 0, 0, 0, 0, time.UTC)
		validUntil = &v
	}
	if _, err := admin.Exec(context.Background(), `
		INSERT INTO evidence_freshness
			(id, tenant_id, control_id, latest_observed_at, valid_until, is_stale, evidence_count, refreshed_at)
		VALUES ($1, $2, $3, $4, $4, $5, $6, now())
		ON CONFLICT (tenant_id, control_id) DO UPDATE
		SET latest_observed_at = EXCLUDED.latest_observed_at, valid_until = EXCLUDED.valid_until,
		    is_stale = EXCLUDED.is_stale, evidence_count = EXCLUDED.evidence_count
	`, uuid.New(), tenant, ctrl, validUntil, st != stateFresh, map[bool]int{true: 1, false: 0}[validUntil != nil]); err != nil {
		t.Fatalf("set freshness: %v", err)
	}
}

type rig struct {
	t      *testing.T
	admin  *pgxpool.Pool
	app    *pgxpool.Pool
	tenant string
	user   uuid.UUID
	now    time.Time
}

func newRig(t *testing.T) *rig {
	t.Helper()
	admin := dbtest.NewMigratePool(t)
	tenant := freshTenant(t, admin)
	return &rig{t: t, admin: admin, app: dbtest.NewAppPool(t), tenant: tenant,
		user: seedUser(t, admin, tenant), now: monday}
}

func (r *rig) control(st freshState) uuid.UUID {
	r.t.Helper()
	id := seedControl(r.t, r.admin, r.tenant, "weekly")
	setFreshness(r.t, r.admin, r.tenant, id, st)
	return id
}

func (r *rig) set(ctrl uuid.UUID, st freshState) { setFreshness(r.t, r.admin, r.tenant, ctrl, st) }

// sweep runs one rollup on a NEW Store, as a restarted process would.
func (r *rig) sweep() staleness.TenantReport {
	r.t.Helper()
	store := staleness.NewStore(r.app)
	now := r.now
	store.SetClock(func() time.Time { return now })
	rep, err := store.RollupTenant(ctxFor(r.t, r.tenant))
	if err != nil {
		r.t.Fatalf("RollupTenant: %v", err)
	}
	return rep
}

// counts returns (alerts, digests) held by one user.
func (r *rig) counts(user uuid.UUID) (int, int) {
	r.t.Helper()
	var alerts, digests int
	for _, n := range listNotifications(r.t, r.admin, r.tenant, user) {
		switch n.Payload["subtype"] {
		case "alert":
			alerts++
		case "digest":
			digests++
		}
	}
	return alerts, digests
}

func (r *rig) want(step string, alerts, digests int) {
	r.t.Helper()
	if a, d := r.counts(r.user); a != alerts || d != digests {
		r.t.Fatalf("%s: got %d alerts + %d digests, want %d + %d", step, a, d, alerts, digests)
	}
}

func TestAlert_OncePerStaleEpisode(t *testing.T) {
	r := newRig(t)
	ctrl := r.control(stateFresh)
	r.sweep()
	r.want("first run, nothing stale", 0, 0)

	r.set(ctrl, stateStale)
	for i := 0; i < 8; i++ { // two days of 6-hour windows
		r.now = r.now.Add(6 * time.Hour)
		r.sweep()
	}
	r.want("stale across windows", 1, 0)

	// Newer evidence that is still stale is not "fresh again".
	if _, err := r.admin.Exec(context.Background(),
		`UPDATE evidence_freshness SET valid_until = '2021-01-01', latest_observed_at = '2020-12-01' WHERE tenant_id = $1`,
		r.tenant); err != nil {
		t.Fatal(err)
	}
	r.sweep()
	r.want("still stale", 1, 0)

	r.set(ctrl, stateFresh)
	r.sweep()
	r.set(ctrl, stateStale)
	r.sweep()
	r.sweep()
	r.want("stale, fresh, stale", 2, 0)
}

func TestAlert_NeverHadEvidenceIsDigestOnly(t *testing.T) {
	r := newRig(t)
	ctrl := r.control(stateNeverHadEvidence)
	r.sweep()
	r.now = r.now.AddDate(0, 0, 7)
	rep := r.sweep()
	r.want("never had evidence", 0, 2)
	if rep.StaleControls != 1 {
		t.Errorf("StaleControls = %d, want 1 (counted in the digest)", rep.StaleControls)
	}

	// Evidence that arrives already old does alert.
	r.set(ctrl, stateStale)
	r.sweep()
	r.want("first evidence, already stale", 1, 2)
}

func TestFirstRun_OneSummaryPerPerson(t *testing.T) {
	r := newRig(t)
	second := seedUser(t, r.admin, r.tenant)
	for i := 0; i < 25; i++ {
		r.control(stateStale)
	}
	r.sweep()
	r.sweep()
	for _, u := range []uuid.UUID{r.user, second} {
		if a, d := r.counts(u); a != 0 || d != 1 {
			t.Fatalf("first run: user got %d alerts + %d digests, want 0 + 1", a, d)
		}
	}

	// A control that goes stale after the first run alerts as usual.
	r.control(stateStale)
	r.sweep()
	r.want("after first run", 1, 1)

	// A user who joins later gets the summary, not the backlog.
	late := seedUser(t, r.admin, r.tenant)
	r.sweep()
	if a, d := r.counts(late); a != 0 || d != 1 {
		t.Fatalf("late joiner got %d alerts + %d digests, want 0 + 1", a, d)
	}
}

func TestFirstRun_WaitsForFreshnessReadModel(t *testing.T) {
	r := newRig(t)
	r.sweep() // read model empty: not a run
	for i := 0; i < 3; i++ {
		r.control(stateStale)
	}
	r.sweep()
	r.want("first populated run", 0, 1)
}

// Controls exist but no refresh has ever run: still not a run.
func TestFirstRun_WaitsForReadModelWhenControlsExist(t *testing.T) {
	r := newRig(t)
	ctrl := seedControl(t, r.admin, r.tenant, "weekly")
	r.sweep()
	r.want("never refreshed", 0, 0)
	if rows := r.freshnessRows(); len(rows) != 0 {
		t.Fatalf("freshness read = %d rows before any refresh, want 0", len(rows))
	}
	r.set(ctrl, stateStale)
	r.sweep()
	r.want("first populated run", 0, 1)
}

// #3321: between an upload and the next refresh the new version has no row. The
// digest counts it; the alert waits for the sweep that can see its evidence.
func TestUploadWindow_NewVersionWithoutARowStaysListed(t *testing.T) {
	r := newRig(t)
	ctrl := r.control(stateFresh)
	r.sweep()
	r.want("fresh v1", 0, 0)

	next := r.newVersion(ctrl) // no refresh from here on
	rep := r.sweep()
	r.want("uploaded, not refreshed", 0, 0)
	if rep.StaleControls != 1 {
		t.Errorf("StaleControls = %d, want 1", rep.StaleControls)
	}

	r.now = r.now.AddDate(0, 0, 7)
	r.sweep()
	r.want("digest in the window", 0, 1)
	r.wantDigestStale(1)

	r.set(next, stateNeverHadEvidence) // the refresh
	r.sweep()
	r.want("refreshed", 1, 1)
}

// A first run's summary covers a version with no row, so it does not alert
// later as if it were news.
func TestFirstRun_VersionWithoutARowIsNotAlertedLater(t *testing.T) {
	r := newRig(t)
	ctrl := r.control(stateStale)
	next := r.newVersion(ctrl)
	r.sweep()
	r.want("first run", 0, 1)

	r.set(next, stateNeverHadEvidence)
	r.sweep()
	r.want("refreshed", 0, 1)
}

// The dashboard panel the digest links to counts what the digest counts.
func TestDigest_CountMatchesFreshnessRead(t *testing.T) {
	r := newRig(t)
	uploaded := r.control(stateStale) // superseded below, stale row left behind
	r.control(stateStale)
	r.control(stateFresh)
	seedControl(t, r.admin, r.tenant, "weekly") // imported, not yet refreshed
	r.newVersion(uploaded)

	rep := r.sweep()
	stale := 0
	rows := r.freshnessRows()
	for _, cf := range rows {
		if cf.IsStale {
			stale++
		}
		if cf.FreshnessClass != "weekly" {
			t.Errorf("FreshnessClass = %q, want weekly", cf.FreshnessClass)
		}
	}
	if len(rows) != 4 || stale != 3 || rep.StaleControls != 3 {
		t.Fatalf("read = %d rows, %d stale, digest = %d stale; want 4, 3, 3", len(rows), stale, rep.StaleControls)
	}
	r.wantDigestStale(3)
}

// controls.freshness_class is nullable.
func TestRollup_ControlWithNoClass(t *testing.T) {
	r := newRig(t)
	ctrl := seedControl(t, r.admin, r.tenant, "")
	r.set(ctrl, stateStale)
	seedControl(t, r.admin, r.tenant, "") // no read-model row
	if rep := r.sweep(); rep.StaleControls != 2 {
		t.Errorf("StaleControls = %d, want 2", rep.StaleControls)
	}
}

// routedControl is a control whose evidence is matched by a routed kind: the
// record names no control, so a new version has it from the moment of upload.
func (r *rig) routedControl() uuid.UUID {
	r.t.Helper()
	const kind = "github.repo_protection.v2"
	ctrl := seedControl(r.t, r.admin, r.tenant, "weekly")
	bg := context.Background()
	if _, err := r.admin.Exec(bg,
		`UPDATE controls SET evidence_queries = jsonb_build_array(jsonb_build_object('evidence_kind', $2::text)) WHERE id = $1`,
		ctrl, kind); err != nil {
		r.t.Fatalf("declare kind: %v", err)
	}
	if _, err := r.admin.Exec(bg, `
		INSERT INTO evidence_records
			(id, tenant_id, evidence_kind, observed_at, ingested_at, provenance, result, payload, hash, control_ref)
		VALUES ($1, $2, $3, now(), now(), '{}'::jsonb, 'pass', '{}'::jsonb, $4, 'scf:CHG-02')
	`, uuid.New(), r.tenant, kind, "hash-3321-"+uuid.NewString()[:8]); err != nil {
		r.t.Fatalf("seed routed evidence: %v", err)
	}
	return ctrl
}

// scheduler runs on the rig's clock, so no digest week rolls over mid-test.
func (r *rig) scheduler() *staleness.Scheduler {
	s := staleness.New(r.admin, r.app, nil)
	now := r.now
	s.SetClock(func() time.Time { return now })
	return s
}

func (r *rig) scheduledSweep(s *staleness.Scheduler) staleness.SweepReport {
	r.t.Helper()
	rep, err := s.SweepOnce(context.Background())
	if err != nil {
		r.t.Fatalf("SweepOnce: %v", err)
	}
	return rep
}

// The sweep refreshes before it rolls up, so a new version that already has its
// evidence is not reported stale.
func TestScheduler_NewVersionWithRoutedEvidenceDoesNotAlert(t *testing.T) {
	r := newRig(t)
	ctrl := r.routedControl()
	refreshFreshness(t, r.app, ctxFor(t, r.tenant)) // the daily sweep has run
	sched := r.scheduler()
	r.scheduledSweep(sched)
	r.want("fresh v1", 0, 0)

	r.newVersion(ctrl)
	r.scheduledSweep(sched)
	r.want("v2 uploaded", 0, 0)
}

// The refresh still lets a version that lost its evidence alert.
func TestScheduler_NewVersionThatLostItsEvidenceAlerts(t *testing.T) {
	r := newRig(t)
	ctrl := seedControl(t, r.admin, r.tenant, "weekly")
	seedEvidence(t, r.admin, r.tenant, ctrl, time.Now().UTC().Add(-24*time.Hour))
	sched := r.scheduler()
	r.scheduledSweep(sched)

	r.newVersion(ctrl)
	r.scheduledSweep(sched)
	r.want("v2 lost the evidence", 1, 0)
}

// Without a refresh the read model cannot be trusted: no rollup, no alert.
func TestScheduler_RefreshFailureSendsNothing(t *testing.T) {
	r := newRig(t)
	ctrl := r.routedControl()
	refreshFreshness(t, r.app, ctxFor(t, r.tenant)) // the daily sweep has run
	sched := r.scheduler()
	r.scheduledSweep(sched)

	r.newVersion(ctrl)
	sched.SetRefresh(func(context.Context) error { return errors.New("refresh down") })
	if rep := r.scheduledSweep(sched); rep.TenantFailures == 0 || rep.TenantsSwept != 0 {
		t.Errorf("report = %+v, want every tenant failed and none swept", rep)
	}
	r.want("refresh failed", 0, 0)
}

func (r *rig) freshnessRows() []freshness.ControlFreshness {
	r.t.Helper()
	rows, err := freshness.NewStore(r.app).List(ctxFor(r.t, r.tenant))
	if err != nil {
		r.t.Fatalf("freshness List: %v", err)
	}
	return rows
}

// wantDigestStale checks stale_count on the newest digest.
func (r *rig) wantDigestStale(want int) {
	r.t.Helper()
	got := -1
	for _, n := range listNotifications(r.t, r.admin, r.tenant, r.user) {
		if n.Payload["subtype"] == "digest" {
			c, _ := n.Payload["stale_count"].(float64)
			got = int(c)
		}
	}
	if got != want {
		r.t.Fatalf("digest stale_count = %d, want %d", got, want)
	}
}

func TestDigest_OncePerWeekAtAnyStartTime(t *testing.T) {
	r := newRig(t)
	r.control(stateStale)

	// Started on a Wednesday afternoon: this week's digest is still owed.
	r.now = time.Date(2026, 6, 3, 15, 17, 0, 0, time.UTC)
	r.sweep()
	r.want("started midweek", 0, 1)

	for _, now := range []time.Time{
		time.Date(2026, 6, 4, 0, 0, 0, 0, time.UTC),
		time.Date(2026, 6, 8, 8, 59, 0, 0, time.UTC),
	} {
		r.now = now
		r.sweep()
	}
	r.want("same digest week", 0, 1)

	r.now = time.Date(2026, 6, 8, 9, 0, 0, 0, time.UTC)
	r.sweep()
	r.want("next Monday 09:00", 0, 2)

	// Down over Monday morning: the first sweep afterwards sends it.
	r.now = time.Date(2026, 6, 15, 16, 40, 0, 0, time.UTC)
	r.sweep()
	r.sweep()
	r.want("after Monday downtime", 0, 3)
}

func TestDigest_QuietMondayStaysQuiet(t *testing.T) {
	r := newRig(t)
	ctrl := r.control(stateFresh)
	r.sweep()
	r.now = r.now.AddDate(0, 0, 2)
	r.set(ctrl, stateStale)
	r.sweep()
	r.want("stale on Wednesday", 1, 0)
}

func TestOptOut_ReturningUserGetsNoBacklog(t *testing.T) {
	r := newRig(t)
	ctrl := r.control(stateFresh)
	r.sweep()
	setInAppPref(t, r.admin, r.tenant, r.user, false)
	r.set(ctrl, stateStale)
	r.sweep()
	setInAppPref(t, r.admin, r.tenant, r.user, true)
	r.sweep()
	r.want("opted back in", 0, 0)
}

func TestReplicas_ConcurrentSweepsDoNotDuplicate(t *testing.T) {
	r := newRig(t)
	ctrls := []uuid.UUID{r.control(stateFresh), r.control(stateFresh), r.control(stateFresh)}
	r.sweep()
	for _, c := range ctrls {
		r.set(c, stateStale)
	}
	r.now = r.now.AddDate(0, 0, 7)

	ctx := ctxFor(t, r.tenant)
	var wg sync.WaitGroup
	errs := make(chan error, 4)
	for i := 0; i < 4; i++ {
		app := dbtest.NewAppPool(t) // one pool per replica
		now := r.now
		wg.Add(1)
		go func() {
			defer wg.Done()
			store := staleness.NewStore(app)
			store.SetClock(func() time.Time { return now })
			_, err := store.RollupTenant(ctx)
			errs <- err
		}()
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		if err != nil {
			t.Fatalf("concurrent RollupTenant: %v", err)
		}
	}
	r.want("four replicas", 3, 1)
}

// newVersion supersedes ctrl the way a re-upload does: a new id in the same
// bundle, with no evidence of its own.
func (r *rig) newVersion(ctrl uuid.UUID) uuid.UUID {
	r.t.Helper()
	id := uuid.New()
	bg := context.Background()
	tx, err := r.admin.Begin(bg)
	if err != nil {
		r.t.Fatal(err)
	}
	defer func() { _ = tx.Rollback(bg) }()
	// Born superseded, then swapped: one active version per bundle at all times.
	for _, stmt := range []string{
		`INSERT INTO controls (id, tenant_id, title, control_family, implementation_type,
			bundle_id, version, freshness_class, evidence_queries, applicability_expr, superseded_by)
		 SELECT $1, tenant_id, title, control_family, implementation_type,
			bundle_id, version + 1, freshness_class, evidence_queries, applicability_expr, id
		 FROM controls WHERE id = $2`,
		`UPDATE controls SET superseded_by = $1 WHERE id = $2`,
		`UPDATE controls SET superseded_by = NULL WHERE id = $1 AND id <> $2`,
	} {
		if _, err := tx.Exec(bg, stmt, id, ctrl); err != nil {
			r.t.Fatalf("new version: %v", err)
		}
	}
	if err := tx.Commit(bg); err != nil {
		r.t.Fatal(err)
	}
	return id
}

// Real evidence and real Refresh: the new version has no evidence, and the old
// one's row stays behind, never refreshed again.
func TestAlert_NewVersionThatLostItsEvidence(t *testing.T) {
	r := newRig(t)
	ctx := ctxFor(t, r.tenant)
	r.now = time.Now().UTC()
	ctrl := seedControl(t, r.admin, r.tenant, "weekly")
	seedEvidence(t, r.admin, r.tenant, ctrl, r.now.Add(-24*time.Hour))
	refreshFreshness(t, r.app, ctx)
	r.sweep()
	r.want("fresh v1", 0, 0)

	r.newVersion(ctrl)
	refreshFreshness(t, r.app, ctx)
	r.sweep()
	r.sweep()
	r.want("v2 lost the evidence", 1, 0)
}

func TestAlert_OneEpisodeAcrossVersions(t *testing.T) {
	r := newRig(t)
	ctrl := r.control(stateFresh)
	r.sweep()
	r.set(ctrl, stateStale)
	r.sweep()
	r.want("v1 stale", 1, 0)

	for i := 0; i < 3; i++ {
		ctrl = r.newVersion(ctrl)
		r.sweep() // not refreshed yet: the active version has no row
		r.set(ctrl, stateNeverHadEvidence)
		r.sweep()
	}
	r.want("three uploads", 1, 0)

	// The superseded versions keep their rows; only the active one counts.
	r.now = r.now.AddDate(0, 0, 7)
	r.sweep()
	r.want("next digest", 1, 1)
	r.wantDigestStale(1)

	r.set(ctrl, stateFresh)
	r.sweep()
	r.set(ctrl, stateStale)
	r.sweep()
	r.want("fresh again, then stale", 2, 1)
}

func TestAlert_NewVersionOfNeverEvidencedControlStaysQuiet(t *testing.T) {
	r := newRig(t)
	ctrl := r.control(stateNeverHadEvidence)
	r.sweep()
	r.set(r.newVersion(ctrl), stateNeverHadEvidence)
	r.sweep()
	r.want("no version ever had evidence", 0, 1)
}

func onePool(t *testing.T) *pgxpool.Pool {
	t.Helper()
	cfg := dbtest.NewAppPool(t).Config()
	cfg.MaxConns = 1
	cfg.MinConns = 0
	pool, err := pgxpool.NewWithConfig(context.Background(), cfg)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(pool.Close)
	return pool
}

func TestRollup_RunsOnAPoolOfOneConnection(t *testing.T) {
	r := newRig(t)
	r.control(stateStale)
	// The deadline only turns a self-wait into a failure instead of a hang.
	ctx, cancel := context.WithTimeout(ctxFor(t, r.tenant), 30*time.Second)
	defer cancel()
	rep, err := staleness.NewStore(onePool(t)).RollupTenant(ctx)
	if err != nil {
		t.Fatalf("RollupTenant: %v", err)
	}
	if rep.StaleControls != 1 {
		t.Errorf("StaleControls = %d, want 1", rep.StaleControls)
	}
}

// The race the lock is there for: a rollup must not act on a read taken before
// another replica's writes. The test holds the lock, waits until the rollup is
// queued on it, changes the control, then lets go.
func TestReplicas_FreshnessIsReadAfterTheLock(t *testing.T) {
	r := newRig(t)
	ctrl := r.control(stateFresh)
	r.sweep()
	r.set(ctrl, stateStale)

	bg := context.Background()
	holder, err := r.admin.Begin(bg)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = holder.Rollback(bg) }()
	if err := advisorylock.LockText(bg, holder, advisorylock.StalenessRollup, r.tenant); err != nil {
		t.Fatal(err)
	}

	ctx, cancel := context.WithTimeout(ctxFor(t, r.tenant), 30*time.Second)
	defer cancel()
	done := make(chan error, 1)
	go func() {
		_, err := staleness.NewStore(r.app).RollupTenant(ctx)
		done <- err
	}()

	for waiting := false; !waiting; {
		if err := r.admin.QueryRow(ctx, `
			SELECT EXISTS (SELECT 1 FROM pg_locks
			WHERE locktype = 'advisory' AND NOT granted
			  AND classid::int = $1 AND objid::bigint = (hashtext($2)::bigint & 4294967295))`,
			int32(advisorylock.StalenessRollup), r.tenant).Scan(&waiting); err != nil {
			t.Fatalf("rollup never queued on the lock: %v", err)
		}
		select {
		case err := <-done:
			t.Fatalf("rollup finished without the lock: %v", err)
		default:
		}
	}

	r.set(ctrl, stateFresh)
	if err := holder.Commit(bg); err != nil {
		t.Fatal(err)
	}
	if err := <-done; err != nil {
		t.Fatalf("RollupTenant: %v", err)
	}
	r.want("went fresh while the rollup waited", 0, 0)
}
