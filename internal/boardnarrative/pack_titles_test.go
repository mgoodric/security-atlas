package boardnarrative

import (
	"testing"

	"github.com/mgoodric/security-atlas/internal/board"
)

// The board pack titles each approved section and drops the matching heading
// line; it cannot import this package, so the two sets are compared here.
func TestPackTitlesEverySection(t *testing.T) {
	for key, def := range sectionDefs {
		title, ok := board.NarrativeSectionTitle(string(key))
		if !ok || "## "+title != def.Heading {
			t.Errorf("%s: pack title %q does not match heading %q", key, title, def.Heading)
		}
	}
}
