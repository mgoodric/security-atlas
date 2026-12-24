//go:build integration

// Confirm adopts a record already under a proposal's key only when it holds
// what the proposal writes.

package writeproposals_test

import (
	"context"
	"encoding/json"
	"errors"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"google.golang.org/protobuf/types/known/structpb"
	"google.golang.org/protobuf/types/known/timestamppb"

	evidencev1 "github.com/mgoodric/security-atlas/gen/proto/evidence/v1"
	"github.com/mgoodric/security-atlas/internal/api/credstore"
	"github.com/mgoodric/security-atlas/internal/dbtest"
	"github.com/mgoodric/security-atlas/internal/evidence/ingest"
	"github.com/mgoodric/security-atlas/internal/evidence/redact"
	"github.com/mgoodric/security-atlas/internal/mcp/writeproposals"
	"github.com/mgoodric/security-atlas/internal/tenancy"
)

func TestConfirm_RecordUnderTheProposalKey(t *testing.T) {
	admin, svc, store, tenant := ingestHarness(t)
	ctx, cred := approverCtx(t, tenant)
	app := dbtest.NewAppPool(t)
	controlID := seedControl(t, admin, tenant)

	for name, tc := range map[string]struct {
		statement string
		uri       string
		adopted   bool
	}{
		"same content":      {statement: "proposed", adopted: true},
		"other payload":     {statement: "something else"},
		"unruled marker":    {statement: redact.Marker},
		"added payload uri": {statement: "proposed", uri: "s3://sample-bucket/sample"},
	} {
		t.Run(name, func(t *testing.T) {
			in, _ := json.Marshal(map[string]any{
				"control_id": controlID.String(),
				"kind":       "manual.attestation.v1",
				"result":     "pass",
				"payload":    map[string]any{"attestor": "ops", "statement": "proposed"},
			})
			create := validCreate()
			create.ToolName = writeproposals.ToolPushEvidence
			create.ToolInput = in
			p, err := store.Create(ctx, create)
			if err != nil {
				t.Fatalf("Create: %v", err)
			}
			payload, _ := structpb.NewStruct(map[string]any{"attestor": "ops", "statement": tc.statement})
			rec := &evidencev1.EvidenceRecord{
				IdempotencyKey: "mcp-proposal:" + p.ID.String(),
				EvidenceKind:   "manual.attestation.v1",
				SchemaVersion:  "1.0.0",
				ControlId:      controlID.String(),
				Scope:          []*evidencev1.ScopeDimension{{Key: "mcp_tool", Values: []string{"push_evidence"}}},
				ObservedAt:     timestamppb.Now(),
				Result:         evidencev1.Result_RESULT_PASS,
				Payload:        payload,
				SourceAttribution: &evidencev1.SourceAttribution{
					ActorType: "system", ActorId: "mcp.push_evidence", SessionId: p.ID.String(),
				},
			}
			if tc.uri != "" {
				rec.PayloadUri = &tc.uri
			}
			// Stored the way an earlier build could have left it.
			seedKeyedRecord(t, ctx, app, svc, rec, cred)
			before := countLedger(t, admin, tenant)

			confirmed, err := store.Confirm(ctx, p.ID, cred.ID)
			if n := countLedger(t, admin, tenant); n != before {
				t.Fatalf("evidence_records %d -> %d on confirm, want unchanged", before, n)
			}
			if tc.adopted {
				if err != nil || confirmed.State != writeproposals.StateApplied {
					t.Fatalf("Confirm = (%q, %v), want applied", confirmed.State, err)
				}
				return
			}
			if !errors.Is(err, ingest.ErrIdempotencyMismatch) {
				t.Fatalf("Confirm err = %v, want ingest.ErrIdempotencyMismatch", err)
			}
			refused := 0
			for _, row := range auditRowsFor(t, admin, tenant, rec.IdempotencyKey) {
				if row.Decision == "rejected_idempotency_mismatch" && row.CredentialID == cred.ID {
					refused++
				}
			}
			if refused != 1 {
				t.Fatalf("rejected_idempotency_mismatch audit rows = %d, want 1", refused)
			}
			got, err := store.Get(ctx, p.ID)
			if err != nil || got.State != writeproposals.StateAIProposed {
				t.Fatalf("state = %q (%v), want ai_proposed", got.State, err)
			}
			if _, err := store.Reject(ctx, p.ID, "sample reason"); err != nil {
				t.Fatalf("Reject: %v", err)
			}
		})
	}
}

