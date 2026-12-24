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

const recordedPayload = `{"attestor":"a","statement":"s","count":3,"ratio":0.5,"none":null,` +
	`"nested":{"ok":true,"list":[1,"two",{"token":"t"}]}}`

func TestWroteRecord(t *testing.T) {
	t.Parallel()
	p := Proposal{ID: uuid.New(), ToolName: ToolPushEvidence, ToolInput: []byte(`{"control_id":"` + uuid.NewString() +
		`","kind":"manual.attestation.v1","result":"pass","observed_at":"2026-01-02T03:04:05Z",` +
		`"payload":` + recordedPayload + `}`)}
	// payload replaces one value of recordedPayload, named by a path of
	// object keys and list indexes.
	payload := func(value any, path ...any) func(*evidencev1.EvidenceRecord) {
		return func(r *evidencev1.EvidenceRecord) {
			m := r.Payload.AsMap()
			var at any = m
			for _, step := range path[:len(path)-1] {
				if k, ok := step.(string); ok {
					at = at.(map[string]any)[k]
				} else {
					at = at.([]any)[step.(int)]
				}
			}
			if k, ok := path[len(path)-1].(string); ok {
				at.(map[string]any)[k] = value
			} else {
				at.([]any)[path[len(path)-1].(int)] = value
			}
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
		"stored marker":            {payload(redact.Marker, "attestor"), false},
		"stored nested marker":     {payload(redact.Marker, "nested", "list", 2, "token"), false},
		"marker for a list":        {payload(redact.Marker, "nested", "list"), false},
		"other payload value":      {payload("b", "attestor"), false},
		"extra payload field":      {payload("y", "x"), false},
		"other integer":            {payload(4, "count"), false},
		"other fraction":           {payload(0.25, "ratio"), false},
		"number as text":           {payload("3", "count"), false},
		"null replaced":            {payload(false, "none"), false},
		"other nested value":       {payload(false, "nested", "ok"), false},
		"other list element":       {payload("three", "nested", "list", 1), false},
		"shorter list":             {payload([]any{1, "two"}, "nested", "list"), false},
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
