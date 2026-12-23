package board

import (
	"strings"
	"testing"
)

// #3360: a brief whose freshness refresh failed says so in the narrative and
// the PDF; any other brief renders as before.
func TestBrief_FreshnessRefreshFailedNote(t *testing.T) {
	for _, failed := range []bool{true, false} {
		b := Brief{
			PeriodEnd: "2026-04-30",
			Coverage:  &CoverageSummary{EvidenceFreshnessRatePct: 40, FreshnessRefreshFailed: failed},
		}
		md, err := RenderNarrative(b)
		if err != nil {
			t.Fatalf("RenderNarrative: %v", err)
		}
		page := buildBriefHTML(StoredBrief{Content: b})
		for name, out := range map[string]string{"narrative": md, "pdf html": page} {
			if got := strings.Contains(out, "could not be refreshed"); got != failed {
				t.Errorf("failed=%v: %s carries the note = %v", failed, name, got)
			}
		}
	}
}
