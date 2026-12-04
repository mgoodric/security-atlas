package soc2import_test

import (
	"path/filepath"
	"testing"

	"github.com/mgoodric/security-atlas/internal/api/soc2import"
)

var bundledISOPath = filepath.Join("..", "..", "..", "data", "crosswalks", "iso27001-2022.yaml")

// #3132: the titles YAML supplies the whole framework identity, not just the
// slug. The ISO workbook's FDI derives version 27001.2022, while the bundled
// YAML says 2022; taking only the slug would land a new version on the
// bundled framework and demote its current one.
func TestLoadSCFWorkbook_TitlesYAMLSuppliesIdentity(t *testing.T) {
	t.Parallel()
	xlsx := writeFocalWorkbookNamed(t, "general-iso-27001-2022", "ISO/IEC", "Focal ISO 27001 name")
	bundled, err := soc2import.Load(bundledISOPath)
	if err != nil {
		t.Fatalf("Load bundled iso: %v", err)
	}
	load := func(opts soc2import.SCFWorkbookOptions) *soc2import.Crosswalk {
		t.Helper()
		opts.FrameworkColumns = []string{testColumn}
		opts.AllowCodeTitles = true
		cw, err := soc2import.LoadSCFWorkbook(xlsx, opts)
		if err != nil {
			t.Fatalf("LoadSCFWorkbook: %v", err)
		}
		return cw
	}

	got := load(soc2import.SCFWorkbookOptions{TitlesPath: bundledISOPath})
	if got.FrameworkSlug != bundled.FrameworkSlug || got.FrameworkVersion != bundled.FrameworkVersion ||
		got.FrameworkName != bundled.FrameworkName || got.FrameworkIssuer != bundled.FrameworkIssuer {
		t.Fatalf("identity = %q %q %q %q; want the bundled %q %q %q %q",
			got.FrameworkSlug, got.FrameworkVersion, got.FrameworkName, got.FrameworkIssuer,
			bundled.FrameworkSlug, bundled.FrameworkVersion, bundled.FrameworkName, bundled.FrameworkIssuer)
	}
	if got.FrameworkVersion != "2022" {
		t.Fatalf("version = %q; want 2022 (not the FDI-derived 27001.2022)", got.FrameworkVersion)
	}

	// Explicit flags still win over the YAML's identity.
	over := load(soc2import.SCFWorkbookOptions{TitlesPath: bundledISOPath, FrameworkVersion: "9", FrameworkName: "Mine", FrameworkIssuer: "Me"})
	if over.FrameworkSlug != bundled.FrameworkSlug || over.FrameworkVersion != "9" || over.FrameworkName != "Mine" || over.FrameworkIssuer != "Me" {
		t.Fatalf("explicit flags lost: %q %q %q %q", over.FrameworkSlug, over.FrameworkVersion, over.FrameworkName, over.FrameworkIssuer)
	}

	// An explicit --framework-slug takes nothing from the YAML: that slug may
	// name a different framework.
	other := load(soc2import.SCFWorkbookOptions{TitlesPath: bundledISOPath, FrameworkSlug: "mine"})
	if other.FrameworkSlug != "mine" || other.FrameworkVersion != "27001.2022" || other.FrameworkName != "Focal ISO 27001 name" {
		t.Fatalf("explicit slug inherited the YAML identity: %q %q %q", other.FrameworkSlug, other.FrameworkVersion, other.FrameworkName)
	}
}
