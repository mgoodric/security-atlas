package eval

import (
	"reflect"
	"testing"
	"time"
)

func TestExplainedRecords_FailuresFirstThenNewestAndCapped(t *testing.T) {
	t.Parallel()

	now := time.Date(2026, 1, 10, 0, 0, 0, 0, time.UTC)
	rec := func(id, result string, daysOld int) inWindowRecord {
		return inWindowRecord{id: id, result: result, observedAt: now.AddDate(0, 0, -daysOld)}
	}
	got, total := explainedRecords([]inWindowRecord{
		rec("new-pass", ResultPass, 1), rec("old-fail", ResultFail, 9),
		rec("inc", ResultInconclusive, 2), rec("new-fail", ResultFail, 3),
	}, 3)
	var ids []string
	for _, r := range got {
		ids = append(ids, r.ID)
	}
	if want := []string{"new-fail", "old-fail", "inc"}; !reflect.DeepEqual(ids, want) || total != 4 {
		t.Errorf("ids = %v total = %d; want %v, 4", ids, total, want)
	}
}

func TestUsedRecordsAndMissingKinds(t *testing.T) {
	t.Parallel()

	records := []inWindowRecord{{id: "a", kind: "k.a"}, {id: "b", kind: "k.b"}}
	queries := []evidenceQueryManifest{{EvidenceKind: "k.a"}, {EvidenceKind: "k.c"}, {EvidenceKind: "k.c"}}

	if got := usedRecords(queries, records); len(got) != 1 || got[0].id != "a" {
		t.Errorf("used = %+v; want only the record of a declared kind", got)
	}
	if got := usedRecords(nil, records); len(got) != 2 {
		t.Errorf("no queries: used = %+v; want every record", got)
	}
	if got := usedRecords([]evidenceQueryManifest{{}}, records); len(got) != 2 {
		t.Errorf("kindless query: used = %+v; want every record", got)
	}
	if got := missingKinds(queries, records); !reflect.DeepEqual(got, []string{"k.c"}) {
		t.Errorf("missing = %v; want [k.c]", got)
	}
}
