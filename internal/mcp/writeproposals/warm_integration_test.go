//go:build integration

// #3297: confirming or reviewing push_evidence loads its evidence kind
// before the transaction, so neither looks it up on a second connection.

package writeproposals_test

import (
	"context"
	"encoding/json"
	"os"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/mgoodric/security-atlas/internal/api/schemaregistry"
	"github.com/mgoodric/security-atlas/internal/approval"
	"github.com/mgoodric/security-atlas/internal/evidence/ingest"
	"github.com/mgoodric/security-atlas/internal/mcp/writeproposals"
)

// onOneConnection is a store whose pool holds one connection and whose
// registry has loaded nothing, so a lookup made inside a transaction would
// wait for a connection that transaction holds.
func onOneConnection(t *testing.T) *writeproposals.Store {
	t.Helper()
	cfg, err := pgxpool.ParseConfig(os.Getenv("DATABASE_URL_APP"))
	if err != nil {
		t.Fatalf("parse DSN: %v", err)
	}
	cfg.MaxConns = 1
	pool, err := pgxpool.NewWithConfig(context.Background(), cfg)
	if err != nil {
		t.Fatalf("pool: %v", err)
	}
	t.Cleanup(pool.Close)
	return writeproposals.RegisterDefaultAppliers(writeproposals.NewStore(pool),
		ingest.New(pool, schemaregistry.NewService(pool)))
}

func TestPushEvidence_NeedsNoSecondConnection(t *testing.T) {
	admin, _, store, tenant := ingestHarness(t)
	ctx, cred := approverCtx(t, tenant)
	control := seedControl(t, admin, tenant)
	if _, err := schemaregistry.NewService(admin).Register(ctx, schemaregistry.RegisterRequest{
		TenantID: tenant, Kind: "acme.own.v1", Semver: "1.0.0", Owner: "acme",
		IsAdmin: true, HasCredential: true,
		SchemaJSON: []byte(`{"$schema":"https://json-schema.org/draft/2020-12/schema","type":"object"}`),
	}); err != nil {
		t.Fatalf("register: %v", err)
	}
	create := validCreate()
	create.ToolName = writeproposals.ToolPushEvidence
	create.ToolInput, _ = json.Marshal(map[string]any{
		"control_id": control, "kind": "acme.own.v1", "result": "pass", "payload": map[string]any{},
	})
	p, err := store.Create(ctx, create)
	if err != nil {
		t.Fatalf("Create: %v", err)
	}
	by := writeproposals.Confirmer{Approver: approval.Approver{CredentialID: cred.ID}}
	short, cancel := context.WithTimeout(ctx, 20*time.Second)
	defer cancel()

	shown, err := onOneConnection(t).Review(short, p, by)
	if err != nil || shown.Blocked != "" {
		t.Fatalf("Review: blocked %q, err %v", shown.Blocked, err)
	}
	by.ReviewVersion = shown.Version
	if _, err := onOneConnection(t).ConfirmAs(short, p.ID, cred.ID, by); err != nil {
		t.Fatalf("ConfirmAs: %v", err)
	}
	if n := countLedger(t, admin, tenant); n != 1 {
		t.Fatalf("evidence_records = %d, want 1", n)
	}
}
