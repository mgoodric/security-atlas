package writeproposals

import (
	"context"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"google.golang.org/protobuf/encoding/protojson"

	evidencev1 "github.com/mgoodric/security-atlas/gen/proto/evidence/v1"
	"github.com/mgoodric/security-atlas/internal/api/credstore"
	"github.com/mgoodric/security-atlas/internal/canonjson"
	"github.com/mgoodric/security-atlas/internal/db/dbx"
	"github.com/mgoodric/security-atlas/internal/evidence/ingest"
	"github.com/mgoodric/security-atlas/internal/evidence/redact"
)

type redactsAttestor struct{}

func (redactsAttestor) ProcessInTx(context.Context, pgx.Tx, *evidencev1.EvidenceRecord, credstore.Credential, ingest.LedgerOptions) (ingest.Receipt, ingest.Decision, error) {
	return ingest.Receipt{}, ingest.DecisionAccepted, nil
}

func (redactsAttestor) Redact(_ context.Context, _ string, rec *evidencev1.EvidenceRecord) error {
	out, err := redact.Apply(rec.Payload, []string{"$.attestor"})
	rec.Payload = out
	return err
}

// A record written before a rule applied to it is still the proposal's own.
func TestRecordedAsAcceptsARecordStoredBeforeARule(t *testing.T) {
	t.Parallel()
	p := Proposal{ID: uuid.New(), ToolName: ToolPushEvidence, ToolInput: []byte(`{"control_id":"` + uuid.NewString() +
		`","kind":"manual.attestation.v1","result":"pass","observed_at":"2026-01-02T03:04:05Z",` +
		`"payload":` + recordedPayload + `}`)}
	want, err := pushEvidenceRecord(p)
	if err != nil {
		t.Fatalf("build: %v", err)
	}
	payload, err := protojson.Marshal(want.GetPayload())
	if err != nil {
		t.Fatal(err)
	}
	scope, err := canonjson.MarshalCanonicalScope(want.GetScope())
	if err != nil {
		t.Fatal(err)
	}
	by := want.GetSourceAttribution()
	kind, version := want.GetEvidenceKind(), want.GetSchemaVersion()
	nanos := want.GetObservedAt().AsTime().Truncate(time.Microsecond).UnixNano()
	row := dbx.EvidenceRecord{
		EvidenceKind: &kind, SchemaVersion: &version, ControlRef: want.GetControlId(),
		Result: dbx.EvidenceResultPass, ObservedAtNanos: &nanos, ScopeCanonical: scope,
		Payload: payload, PayloadUri: want.PayloadUri,
		SourceAttribution: []byte(`{"actor_type":"` + by.GetActorType() + `","actor_id":"` + by.GetActorId() +
			`","session_id":"` + by.GetSessionId() + `"}`),
	}
	wrote, err := recordedAs(context.Background(), redactsAttestor{}, p, want, row)
	if err != nil || !wrote {
		t.Fatalf("recordedAs = %v, %v; want true", wrote, err)
	}
}
