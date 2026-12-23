package eval

import (
	"context"
	"time"

	"github.com/mgoodric/security-atlas/internal/db/dbx"
)

// SetAppClockForTest replaces e's database clock with now, an app-side clock
// that may disagree with the database's (#3038).
func SetAppClockForTest(e *Engine, now func() time.Time) {
	e.clock = func(context.Context, *dbx.Queries) (time.Time, error) { return now().UTC(), nil }
}

// SetExplainBudgetForTest shortens e's overall Explain deadline.
func SetExplainBudgetForTest(e *Engine, d time.Duration) { e.explainBudget = d }

// RunawayRegoForTest passes on an empty ledger and, on any record, loops
// far past every deadline without growing memory.
const RunawayRegoForTest = `package evidence.query

result := "pass" if count(input.records) == 0

result := "fail" if {
	count(input.records) > 0
	some a in numbers.range(1, 100000)
	some b in numbers.range(1, 100000)
	a + b < 0
}

default result := "pass"
`

// SlowRegoForTest is slow but finishes well inside the per-query limit.
const SlowRegoForTest = `package evidence.query

result := "pass" if {
	count([1 | some a in numbers.range(1, 500); some b in numbers.range(1, 500); a == b]) == 500
}
`
