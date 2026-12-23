package catalog

import "testing"

func TestParseReleaseDate(t *testing.T) {
	t.Parallel()
	if d, err := ParseReleaseDate(""); err != nil || d.Valid {
		t.Fatalf(`ParseReleaseDate("") = %+v, %v; want no date, no error`, d, err)
	}
	d, err := ParseReleaseDate("2017-04-01")
	if err != nil || !d.Valid || d.Time.Year() != 2017 || d.Time.Month() != 4 || d.Time.Day() != 1 {
		t.Fatalf("ParseReleaseDate(2017-04-01) = %+v, %v", d, err)
	}
	for _, bad := range []string{"not-a-date", "2017/04/01", "April 1 2017", "2017-13-01", "2017-04", " 2017-04-01", "2017-04-01T00:00:00Z"} {
		if d, err := ParseReleaseDate(bad); err == nil || d.Valid {
			t.Errorf("ParseReleaseDate(%q) = %+v, %v; want an error", bad, d, err)
		}
	}
}
