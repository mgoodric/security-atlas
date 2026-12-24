//go:build integration

// The reserved idempotency_key prefix is refused on every push transport,
// before anything is published or written.

package evidence_test

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/types/known/structpb"
	"google.golang.org/protobuf/types/known/timestamppb"

	evidencev1 "github.com/mgoodric/security-atlas/gen/proto/evidence/v1"
	"github.com/mgoodric/security-atlas/internal/api/authctx"
	"github.com/mgoodric/security-atlas/internal/api/credstore"
	apievidence "github.com/mgoodric/security-atlas/internal/api/evidence"
	"github.com/mgoodric/security-atlas/internal/dbtest"
	"github.com/mgoodric/security-atlas/internal/evidence/ingest"
)

const reservedKey = "mcp-proposal:00000000-0000-0000-0000-0000000000aa"

func TestEvidencePush_ReservedKeyRefusedOnEveryTransport(t *testing.T) {
	admin := dbtest.NewMigratePool(t)
	app := dbtest.NewAppPool(t)
	tenant := dbtest.SeedTenant(t, admin, "evidence_audit_log", "evidence_records")
	svc := ingest.New(app, allowAllValidator{})
	cred := credstore.Credential{ID: "key_push", TenantID: tenant}
	ctx := authctx.WithCredential(context.Background(), cred)

	refusals := func() (n int) {
		t.Helper()
		if err := admin.QueryRow(context.Background(), `
			SELECT count(*) FROM evidence_audit_log
			WHERE tenant_id = $1 AND idempotency_key = $2
			  AND credential_id = $3 AND decision = 'rejected_validation'
		`, tenant, reservedKey, cred.ID).Scan(&n); err != nil {
			t.Fatalf("count audit rows: %v", err)
		}
		return n
	}

	pub := &countingPublisher{}
	for name, handler := range map[string]*apievidence.HTTPHandler{
		"direct":    apievidence.NewHTTPHandler(svc, 0),
		"publisher": apievidence.NewHTTPHandler(svc, 0).WithPublisher(pub),
	} {
		req := httptest.NewRequest(http.MethodPost, "/v1/evidence:push", strings.NewReader(pushBody(reservedKey))).WithContext(ctx)
		rr := httptest.NewRecorder()
		before := refusals()
		handler.PushHTTP(rr, req)
		if rr.Code != http.StatusBadRequest || !strings.Contains(rr.Body.String(), "reserved_idempotency_key") {
			t.Errorf("%s: status %d body %s, want 400 reserved_idempotency_key", name, rr.Code, rr.Body.String())
		}
		if n := refusals() - before; n != 1 {
			t.Errorf("%s: refusal audit rows = %d, want 1", name, n)
		}
	}
	if pub.calls != 0 {
		t.Errorf("publisher got %d records, want 0", pub.calls)
	}

	payload, err := structpb.NewStruct(map[string]any{"tool": "semgrep"})
	if err != nil {
		t.Fatal(err)
	}
	_, err = apievidence.New(svc, nil, nil).Push(ctx, &evidencev1.PushRequest{Record: &evidencev1.EvidenceRecord{
		IdempotencyKey: reservedKey,
		EvidenceKind:   "sast.scan_result.v1",
		SchemaVersion:  "1.0.0",
		ControlId:      "scf:VPM-06",
		Scope:          []*evidencev1.ScopeDimension{{Key: "environment", Values: []string{"prod"}}},
		ObservedAt:     timestamppb.Now(),
		Result:         evidencev1.Result_RESULT_PASS,
		Payload:        payload,
		SourceAttribution: &evidencev1.SourceAttribution{
			ActorType: "service_account", ActorId: "sample",
		},
	}})
	if status.Code(err) != codes.InvalidArgument {
		t.Errorf("grpc: err = %v, want InvalidArgument", err)
	}
	if n := countEvidenceRecords(t, admin, tenant); n != 0 {
		t.Errorf("evidence_records = %d, want 0", n)
	}
}
