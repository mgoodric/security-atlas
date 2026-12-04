//go:build integration

package soc2import_test

import (
	"context"
	"strings"
	"testing"

	"github.com/mgoodric/security-atlas/internal/api/soc2import"
	"github.com/mgoodric/security-atlas/internal/dbtest"
	"github.com/mgoodric/security-atlas/internal/scfrelease/scfreleasetest"
)

const (
	siblingSlugA = "test-3132-a"
	siblingSlugB = "test-3132-b"
)

func siblingYAML(slug, issuer string) string {
	return `schema_version: "1.0"
framework_slug: ` + slug + `
framework_name: Sibling test framework
framework_issuer: ` + issuer + `
framework_version: "1"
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
}

// #3132: a new slug whose issuer and version an existing, differently-slugged
// framework already carries warns, naming the existing slug. The import still
// lands (warn, not refuse), and re-imports and unrelated issuers stay quiet.
func TestImport_WarnsOnSiblingFrameworkSlug(t *testing.T) {
	pool := dbtest.NewMigratePool(t)
	scfreleasetest.LoadAB(t, pool)
	for _, s := range []string{siblingSlugA, siblingSlugB} {
		resetFrameworkCatalog(t, pool, s)
		slug := s
		t.Cleanup(func() { resetFrameworkCatalog(t, pool, slug) })
	}
	ctx := context.Background()
	imp := func(slug, issuer string) soc2import.Report {
		t.Helper()
		r, err := soc2import.Import(ctx, pool, loadReleaseCrosswalk(t, siblingYAML(slug, issuer)))
		if err != nil {
			t.Fatalf("Import %s: %v", slug, err)
		}
		return r
	}

	if r := imp(siblingSlugA, "Sibling Issuer"); len(r.Warnings) != 0 {
		t.Fatalf("first import warned: %v", r.Warnings)
	}
	r := imp(siblingSlugB, "sibling issuer")
	if len(r.Warnings) != 1 || !strings.Contains(r.Warnings[0], siblingSlugA) || !strings.Contains(r.Warnings[0], "--framework-slug "+siblingSlugA) {
		t.Fatalf("second slug warnings = %v; want one naming %q", r.Warnings, siblingSlugA)
	}
	if r.FrameworkSlug != siblingSlugB {
		t.Fatalf("import landed on %q; the warning must not redirect it", r.FrameworkSlug)
	}
	if r := imp(siblingSlugB, "sibling issuer"); len(r.Warnings) != 0 {
		t.Fatalf("re-import of an existing slug warned: %v", r.Warnings)
	}
	resetFrameworkCatalog(t, pool, siblingSlugB)
	if r := imp(siblingSlugB, "Other Issuer"); len(r.Warnings) != 0 {
		t.Fatalf("different issuer warned: %v", r.Warnings)
	}
}
