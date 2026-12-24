//go:build integration

package historicalimport_test

import (
	"context"
	"sync/atomic"
	"testing"
	"time"

	evidencev1 "github.com/mgoodric/security-atlas/gen/proto/evidence/v1"
	"github.com/mgoodric/security-atlas/internal/api/schemaregistry"
	"github.com/mgoodric/security-atlas/internal/evidence/historicalimport"
	"github.com/mgoodric/security-atlas/internal/evidence/ingest"
)

type countsRuleReads struct {
	*schemaregistry.Service
	reads atomic.Int32
}

func (c *countsRuleReads) RedactionRulesFor(ctx context.Context, tenantID, kind, version string) ([]string, error) {
	c.reads.Add(1)
	return c.Service.RedactionRulesFor(ctx, tenantID, kind, version)
}

// One import reads a kind and version's rules once; the next reads them
// again.
func TestImport_ReadsRulesOncePerKindAndVersion(t *testing.T) {
	f := setup(t)
	reg, err := schemaregistry.NewEmbedded(schemaregistry.PlatformSchemasFS())
	if err != nil {
		t.Fatalf("NewEmbedded: %v", err)
	}
	counted := &countsRuleReads{Service: reg}
	importer := historicalimport.New(f.app, ingest.New(f.app, counted))
	observed := time.Now().Add(-400 * 24 * time.Hour).UTC().Truncate(time.Second)
	for batch := range 2 {
		recs := []*evidencev1.EvidenceRecord{
			f.attestation(t, observed), f.attestation(t, observed.Add(time.Hour)), f.attestation(t, observed.Add(2*time.Hour)),
		}
		if _, err := importer.Import(context.Background(), f.adminCred(),
			historicalimport.Request{Source: "test", Records: recs}); err != nil {
			t.Fatalf("Import: %v", err)
		}
		if got, want := counted.reads.Load(), int32(batch+1); got != want {
			t.Fatalf("after import %d: rule reads = %d, want %d", batch+1, got, want)
		}
	}
}
