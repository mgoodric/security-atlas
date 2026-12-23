//go:build integration

// #3284 — the control_ref leg of neverEvidenced uses its partial index, and a
// ref too long for a full btree can still be written.

package needsattention_test

import (
	"context"
	"crypto/rand"
	"encoding/base64"
	"strings"
	"testing"

	"github.com/google/uuid"

	"github.com/mgoodric/security-atlas/internal/api/needsattention"
	"github.com/mgoodric/security-atlas/internal/dbtest"
	"github.com/mgoodric/security-atlas/internal/tenancy"
)

func TestNeverEvidencedUsesControlRefIndex(t *testing.T) {
	admin := dbtest.NewMigratePool(t)
	app := dbtest.NewAppPool(t)
	tenant := dbtest.SeedTenant(t, admin, "evidence_records")

	// Random, so Postgres cannot compress it under the btree's key limit.
	raw := make([]byte, 12<<10)
	if _, err := rand.Read(raw); err != nil {
		t.Fatalf("random ref: %v", err)
	}
	if _, err := admin.Exec(context.Background(), `
		INSERT INTO evidence_records (
			id, tenant_id, observed_at, ingested_at, provenance, result, payload, hash, control_ref
		) VALUES ($1, $2, now(), now(), '{}'::jsonb, 'pass', '{}'::jsonb, 'hash-3284', $3)`,
		uuid.New(), tenant, base64.StdEncoding.EncodeToString(raw)); err != nil {
		t.Fatalf("insert a record with a long control_ref: %v", err)
	}

	ctx, err := tenancy.WithTenant(context.Background(), tenant)
	if err != nil {
		t.Fatalf("tenant ctx: %v", err)
	}
	tx, err := app.Begin(ctx)
	if err != nil {
		t.Fatalf("begin: %v", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	if err := tenancy.ApplyTenant(ctx, tx); err != nil {
		t.Fatalf("apply tenant: %v", err)
	}
	if _, err := tx.Exec(ctx, `SET LOCAL enable_seqscan = off`); err != nil {
		t.Fatalf("disable seqscan: %v", err)
	}
	rows, err := tx.Query(ctx, `EXPLAIN `+needsattention.NeverEvidencedSQL, uuid.MustParse(tenant), []uuid.UUID{uuid.New()})
	if err != nil {
		t.Fatalf("explain: %v", err)
	}
	defer rows.Close()
	var plan strings.Builder
	for rows.Next() {
		var line string
		if err := rows.Scan(&line); err != nil {
			t.Fatalf("scan plan: %v", err)
		}
		plan.WriteString(line + "\n")
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("plan: %v", err)
	}
	if !strings.Contains(plan.String(), "idx_evidence_records_tenant_control_ref") {
		t.Fatalf("plan does not use the partial control_ref index:\n%s", plan.String())
	}
}
