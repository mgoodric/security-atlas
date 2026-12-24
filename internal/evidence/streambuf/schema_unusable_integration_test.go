//go:build integration

package streambuf_test

import (
	"context"
	"errors"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/mgoodric/security-atlas/internal/api/credstore"
	"github.com/mgoodric/security-atlas/internal/api/schemaregistry"
	"github.com/mgoodric/security-atlas/internal/dbtest"
	"github.com/mgoodric/security-atlas/internal/evidence/ingest"
	"github.com/mgoodric/security-atlas/internal/evidence/streambuf"
)

// consume publishes one record of kind and runs a consumer over svc until
// done reports true.
func consume(t *testing.T, f *fixture, svc *ingest.Service, kind string, done func(credstore.Credential, *streambuf.Consumer) bool) credstore.Credential {
	t.Helper()
	cred := mkCred(f.tenant)
	rec := recordFor(t, kind, "unusable-"+uuid.NewString()[:8], map[string]any{"label": "plain-label"})
	if _, _, err := streambuf.NewJetStreamPublisher(f.conn).Publish(context.Background(), rec, cred); err != nil {
		t.Fatalf("Publish: %v", err)
	}
	consumer := streambuf.NewConsumer(f.conn, svc)
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	go func() { _ = consumer.Start(ctx) }()
	waitFor(t, 15*time.Second, func() bool { return done(cred, consumer) })
	// Longer than the first redelivery delay.
	time.Sleep(streambuf.RedeliveryBaseDelay + 2*time.Second)
	consumer.Stop()
	return cred
}

func TestUnusableStoredSchema_IsNotRedelivered(t *testing.T) {
	for name, c := range map[string]struct{ schema, cause string }{
		"malformed rule":   {`{"type":"object","x-redaction-rules":["label"]}`, "malformed rule"},
		"does not compile": {`{"type":12}`, "compile tenant schema"},
	} {
		t.Run(name, func(t *testing.T) {
			f := boot(t)
			if _, err := dbtest.NewMigratePool(t).Exec(context.Background(), `
				INSERT INTO evidence_kind_schemas
					(id, tenant_id, kind, semver, major, minor, patch, schema_json, owner, default_scf_anchors, created_by)
				VALUES (gen_random_uuid(), $1, 'broken.kind.v1', '1.0.0', 1, 0, 0, $2, 'test', '{}', 'test')`,
				f.tenant, []byte(c.schema)); err != nil {
				t.Fatalf("plant: %v", err)
			}
			cred := consume(t, f, f.svc, "broken.kind.v1", func(cred credstore.Credential, _ *streambuf.Consumer) bool {
				return len(listAuditEntries(t, f.pool, f.tenant, cred.ID)) > 0
			})
			entries := listAuditEntries(t, f.pool, f.tenant, cred.ID)
			if len(entries) != 1 {
				t.Fatalf("audit rows = %d, want 1: the message was redelivered", len(entries))
			}
			if entries[0].Decision != "rejected_schema_unusable" || !strings.Contains(entries[0].ReasonCode, c.cause) {
				t.Errorf("audit row = %s %q, want rejected_schema_unusable naming %q",
					entries[0].Decision, entries[0].ReasonCode, c.cause)
			}
			if got := countEvidence(t, f.pool, f.tenant); got != 0 {
				t.Errorf("ledger count = %d, want 0", got)
			}
		})
	}
}

// failsOnce fails the first redaction lookup, as a database blip does.
type failsOnce struct {
	*schemaregistry.Service
	failed atomic.Bool
}

func (f *failsOnce) RedactionRulesFor(ctx context.Context, tenantID, kind, version string) ([]string, error) {
	if f.failed.CompareAndSwap(false, true) {
		return nil, errors.New("read failed")
	}
	return f.Service.RedactionRulesFor(ctx, tenantID, kind, version)
}

func TestFailedRulesLookup_IsRedelivered(t *testing.T) {
	f := boot(t)
	svc := ingest.New(f.pool, &failsOnce{Service: f.reg})
	consume(t, f, svc, "secret.scan.v1", func(_ credstore.Credential, c *streambuf.Consumer) bool {
		return c.Processed() >= 1
	})
	if got := countEvidence(t, f.pool, f.tenant); got != 1 {
		t.Fatalf("ledger count = %d, want 1", got)
	}
}
