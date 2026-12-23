package needsattention

import (
	"slices"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgtype"

	"github.com/mgoodric/security-atlas/internal/db/dbx"
)

// #3231: an owned control that never had evidence is listed at once; one
// whose evidence lapsed still waits InconclusiveDays.
func TestControlItems_OwnedNeverEvidenced(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 3, 1, 12, 0, 0, 0, time.UTC)
	assigned := now.Add(-time.Minute)
	inconclusive, pass, na := dbx.EvidenceResultInconclusive, dbx.EvidenceResultPass, dbx.EvidenceResultNa
	noEvidence, stale := "no_evidence", "stale"
	ctl := func(result *dbx.EvidenceResult, seen bool, owned bool) dbx.ListActiveControlsWithStateRow {
		row := dbx.ListActiveControlsWithStateRow{
			ID:             pgtype.UUID{Bytes: uuid.New(), Valid: true},
			LifecycleState: dbx.ControlLifecycleStateActive,
			StateResult:    result,
			OwnerUserID:    pgtype.UUID{Bytes: uuid.New(), Valid: owned},
		}
		if result != nil {
			row.StateFreshnessStatus = &noEvidence
		}
		if seen {
			row.StateFreshnessStatus = &stale
			row.StateLastObservedAt = pgtype.Timestamptz{Time: now.AddDate(0, -6, 0), Valid: true}
		}
		return row
	}
	cases := []struct {
		name string
		row  dbx.ListActiveControlsWithStateRow
		want bool
	}{
		{"never evaluated", ctl(nil, false, true), true},
		{"evaluated, no evidence", ctl(&inconclusive, false, true), true},
		{"lapsed this week", ctl(&inconclusive, true, true), false},
		{"passing", ctl(&pass, true, true), false},
		{"not applicable", ctl(&na, false, true), false},
		{"no owner", ctl(&inconclusive, false, false), false},
	}
	for _, c := range cases {
		pending := map[uuid.UUID]OwnedUnevidenced{
			c.row.ID.Bytes: {ImplementationType: "automated", AssignedAt: assigned},
		}
		var got []Item
		for _, it := range ControlItems([]dbx.ListActiveControlsWithStateRow{c.row}, nil, nil, pending, now) {
			if it.Band == BandInconclusive {
				got = append(got, it)
			}
		}
		if (len(got) == 1) != c.want {
			t.Errorf("%s: items %+v; want listed=%v", c.name, got, c.want)
			continue
		}
		if c.want && (got[0].Action != "Check evidence source" || !got[0].Since.Equal(assigned)) {
			t.Errorf("%s: item %+v", c.name, got[0])
		}
	}
}

func TestFilterOwner(t *testing.T) {
	t.Parallel()
	items := []Item{{ID: "a", Owner: &Owner{UserID: "u1"}}, {ID: "b", Owner: &Owner{Role: "admin"}}, {ID: "c"}}
	if got := FilterOwner(items, "u1"); len(got) != 1 || got[0].ID != "a" {
		t.Fatalf("filtered = %+v", got)
	}
	if got := FilterOwner(items, ""); len(got) != 3 {
		t.Fatalf("no filter = %+v", got)
	}
}

// #3263: a control whose evaluation is failing is listed at once, dated from
// the first failure, and not also as inconclusive. A failing state still
// stands beside it.
func TestControlItems_EvaluationFailed(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 3, 1, 12, 0, 0, 0, time.UTC)
	since := now.Add(-time.Hour)
	reason := "timeout"
	for _, c := range []struct {
		result dbx.EvidenceResult
		want   []string
	}{
		{dbx.EvidenceResultPass, []string{BandEvaluationFailed}},
		{dbx.EvidenceResultFail, []string{BandFailing, BandEvaluationFailed}},
		{dbx.EvidenceResultInconclusive, []string{BandEvaluationFailed}},
	} {
		id := uuid.New()
		row := dbx.ListActiveControlsWithStateRow{
			ID:             pgtype.UUID{Bytes: id, Valid: true},
			LifecycleState: dbx.ControlLifecycleStateActive,
			StateResult:    &c.result,
			OwnerUserID:    pgtype.UUID{Bytes: uuid.New(), Valid: true},
			FailureReason:  &reason,
			FailureSince:   pgtype.Timestamptz{Time: since, Valid: true},
		}
		long := map[uuid.UUID]time.Time{id: now.AddDate(0, -1, 0)}
		items := ControlItems([]dbx.ListActiveControlsWithStateRow{row}, nil, long, nil, now)
		var bands []string
		for _, it := range items {
			bands = append(bands, it.Band)
			if it.Band == BandEvaluationFailed && (it.Since == nil || !it.Since.Equal(since) || it.Action != "Fix evaluation") {
				t.Errorf("%s: item %+v", c.result, it)
			}
		}
		if !slices.Equal(bands, c.want) {
			t.Errorf("%s: bands = %v; want %v", c.result, bands, c.want)
		}
	}
}
