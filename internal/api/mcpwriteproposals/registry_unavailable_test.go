package mcpwriteproposals

import (
	"fmt"
	"net/http"
	"testing"

	"github.com/mgoodric/security-atlas/internal/evidence/ingest"
)

func TestApplyErrStatusRegistryUnavailable(t *testing.T) {
	t.Parallel()
	status, _, ok := applyErrStatus(fmt.Errorf("apply: %w: redaction lookup failed", ingest.ErrRegistryUnavailable))
	if !ok || status != http.StatusServiceUnavailable {
		t.Errorf("status = %d, %v; want 503", status, ok)
	}
}
