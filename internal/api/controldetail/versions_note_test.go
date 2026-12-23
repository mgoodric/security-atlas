package controldetail

import "testing"

// #3215 — the note a stored control.yaml carries, for note attribution.
func TestManifestNote(t *testing.T) {
	t.Parallel()
	for name, c := range map[string]struct{ raw, want string }{
		"present":   {"bundle_id: x\nanchor_fit_note: \"  why  \"\n", "why"},
		"absent":    {"bundle_id: x\n", ""},
		"malformed": {"anchor_fit_note: [unclosed", ""},
		"empty":     {"", ""},
	} {
		if got := manifestNote(c.raw); got != c.want {
			t.Errorf("%s: %q; want %q", name, got, c.want)
		}
	}
}
