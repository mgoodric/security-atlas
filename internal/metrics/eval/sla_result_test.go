package eval

import "testing"

// #3385: each way of having nothing to measure says which one it is, and a
// pending finding is in neither side of the fraction.
func TestCriticalFindingsSLAResult(t *testing.T) {
	t.Parallel()
	for name, c := range map[string]struct {
		counts slaCounts
		reason string
		value  float64
	}{
		"no findings":    {counts: slaCounts{}, reason: "No findings are open or were closed in the last 90 days"},
		"none rated":     {counts: slaCounts{findings: 2, unrated: 2}, reason: "No finding has a severity yet"},
		"no P0 or P1":    {counts: slaCounts{findings: 2, unrated: 1}, reason: "No finding is rated P0 or P1"},
		"none due":       {counts: slaCounts{findings: 1, critical: 1}, reason: "No P0 or P1 finding is closed or past its deadline yet"},
		"all missed":     {counts: slaCounts{findings: 1, critical: 1, missed: 1}, value: 0},
		"pending is out": {counts: slaCounts{findings: 6, unrated: 2, critical: 4, met: 2, missed: 1}, value: 2.0 / 3.0},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			r := criticalFindingsSLAResult(c.counts)
			if r.Dimensions[NoDataReasonKey] != c.reason || r.IsNoData() != (c.reason != "") {
				t.Errorf("dims = %v, want reason %q", r.Dimensions, c.reason)
			}
			if r.Value != c.value {
				t.Errorf("Value = %v, want %v", r.Value, c.value)
			}
		})
	}
}
