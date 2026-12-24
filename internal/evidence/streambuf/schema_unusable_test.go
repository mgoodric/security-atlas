package streambuf

import (
	"testing"

	"github.com/mgoodric/security-atlas/internal/evidence/ingest"
)

func TestIsPoisonSchemaUnusable(t *testing.T) {
	t.Parallel()
	if !isPoison(ingest.DecisionRejectedSchemaUnusable) {
		t.Error("a refusal for an unusable schema must not be redelivered")
	}
	if isPoison(ingest.DecisionRejectedInternalError) {
		t.Error("a failed lookup must stay retryable")
	}
}
