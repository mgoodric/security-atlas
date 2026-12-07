//go:build integration

package soc2import_test

import (
	"context"
	"reflect"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/mgoodric/security-atlas/internal/api/soc2import"
	"github.com/mgoodric/security-atlas/internal/dbtest"
)

// importWithA3Rows imports cw under slug with A.3.x rows listed, then again
// without them, and returns the second report plus the pool it used, so the
// caller does not open another.
func importWithA3Rows(t *testing.T, slug string) (soc2import.Report, *pgxpool.Pool) {
	t.Helper()
	pool := dbtest.NewMigratePool(t)
	ctx := context.Background()
	// The real iso27001 slug is reset the way the other ISO tests do it:
	// resetISO clears fw_to_scf_overlay_edges first (#2240), which
	// resetFrameworkCatalog does not.
	// Like the sibling ISO tests, iso27001 is reset once at the start with no
	// teardown; the throwaway slug is cleaned up after.
	if slug == "iso27001" {
		resetISO(t, pool)
	} else {
		resetFrameworkCatalog(t, pool, slug)
		t.Cleanup(func() { resetFrameworkCatalog(t, pool, slug) })
	}
	ensureSCFLoaded(t, pool)

	cw := loadRolledUpWorkbook(t, "2022")
	cw.FrameworkSlug = slug

	// The import before #3133: the crosswalk also lists A.3.x rows.
	stale := *cw
	stale.Requirements = append(append([]soc2import.Requirement{}, cw.Requirements...),
		soc2import.Requirement{Code: "A.3.0", Title: "A.3.0"},
		soc2import.Requirement{Code: "A.3.1", Title: "A.3.1"},
		soc2import.Requirement{Code: "A.5.1", Title: "A.5.1"})
	first, err := soc2import.Import(ctx, pool, &stale)
	if err != nil {
		t.Fatalf("pre-#3133 Import: %v", err)
	}
	if len(first.StaleISOSections) != 0 || first.StaleISOSectionsWarning() != "" {
		t.Fatalf("a crosswalk listing its A.3.x rows reported them stale: %v", first.StaleISOSections)
	}

	report, err := soc2import.Import(ctx, pool, cw)
	if err != nil {
		t.Fatalf("Import: %v", err)
	}
	return report, pool
}

// #3154: an import into an iso27001 version that already holds A.1.x-A.4.x
// requirement rows (read from 27002 sections 1-4 before #3133) names them and
// points at a new framework version; a fresh version prints nothing.
func TestImport_ReportsStaleISOSectionRows(t *testing.T) {
	report, pool := importWithA3Rows(t, "iso27001")
	if want := []string{"A.3.0", "A.3.1"}; !reflect.DeepEqual(report.StaleISOSections, want) {
		t.Fatalf("StaleISOSections = %v; want %v (A.5.1 is a control and must not be named)", report.StaleISOSections, want)
	}
	w := report.StaleISOSectionsWarning()
	for _, want := range []string{"2022", "A.3.0, A.3.1", "new --framework-version", "scf-crosswalk-import.md"} {
		if !strings.Contains(w, want) {
			t.Fatalf("warning %q does not contain %q", w, want)
		}
	}

	cw := loadRolledUpWorkbook(t, "2022-r2")
	cw.FrameworkSlug = "iso27001"
	got, err := soc2import.Import(context.Background(), pool, cw)
	if err != nil {
		t.Fatalf("Import into a new version: %v", err)
	}
	if len(got.StaleISOSections) != 0 || got.StaleISOSectionsWarning() != "" {
		t.Fatalf("a fresh version reported stale rows: %v", got.StaleISOSections)
	}
}

// #3154: another standard's Annex A (ISO 42001, 27018) uses A.1-A.4 codes
// legitimately, so a non-iso27001 slug reports nothing.
func TestImport_StaleISOSectionsIgnoresOtherFrameworks(t *testing.T) {
	report, _ := importWithA3Rows(t, "stale-iso-other")
	if len(report.StaleISOSections) != 0 || report.StaleISOSectionsWarning() != "" {
		t.Fatalf("a non-iso27001 framework reported stale rows: %v", report.StaleISOSections)
	}
}
