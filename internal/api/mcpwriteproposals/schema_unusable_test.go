package mcpwriteproposals

import (
	"fmt"
	"net/http"
	"testing"

	"github.com/mgoodric/security-atlas/internal/evidence/ingest"
)

func TestSchemaUnusable_ConfirmAnswers422(t *testing.T) {
	t.Parallel()
	status, code, ok := applyErrStatus(fmt.Errorf("apply push_evidence: %w", ingest.ErrSchemaUnusable))
	if !ok || status != http.StatusUnprocessableEntity || code != "schema_unusable" {
		t.Fatalf("got %d %q %v, want 422 schema_unusable", status, code, ok)
	}
}
