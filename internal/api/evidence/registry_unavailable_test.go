package evidence

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	"github.com/mgoodric/security-atlas/internal/evidence/ingest"
)

func TestRegistryUnavailableIsRetryable(t *testing.T) {
	t.Parallel()
	err := fmt.Errorf("%w: redaction lookup failed", ingest.ErrRegistryUnavailable)
	if got := status.Code(decisionToGRPC(ingest.DecisionRejectedInternalError, err)); got != codes.Unavailable {
		t.Errorf("gRPC code = %v, want Unavailable", got)
	}
	w := httptest.NewRecorder()
	writeBatchError(w, 0, ingest.DecisionRejectedInternalError, err)
	if w.Code != http.StatusServiceUnavailable {
		t.Errorf("HTTP status = %d, want 503", w.Code)
	}
}