// A kind's redaction rules apply to the proposed record before it is
// compared, so a record stored redacted is still the proposal's own.
func TestConfirm_RecordOfARedactingKind(t *testing.T) {
	admin, svc, store, tenant := ingestHarness(t)
	t.Cleanup(func() {
		if _, err := admin.Exec(context.Background(), `DELETE FROM evidence_kind_schemas WHERE tenant_id = $1`, tenant); err != nil {
			t.Logf("cleanup: %v", err)
		}
	})
	ctx, cred := approverCtx(t, tenant)
	app := dbtest.NewAppPool(t)
	controlID := seedControl(t, admin, tenant)
	if _, err := admin.Exec(ctx, `
		INSERT INTO evidence_kind_schemas
			(id, tenant_id, kind, semver, major, minor, patch, schema_json, owner, default_scf_anchors, created_by)
		VALUES (gen_random_uuid(), $1, 'sample.redacted.v1', '1.0.0', 1, 0, 0, $2::jsonb, 'sample', '{}', 'sample')
	`, tenant, `{"type":"object","x-redaction-rules":["$.hidden"]}`); err != nil {
		t.Fatalf("seed schema: %v", err)
	}

	for name, tc := range map[string]struct {
		label   string
		adopted bool
	}{
		"same content":               {label: "proposed", adopted: true},
		"other value outside a rule": {label: "something else"},
	} {
		t.Run(name, func(t *testing.T) {
			in, _ := json.Marshal(map[string]any{
				"control_id": controlID.String(),
				"kind":       "sample.redacted.v1",
				"result":     "pass",
				"payload":    map[string]any{"hidden": "sample value", "label": "proposed"},
			})
			create := validCreate()
			create.ToolName = writeproposals.ToolPushEvidence
			create.ToolInput = in
			p, err := store.Create(ctx, create)
			if err != nil {
				t.Fatalf("Create: %v", err)
			}
			payload, _ := structpb.NewStruct(map[string]any{"hidden": "sample value", "label": tc.label})
			rec := &evidencev1.EvidenceRecord{
				IdempotencyKey: "mcp-proposal:" + p.ID.String(),
				EvidenceKind:   "sample.redacted.v1",
				SchemaVersion:  "1.0.0",
				ControlId:      controlID.String(),
				Scope:          []*evidencev1.ScopeDimension{{Key: "mcp_tool", Values: []string{"push_evidence"}}},
				ObservedAt:     timestamppb.Now(),
				Result:         evidencev1.Result_RESULT_PASS,
				Payload:        payload,
				SourceAttribution: &evidencev1.SourceAttribution{
					ActorType: "system", ActorId: "mcp.push_evidence", SessionId: p.ID.String(),
				},
			}
			seedKeyedRecord(t, ctx, app, svc, rec, cred)

			if tc.adopted {
				if _, err := store.Reject(ctx, p.ID, "sample reason"); !errors.Is(err, writeproposals.ErrEvidenceRecorded) {
					t.Fatalf("Reject err = %v, want ErrEvidenceRecorded", err)
				}
				confirmed, err := store.Confirm(ctx, p.ID, cred.ID)
				if err != nil || confirmed.State != writeproposals.StateApplied {
					t.Fatalf("Confirm = (%q, %v), want applied", confirmed.State, err)
				}
				return
			}
			if _, err := store.Confirm(ctx, p.ID, cred.ID); !errors.Is(err, ingest.ErrIdempotencyMismatch) {
				t.Fatalf("Confirm err = %v, want ingest.ErrIdempotencyMismatch", err)
			}
			if _, err := store.Reject(ctx, p.ID, "sample reason"); err != nil {
				t.Fatalf("Reject: %v", err)
			}
		})
	}
}

// seedKeyedRecord writes rec under a proposal key, which only the appliers
// and these tests may do.
func seedKeyedRecord(t *testing.T, ctx context.Context, app *pgxpool.Pool, svc *ingest.Service,
	rec *evidencev1.EvidenceRecord, cred credstore.Credential) {
	t.Helper()
	ctx, _ = ingest.WithAuditOutbox(ctx)
	if err := pgx.BeginTxFunc(ctx, app, pgx.TxOptions{}, func(tx pgx.Tx) error {
		if err := tenancy.ApplyTenant(ctx, tx); err != nil {
			return err
		}
		_, _, err := svc.ProcessInTx(ctx, tx, rec, cred, ingest.LedgerOptions{ProposalKey: true})
		return err
	}); err != nil {
		t.Fatalf("seed record: %v", err)
	}
}
