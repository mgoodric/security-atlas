package control

import (
	"errors"
	"strings"
	"testing"
)

func TestStatedFit(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name, fit, note, want string
		err                   error
	}{
		{"no fit", "", "", "", ErrFitRequired},
		{"none is not a picked fit", AnchorFitNone, "why", "", ErrFitRequired},
		{"exact", AnchorFitExact, "", "", nil},
		{"exact with blank note", AnchorFitExact, "  ", "", nil},
		{"exact with a note", AnchorFitExact, "x", "", ErrFitNoteWithExact},
		{"partial without a note", AnchorFitPartial, "", "", ErrPartialNoteRequired},
		{"partial with a blank note", AnchorFitPartial, " \n", "", ErrPartialNoteRequired},
		{"partial is trimmed", AnchorFitPartial, "  no MFA \n", "no MFA", nil},
		{"note at the cap counts characters", AnchorFitPartial, strings.Repeat("é", maxAnchorFitNote), strings.Repeat("é", maxAnchorFitNote), nil},
		{"note past the cap", AnchorFitPartial, strings.Repeat("é", maxAnchorFitNote+1), "", ErrFitNoteTooLong},
	}
	for _, tc := range cases {
		got, err := StatedFit(tc.fit, tc.note)
		if got != tc.want || !errors.Is(err, tc.err) {
			t.Errorf("%s: StatedFit = %q, %v; want %q, %v", tc.name, got, err, tc.want, tc.err)
		}
	}
}

func TestManifestAnchorFitNote(t *testing.T) {
	t.Parallel()
	for manifest, want := range map[string]string{
		"anchor_fit_note: ' misses MFA '\n": "misses MFA",
		"title: x\n":                        "",
		"anchor_fit_note: [\n":              "",
	} {
		if got := manifestAnchorFitNote([]byte(manifest)); got != want {
			t.Errorf("manifestAnchorFitNote(%q) = %q, want %q", manifest, got, want)
		}
	}
}
