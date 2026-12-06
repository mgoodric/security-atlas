package catalog

import (
	"fmt"
	"time"

	"github.com/jackc/pgx/v5/pgtype"
)

// ParseReleaseDate reads a framework or SCF release date, the one rule both
// importers (internal/api/soc2import, internal/api/scfimport) share: "" is no
// date, anything else must be exactly YYYY-MM-DD. A malformed value is an
// error, never a silent NULL that could blank a stored effective_from
// (security-atlas#3147).
func ParseReleaseDate(s string) (pgtype.Date, error) {
	if s == "" {
		return pgtype.Date{}, nil
	}
	t, err := time.Parse("2006-01-02", s)
	if err != nil {
		return pgtype.Date{}, fmt.Errorf("release date %q is not YYYY-MM-DD", s)
	}
	return pgtype.Date{Time: t, Valid: true}, nil
}
