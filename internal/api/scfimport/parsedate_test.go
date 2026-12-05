package scfimport

import "testing"

// #3147: a release date is "" (none) or YYYY-MM-DD; anything else is an
// error, never a silent NULL that could blank a stored effective_from.
func TestParseDate(t *testing.T) {
	t.Parallel()
	if d, err := parseDate(""); err != nil || d.Valid {
		t.Fatalf(`parseDate("") = %+v, %v; want no date, no error`, d, err)
	}
	d, err := parseDate("2026-03-15")
	if err != nil || !d.Valid || d.Time.Year() != 2026 || d.Time.Month() != 3 || d.Time.Day() != 15 {
		t.Fatalf("parseDate(2026-03-15) = %+v, %v", d, err)
	}
	for _, bad := range []string{"2026/03/15", "March 2026", "2026-13-01", "2026-03", " 2026-03-15"} {
		if d, err := parseDate(bad); err == nil || d.Valid {
			t.Errorf("parseDate(%q) = %+v, %v; want an error", bad, d, err)
		}
	}
}
