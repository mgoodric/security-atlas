package controls

import (
	"net/http"
	"testing"

	"github.com/mgoodric/security-atlas/internal/evidence/ingest"
)

func TestSchemaUnusable_AttestAnswers422(t *testing.T) {
	t.Parallel()
	if got := ingestErrorToStatus(ingest.ErrSchemaUnusable); got != http.StatusUnprocessableEntity {
		t.Fatalf("status = %d, want 422", got)
	}
}
