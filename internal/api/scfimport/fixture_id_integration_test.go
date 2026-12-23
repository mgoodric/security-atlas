//go:build integration

package scfimport

import (
	"testing"

	"github.com/mgoodric/security-atlas/internal/dbtest"
)

// #3333: fixtures create the SCF framework under the importer's id, copied
// into dbtest. If the two drift, a fixture followed by a real import leaves
// two global 'scf' rows again.
func TestSCFFrameworkIDMatchesTheFixtureID(t *testing.T) {
	t.Parallel()
	if got, want := dbtest.SCFImporterFrameworkID(), uuidFromString("scf"); got != [16]byte(want.Bytes) {
		t.Fatalf("dbtest id = %s, importer id = %x", got, want.Bytes)
	}
}
