package soc2import_test

import (
	"path/filepath"
	"testing"

	"github.com/xuri/excelize/v2"

	"github.com/mgoodric/security-atlas/internal/api/soc2import"
)

// writeFocalWorkbook builds a wide SCF workbook whose Focal Documents sheet
// gives testColumn the identifier fdi, as the published SCF workbook does.
func writeFocalWorkbook(t *testing.T, fdi string) string {
	t.Helper()
	return writeFocalWorkbookNamed(t, fdi, "AICPA", "AICPA TSC 2017")
}

// writeFocalWorkbookNamed is writeFocalWorkbook with the Focal Documents
// source (issuer) and name set, as the published workbook gives them.
func writeFocalWorkbookNamed(t *testing.T, fdi, source, name string) string {
	t.Helper()
	f := excelize.NewFile()
	mustSetSheetName(t, f, "Sheet1", "Focal Documents")
	mustSetRows(t, f, "Focal Documents", [][]interface{}{
		{"Geography", "SCF Column Header", "Focal Document Identifier (FDI)", "Source", "Focal Document Name (FDN)"},
		{"General", testColumn, fdi, source, name},
	})
	if _, err := f.NewSheet("SCF 2026.3"); err != nil {
		t.Fatalf("NewSheet: %v", err)
	}
	mustSetRows(t, f, "SCF 2026.3", [][]interface{}{
		{"SCF Domain", "SCF Control", "SCF #", testColumn},
		{"Domain", "Control", "IAC-01", "CC6.1"},
	})
	path := filepath.Join(t.TempDir(), "scf-focal.xlsx")
	if err := f.SaveAs(path); err != nil {
		t.Fatalf("SaveAs: %v", err)
	}
	return path
}

var bundledSOC2Path = filepath.Join("..", "..", "..", "data", "crosswalks", "soc2-tsc-2017.yaml")

// #3132: --titles naming a bundled crosswalk YAML makes the workbook import
// land on that YAML's slug, not the Focal Documents-derived one.
func TestLoadSCFWorkbook_TitlesYAMLSlugIsDefault(t *testing.T) {
	t.Parallel()
	xlsx := writeFocalWorkbook(t, "general-aicpa-tsc-2017")
	cw, err := soc2import.LoadSCFWorkbook(xlsx, soc2import.SCFWorkbookOptions{
		FrameworkColumns: []string{testColumn}, TitlesPath: bundledSOC2Path,
	})
	if err != nil {
		t.Fatalf("LoadSCFWorkbook: %v", err)
	}
	if cw.FrameworkSlug != "soc2" {
		t.Fatalf("slug = %q; want the bundled %q", cw.FrameworkSlug, "soc2")
	}
}

// #3132: without --titles the derived slug is unchanged, and an explicit
// --framework-slug beats the titles file's.
func TestLoadSCFWorkbook_FrameworkSlugUnchanged(t *testing.T) {
	t.Parallel()
	xlsx := writeFocalWorkbook(t, "general-aicpa-tsc-2017")
	cases := []struct {
		name string
		opts soc2import.SCFWorkbookOptions
		want string
	}{
		{"derived", soc2import.SCFWorkbookOptions{AllowCodeTitles: true}, "general-aicpa-tsc-2017"},
		{"explicit wins", soc2import.SCFWorkbookOptions{FrameworkSlug: "mine", TitlesPath: bundledSOC2Path, AllowCodeTitles: true}, "mine"},
	}
	for _, tc := range cases {
		tc.opts.FrameworkColumns = []string{testColumn}
		cw, err := soc2import.LoadSCFWorkbook(xlsx, tc.opts)
		if err != nil {
			t.Fatalf("%s: %v", tc.name, err)
		}
		if cw.FrameworkSlug != tc.want {
			t.Errorf("%s: slug = %q; want %q", tc.name, cw.FrameworkSlug, tc.want)
		}
	}
}
