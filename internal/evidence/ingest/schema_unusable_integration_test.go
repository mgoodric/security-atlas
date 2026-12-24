//go:build integration

package ingest_test

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/mgoodric/security-atlas/internal/api/credstore"
	"github.com/mgoodric/security-atlas/internal/dbtest"
	"github.com/mgoodric/security-atlas/internal/evidence/ingest"
	"github.com/mgoodric/security-atlas/internal/tenancy"
)

// plant writes a tenant schema row directly, as one registered before
// registration checked it.
func (f *unionFixture) plant(t *testing.T, semver string, body []byte) {
	t.Helper()
	major := 1
	minor := 0
	if semver == "1.1.0" {
		minor = 1
	}
	if _, err := f.admin.Exec(context.Background(), `
		INSERT INTO evidence_kind_schemas
			(id, tenant_id, kind, semver, major, minor, patch, schema_json, owner, default_scf_anchors, created_by)
		VALUES ($1, $2, $3, $4, $5, $6, 0, $7, 'test', '{}', 'test')`,
		uuid.New(), f.tenant, f.kind, semver, major, minor, body); err != nil {
		t.Fatalf("plant: %v", err)
	}
}

type brokenSchema struct {
	name  string
	cause string
	plant func(t *testing.T, f *unionFixture)
}

func brokenSchemas() []brokenSchema {
	return []brokenSchema{
		{"malformed rule, tenant-only kind", "malformed rule", func(t *testing.T, f *unionFixture) {
			f.plant(t, "1.1.0", f.schema("1.1.0", unionProperties, rulesKey("note")))
		}},
		{"malformed rule under a bundled version", "malformed rule", func(t *testing.T, f *unionFixture) {
			f.plant(t, "1.1.0", f.schema("1.1.0", unionProperties, rulesKey("note")))
			f.bundle(t, map[string][]byte{"1.1.0": f.schema("1.1.0", unionProperties, "")})
		}},
		{"schema does not compile", "compile tenant schema", func(t *testing.T, f *unionFixture) {
			f.plant(t, "1.1.0", []byte(`{"type":12}`))
		}},
	}
}

func TestPush_UnusableStoredSchemaIsRefusedForGood(t *testing.T) {
	for _, c := range brokenSchemas() {
		t.Run(c.name, func(t *testing.T) {
			f := newUnionFixture(t)
			c.plant(t, f)
			svc := ingest.New(f.app, f.boot(t, f.app))

			_, decision, err := svc.Process(dbtest.WithTenantCtx(t, f.tenant), f.record(t, samplePayload()),
				credstore.Credential{ID: "test", TenantID: f.tenant})
			if !errors.Is(err, ingest.ErrSchemaUnusable) || decision != ingest.DecisionRejectedSchemaUnusable {
				t.Fatalf("decision = %v, err = %v", decision, err)
			}
			if errors.Is(err, ingest.ErrRegistryUnavailable) || errors.Is(err, ingest.ErrValidation) {
				t.Errorf("err = %v matches another refusal", err)
			}
			if got := f.stored(t, f.tenant); len(got) != 0 {
				t.Errorf("stored = %v, want nothing", got)
			}
			var reason string
			if err := f.admin.QueryRow(context.Background(), `
				SELECT reason_code FROM evidence_audit_log
				WHERE tenant_id = $1 AND decision = 'rejected_schema_unusable'`, f.tenant).Scan(&reason); err != nil {
				t.Fatalf("audit row: %v", err)
			}
			if !strings.Contains(reason, c.cause) {
				t.Errorf("reason = %q, want it to name %q", reason, c.cause)
			}
		})
	}
}

// A tenant-only kind is read on the caller's transaction too, so a one
// connection pool is enough.
func TestPush_UnusableStoredSchemaInsideACallerTx(t *testing.T) {
	f := newUnionFixture(t)
	f.plant(t, "1.1.0", f.schema("1.1.0", unionProperties, rulesKey("$.note")))
	cfg := f.app.Config().Copy()
	cfg.MaxConns = 1
	one, err := pgxpool.NewWithConfig(context.Background(), cfg)
	if err != nil {
		t.Fatalf("pool: %v", err)
	}
	defer one.Close()

	svc := ingest.New(one, f.boot(t, one))
	ctx, cancel := context.WithTimeout(dbtest.WithTenantCtx(t, f.tenant), 10*time.Second)
	defer cancel()
	ctx, _ = ingest.WithAuditOutbox(ctx)
	if err := pgx.BeginTxFunc(ctx, one, pgx.TxOptions{}, func(tx pgx.Tx) error {
		if err := tenancy.ApplyTenant(ctx, tx); err != nil {
			return err
		}
		_, _, err := svc.ProcessInTx(ctx, tx, f.record(t, samplePayload()),
			credstore.Credential{ID: "test", TenantID: f.tenant}, ingest.LedgerOptions{})
		return err
	}); err != nil {
		t.Fatalf("ProcessInTx on one connection: %v", err)
	}
	assertPayload(t, f.onlyStored(t, f.tenant), []string{"plain-note-value"}, []string{"keep-ref"})
}

// A replica can still hold a registration in its cache after the row is
// gone. The rules are read from the database, so the push is refused.
func TestPush_DeletedRegistrationStillCachedIsRefused(t *testing.T) {
	f := newUnionFixture(t)
	f.plant(t, "1.1.0", f.schema("1.1.0", unionProperties, rulesKey("$.note")))
	reg := f.boot(t, f.app)
	svc := ingest.New(f.app, reg)
	if err := f.push(t, svc, f.tenant); err != nil {
		t.Fatalf("first push: %v", err)
	}
	if _, err := f.admin.Exec(context.Background(),
		`DELETE FROM evidence_kind_schemas WHERE tenant_id = $1 AND kind = $2`, f.tenant, f.kind); err != nil {
		t.Fatalf("delete: %v", err)
	}
	if ok, err := reg.LookupRegistered(context.Background(), f.tenant, f.kind, "1.1.0"); err != nil || !ok {
		t.Fatalf("cached registration = %v, %v; want still cached", ok, err)
	}

	_, decision, err := svc.Process(dbtest.WithTenantCtx(t, f.tenant), f.record(t, samplePayload()),
		credstore.Credential{ID: "test", TenantID: f.tenant})
	if !errors.Is(err, ingest.ErrUnknownKind) || decision != ingest.DecisionRejectedUnknownKind {
		t.Fatalf("decision = %v, err = %v", decision, err)
	}
	if got := f.stored(t, f.tenant); len(got) != 1 {
		t.Errorf("ledger rows = %d, want 1", len(got))
	}
	var refusals int
	if err := f.admin.QueryRow(context.Background(), `
		SELECT count(*) FROM evidence_audit_log
		WHERE tenant_id = $1 AND decision = 'rejected_unknown_kind'`, f.tenant).Scan(&refusals); err != nil {
		t.Fatalf("audit rows: %v", err)
	}
	if refusals != 1 {
		t.Errorf("audit rows = %d, want 1", refusals)
	}
}
