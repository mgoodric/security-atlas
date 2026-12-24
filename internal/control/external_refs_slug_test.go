package control

import (
	"strings"
	"testing"

	"github.com/mgoodric/security-atlas/internal/frameworkimport"
)

// #3435 — external_refs.system accepts every slug an uploaded framework can
// get, and still refuses what is not a slug or a label.
func TestValidateStructural_ExternalRefSystem(t *testing.T) {
	t.Parallel()
	names := []string{
		"House Rules",
		strings.Repeat("a", 200),
		strings.Repeat("é", 200),
		"Règles de Sécurité",
		"個人情報保護",
		"Правила ١٢٣",
		"ϒ Rules", // an upper-case letter with no lower-case form
	}
	accept := []string{"soc2", "acme-audit", "a.b_c", strings.Repeat("a", 204)}
	for _, n := range names {
		slug := frameworkimport.Slugify(n)
		if slug == "" {
			t.Fatalf("Slugify(%q) is empty", n)
		}
		accept = append(accept, slug)
	}
	refuse := []string{
		"SOC2", "SOC 2", "Élan", "-soc2", ".soc2", "_soc2", "soc/2", "soc2\n", "soc²",
		strings.Repeat("a", 205), strings.Repeat("é", 205),
	}
	check := func(system string) error {
		m := refsManifest([]ExternalRef{{System: system, ID: "X-1"}})
		return m.ValidateStructural()
	}
	for _, s := range accept {
		if err := check(s); err != nil {
			t.Errorf("%q: %v", s, err)
		}
	}
	// An accented letter typed as letter plus combining mark is refused, and
	// the message says where to copy the name from.
	if err := check("org-re\u0300gles"); err == nil || !strings.Contains(err.Error(), "copy the short name from the framework") {
		t.Errorf("combining mark: got %v", err)
	}
	for _, s := range refuse {
		if err := check(s); err == nil || !strings.Contains(err.Error(), "external_refs[0].system") {
			t.Errorf("%q: got %v, want a refusal of the system", s, err)
		}
	}
}
