package boardnarrative

import (
	"slices"
	"strconv"
	"strings"
	"testing"
	"unicode/utf8"
)

func TestDiffLines(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name, draft, final string
		want               []string
	}{
		{"unchanged", "a\nb", "a\nb", nil},
		{"one line edited", "h\nb\nc", "h\nB\nc", []string{"- b", "+ B"}},
		{"line added", "a\nc", "a\nb\nc", []string{"+ b"}},
		{"line removed", "a\nb\nc", "a\nc", []string{"- b"}},
		{"two edits keep the line between", "1\n2\n3\n4\n5", "1\nx\n3\ny\n5", []string{"- 2", "+ x", "- 4", "+ y"}},
		{"trailing newline", "a", "a\n", []string{"+ "}},
	}
	for _, tc := range cases {
		if got := diffLines(tc.draft, tc.final); !slices.Equal(got, tc.want) {
			t.Errorf("%s: diffLines = %q, want %q", tc.name, got, tc.want)
		}
	}
}

func TestDiffLines_PastTheTableLimitListsEveryChangedLine(t *testing.T) {
	t.Parallel()
	var draft, final []string
	for i := range 1100 {
		draft = append(draft, "d"+strconv.Itoa(i))
		final = append(final, "f"+strconv.Itoa(i))
	}
	got := diffLines(strings.Join(draft, "\n"), strings.Join(final, "\n"))
	if len(got) != 2200 || got[0] != "- d0" || got[2199] != "+ f1099" {
		t.Fatalf("len %d, first %q, last %q", len(got), got[0], got[len(got)-1])
	}
}

func TestBoundLines(t *testing.T) {
	t.Parallel()
	if got, cut := boundLines([]string{"abc", "de"}, 5); cut || len(got) != 2 {
		t.Fatalf("at the limit: %q %v", got, cut)
	}
	got, cut := boundLines([]string{"abc", "défg", "h"}, 5)
	if !cut || !slices.Equal(got, []string{"abc", "d"}) || !utf8.ValidString(got[1]) {
		t.Fatalf("past the limit: %q %v", got, cut)
	}
	if got, cut := boundLines([]string{"abc", "d"}, 3); !cut || !slices.Equal(got, []string{"abc"}) {
		t.Fatalf("no room left: %q %v", got, cut)
	}
}
