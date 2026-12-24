package ingest

import (
	"context"
	"errors"
	"math"
	"testing"
	"time"

	"google.golang.org/protobuf/types/known/structpb"
	"google.golang.org/protobuf/types/known/timestamppb"

	evidencev1 "github.com/mgoodric/security-atlas/gen/proto/evidence/v1"
)

func TestCheck_PayloadMarshalErrorIsFixedText(t *testing.T) {
	t.Parallel()
	rec := &evidencev1.EvidenceRecord{
		IdempotencyKey: "k", EvidenceKind: "k.v1", SchemaVersion: "1.0.0", ControlId: "c",
		Scope:      []*evidencev1.ScopeDimension{{Key: "env", Values: []string{"test"}}},
		ObservedAt: timestamppb.Now(), Result: evidencev1.Result_RESULT_PASS,
		SourceAttribution: &evidencev1.SourceAttribution{ActorType: "system", ActorId: "a"},
		Payload:           &structpb.Struct{Fields: map[string]*structpb.Value{"n": structpb.NewNumberValue(math.Inf(1))}},
	}
	err := (&Service{clock: time.Now}).Check(context.Background(), "t", rec)
	const want = "ingest: payload failed schema validation: payload marshal failed"
	if !errors.Is(err, ErrValidation) || err.Error() != want {
		t.Errorf("err = %v, want %q", err, want)
	}
}
