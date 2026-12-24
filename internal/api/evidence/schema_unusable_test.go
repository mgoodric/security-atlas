package evidence

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	"github.com/mgoodric/security-atlas/internal/evidence/ingest"
)

// A broken registration is refused with a 4xx on both transports, never as
// retryable or internal.
func TestSchemaUnusable_PushAnswers422(t *testing.T) {
	t.Parallel()
	err := fmt.Errorf("%w: redaction rules x/1.0.0", ingest.ErrSchemaUnusable)
	rec := httptest.NewRecorder()
	writeBatchError(rec, 0, ingest.DecisionRejectedSchemaUnusable, err)
	if rec.Code != http.StatusUnprocessableEntity {
		t.Fatalf("HTTP status = %d, want 422", rec.Code)
	}
	var body errorBody
	if jerr := json.Unmarshal(rec.Body.Bytes(), &body); jerr != nil || body.Code != "schema_unusable" {
		t.Fatalf("HTTP body = %s (%v), want code schema_unusable", rec.Body.String(), jerr)
	}
	if got := status.Code(decisionToGRPC(ingest.DecisionRejectedSchemaUnusable, err)); got != codes.FailedPrecondition {
		t.Fatalf("gRPC code = %s, want FailedPrecondition", got)
	}
}
