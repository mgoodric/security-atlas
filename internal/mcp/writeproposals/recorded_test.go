package writeproposals

import (
	"testing"
	"time"

	"github.com/google/uuid"
	"google.golang.org/protobuf/types/known/structpb"
	"google.golang.org/protobuf/types/known/timestamppb"

	evidencev1 "github.com/mgoodric/security-atlas/gen/proto/evidence/v1"
	"github.com/mgoodric/security-atlas/internal/evidence/redact"
)

func TestWroteRecord(t *testing.T) {
	t.Parallel()
	p := Proposal{ID: uuid.New(), ToolName: ToolPushEvidence, ToolInput: []byte(`{"control_id":"` + uuid.NewString() +
		`","kind":"manual.attestation.v1","result":"pass","observed_at":"2026-01-02T03:04:05Z",` +
		`"payload":{"attestor":"a","statement":"s"}}`)}
	payload := func(m map[string]any) func(*evidencev1.EvidenceRecord) {
		return func(r *evidencev1.EvidenceRecord) {
			st, err := structpb.NewStruct(m)
			if err != nil {
				t.Fatalf("payload: %v", err)
			}
			r.Payload = st
		}
	}
	for name, tc := range map[string]struct {
		change func(*evidencev1.EvidenceRecord)
		want   bool
	}{
		"as the applier writes it": {func(*evidencev1.EvidenceRecord) {}, true},
		"redacted value":           {payload(map[string]any{"attestor": redact.Marker, "statement": "s"}), true},
		"other payload value":      {payload(map[string]any{"attestor": "b", "statement": "s"}), false},
		"extra payload field":      {payload(map[string]any{"attestor": "a", "statement": "s", "x": "y"}), false},
		"other kind":               {func(r *evidencev1.EvidenceRecord) { r.EvidenceKind = "other.v1" }, false},
		"other version":            {func(r *evidencev1.EvidenceRecord) { r.SchemaVersion = "2.0.0" }, false},
		"other control":            {func(r *evidencev1.EvidenceRecord) { r.ControlId = uuid.NewString() }, false},
		"other result":             {func(r *evidencev1.EvidenceRecord) { r.Result = evidencev1.Result_RESULT_FAIL }, false},
		"other scope":              {func(r *evidencev1.EvidenceRecord) { r.Scope = nil }, false},
		"other actor":              {func(r *evidencev1.EvidenceRecord) { r.SourceAttribution.ActorId = "x" }, false},
		"other time": {func(r *evidencev1.EvidenceRecord) {
			r.ObservedAt = timestamppb.New(r.ObservedAt.AsTime().Add(time.Second))
		}, false},
	} {
		want, err := pushEvidenceRecord(p)
		if err != nil {
			t.Fatalf("build: %v", err)
		}
		got, err := pushEvidenceRecord(p)
		if err != nil {
			t.Fatalf("build: %v", err)
		}
		tc.change(got)
		wrote, err := wroteRecord(p, want, got)
		if err != nil || wrote != tc.want {
			t.Errorf("%s: %v %v; want %v", name, wrote, err, tc.want)
		}
	}
}
