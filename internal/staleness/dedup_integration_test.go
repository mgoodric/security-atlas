//go:build integration

// #3306: one alert per person per stale episode, one summary on the first run,
// one digest per week. The clock is pinned and the freshness read model is
// written directly, so no case depends on when the test runs.

package staleness_test

import (
	"context"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"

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
	store := staleness.NewStore(r.app, freshness.NewStore(r.app))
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
			store := staleness.NewStore(app, freshness.NewStore(app))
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
