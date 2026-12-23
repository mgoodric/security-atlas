//go:build integration

package schemaregistry_test

import (
	"context"
	"testing"
	"testing/fstest"

	"github.com/google/uuid"

	"github.com/mgoodric/security-atlas/internal/api/schemaregistry"
	"github.com/mgoodric/security-atlas/internal/dbtest"
)

// #3289: replicas booting together import the bundled schemas at once. The
// one that loses an insert must carry on, not abandon the rest.
func TestImportPlatformSchemasConcurrently(t *testing.T) {
	admin := dbtest.NewMigratePool(t)
	family := "replicas.t" + uuid.NewString()[:8]
	kind := family + ".v1"
	t.Cleanup(func() {
		_, _ = admin.Exec(context.Background(), `DELETE FROM evidence_kind_schemas WHERE kind = $1`, kind)
	})
	root := fstest.MapFS{}
	for _, semver := range []string{"1.0.0", "1.1.0"} {
		root[family+"/"+semver+".json"] = &fstest.MapFile{Data: []byte(
			`{"type":"object","x-evidence-kind":"` + kind + `","x-semver":"` + semver + `","x-owner":"test"}`)}
	}

	load := func() error {
		_, _, err := schemaregistry.NewService(dbtest.NewMigratePool(t)).ImportPlatformSchemas(context.Background(), root)
		return err
	}
	errA, errB := dbtest.RaceInserts(t, admin, "evidence_kind_schemas", load, load)
	if errA != nil || errB != nil {
		t.Fatalf("ImportPlatformSchemas: %v / %v", errA, errB)
	}
}
