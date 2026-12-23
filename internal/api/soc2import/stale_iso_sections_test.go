package soc2import

import (
	"strings"
	"testing"
)

// #3154: the stale ISO section predicate fires on A.1-A.4 only.
func TestIsStaleISOSectionCode(t *testing.T) {
	t.Parallel()
	for code, want := range map[string]bool{
		"A.1.1": true, "A.2.0": true, "A.3.0": true, "A.4.2": true,
		"A.5.1": false, "A.10.1": false, "A.8.34": false,
		"4.4": false, "3.1": false, "A.4": false, "A.": false, "": false, "CC1.1": false,
	} {
		if got := isStaleISOSectionCode(code); got != want {
			t.Errorf("isStaleISOSectionCode(%q) = %v; want %v", code, got, want)
		}
	}
}

func TestStaleISOSectionsWarning(t *testing.T) {
	t.Parallel()
	if w := (Report{FrameworkVersion: "2022"}).StaleISOSectionsWarning(); w != "" {
		t.Fatalf("no stale rows: warning = %q", w)
	}
	w := Report{FrameworkVersion: "2022", StaleISOSections: []string{"A.3.0", "A.3.1"}}.StaleISOSectionsWarning()
	for _, want := range []string{"2022", "2 requirement row(s)", "A.3.0, A.3.1", "new --framework-version", "scf-crosswalk-import.md"} {
		if !strings.Contains(w, want) {
			t.Errorf("warning %q does not contain %q", w, want)
		}
	}
}
