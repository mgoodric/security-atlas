package mappingoverlay

import (
	"errors"
	"fmt"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5/pgconn"
)

func TestParseCSV_ExportWithoutItsStatusColumn(t *testing.T) {
	t.Parallel()
	header := "id,framework,requirement_code,scf_release,anchor_code,relationship_type,strength,rationale,source_ref,retired_at,created_by_id\n"
	rows, err := ParseCSV(strings.NewReader(header +
		"1,f,A.1,r,IAC-06,equal,1,'=x,s,2026-01-01T00:00:00Z,u\n" +
		"2,f,A.2,r,IAC-06,equal,1,'=x,s,,u\n"))
	if err != nil {
		t.Fatal(err)
	}
	if !rows[0].Retired {
		t.Error("a row with retired_at and no status must not load")
	}
	if rows[1].Retired || !rows[1].FromExport || rows[1].Edge.Rationale != "=x" {
		t.Errorf("active row = %+v", rows[1])
	}
}

func TestBusy(t *testing.T) {
	t.Parallel()
	for _, code := range []string{"40P01", "40001"} {
		err := busy(fmt.Errorf("insert: %w", &pgconn.PgError{Code: code}))
		if !errors.Is(err, ErrBusy) {
			t.Errorf("%s: %v", code, err)
		}
		if got, _, ok := Classify(err); !ok || got != "mappings_busy" {
			t.Errorf("%s classified %q %v", code, got, ok)
		}
	}
	other := &pgconn.PgError{Code: "23505"}
	if !errors.Is(busy(other), other) {
		t.Error("another database error must pass through")
	}
}
