package walkthrough

import (
	"testing"
	"time"

	"github.com/google/uuid"
)

// TestPrecisionArtifact covers #3180: a hash taken over a nanosecond
// created_at matches once the stored value has been truncated to
// microseconds; a content change does not.
func TestPrecisionArtifact(t *testing.T) {
	ns := time.Date(2026, 5, 13, 12, 34, 56, 789012345, time.UTC)
	wt := Walkthrough{
		ControlID:  uuid.MustParse("11111111-1111-1111-1111-111111111111"),
		Narrative:  "n",
		Transcript: "t",
		CreatedBy:  "engineer-001",
		CreatedAt:  ns.Truncate(time.Microsecond),
	}
	stored, err := computeHash(hashInputs{
		ControlID: wt.ControlID, Narrative: wt.Narrative, Transcript: wt.Transcript,
		CreatedBy: wt.CreatedBy, CreatedAt: ns,
	})
	if err != nil {
		t.Fatal(err)
	}
	if !precisionArtifact(wt, stored) {
		t.Fatal("nanosecond-hashed row should be a precision artifact")
	}
	wt.Narrative = "changed"
	if precisionArtifact(wt, stored) {
		t.Fatal("content change must still read as tampered")
	}
	wt.Narrative = "n"
	wt.CreatedBy = "someone-else"
	if precisionArtifact(wt, stored) {
		t.Fatal("author change must still read as tampered")
	}
}
