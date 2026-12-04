//go:build integration

package soc2import_test

import (
	"context"
	"os"
	"path/filepath"
	"testing"

	"github.com/xuri/excelize/v2"

	"github.com/mgoodric/security-atlas/internal/api/soc2import"
	"github.com/mgoodric/security-atlas/internal/dbtest"
	"github.com/mgoodric/security-atlas/internal/scfrelease/scfreleasetest"
)

const identitySlug = "test-3132-identity"

// #3132: a workbook imported with --titles <the framework's own YAML> must not
// add a version to, demote the current version of, or rename that framework,
// even when the workbook's Focal Documents row derives a different version
// (27001.2022 against the YAML's 2022, the real ISO 27001 case).
func TestImport_WorkbookWithTitlesLeavesBundledFrameworkAlone(t *testing.T) {
	pool := dbtest.NewMigratePool(t)
	scfreleasetest.LoadAB(t, pool)
	resetFrameworkCatalog(t, pool, identitySlug)
	t.Cleanup(func() { resetFrameworkCatalog(t, pool, identitySlug) })
	ctx := context.Background()

	yamlText := `schema_version: "1.0"
framework_slug: ` + identitySlug + `
framework_name: Identity test framework
framework_issuer: Identity Issuer
framework_version: "2022"
release_date: "2022-10-25"
source_attribution: community_draft
scf_release: ` + scfreleasetest.ReleaseA + `
requirements:
  - code: R-1
    title: Requirement one
mappings:
  - requirement_code: R-1
    scf_anchor: AST-04
    relationship_type: intersects_with
    strength: 0.5
    rationale: test
`
	dir := t.TempDir()
	titles := filepath.Join(dir, "identity.yaml")
	if err := os.WriteFile(titles, []byte(yamlText), 0o600); err != nil {
		t.Fatalf("write titles: %v", err)
	}
	if _, err := soc2import.Import(ctx, pool, loadReleaseCrosswalk(t, yamlText)); err != nil {
		t.Fatalf("Import bundled-style crosswalk: %v", err)
	}

	f := excelize.NewFile()
	mustSetSheetName(t, f, "Sheet1", "Focal Documents")
	mustSetRows(t, f, "Focal Documents", [][]interface{}{
		{"Geography", "SCF Column Header", "Focal Document Identifier (FDI)", "Source", "Focal Document Name (FDN)"},
		{"General", "Identity Col", "general-test-3132-27001-2022", "Other Source", "Focal name"},
	})
	sheet := "SCF " + scfreleasetest.ReleaseA
	if _, err := f.NewSheet(sheet); err != nil {
		t.Fatalf("NewSheet: %v", err)
	}
	mustSetRows(t, f, sheet, [][]interface{}{
		{"SCF Domain", "SCF Control", "SCF #", "Identity Col"},
		{"Domain", "Control", "AST-04", "R-1"},
	})
	xlsx := filepath.Join(dir, "identity.xlsx")
	if err := f.SaveAs(xlsx); err != nil {
		t.Fatalf("SaveAs: %v", err)
	}
	cw, err := soc2import.LoadSCFWorkbook(xlsx, soc2import.SCFWorkbookOptions{
		FrameworkColumns: []string{"Identity Col"}, TitlesPath: titles,
		SCFRelease: scfreleasetest.ReleaseA,
	})
	if err != nil {
		t.Fatalf("LoadSCFWorkbook: %v", err)
	}
	if _, err := soc2import.Import(ctx, pool, cw); err != nil {
		t.Fatalf("Import workbook: %v", err)
	}

	rows, err := pool.Query(ctx, `
		SELECT fv.version, fv.status::text, f.name, f.issuer, COALESCE(fv.effective_from::text, 'NULL')
		FROM frameworks f JOIN framework_versions fv ON fv.framework_id = f.id
		WHERE f.slug = $1 AND f.tenant_id IS NULL`, identitySlug)
	if err != nil {
		t.Fatalf("read versions: %v", err)
	}
	defer rows.Close()
	n := 0
	for rows.Next() {
		var version, status, name, issuer, effectiveFrom string
		if err := rows.Scan(&version, &status, &name, &issuer, &effectiveFrom); err != nil {
			t.Fatalf("scan: %v", err)
		}
		n++
		if version != "2022" || status != "current" || name != "Identity test framework" || issuer != "Identity Issuer" || effectiveFrom != "2022-10-25" {
			t.Errorf("framework row = version %q status %q name %q issuer %q effective_from %q; want 2022 current, name, issuer and effective_from unchanged", version, status, name, issuer, effectiveFrom)
		}
	}
	if n != 1 {
		t.Fatalf("framework has %d versions; want exactly the original one", n)
	}
}
