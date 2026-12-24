package controls

import (
	"fmt"
	"net/http"
	"testing"

	"github.com/mgoodric/security-atlas/internal/evidence/ingest"
	"github.com/mgoodric/security-atlas/internal/evidence/redact"
)

func TestStoredBasisWithRedactedFields(t *testing.T) {
	t.Parallel()
	for name, c := range map[string]struct {
		payload string
		want    attestBasis
	}{
		"stored":            {`{"authorized_by":"admin","self_assigned_owner":true}`, attestBasis{AuthorizedBy: "admin", SelfAssigned: true}},
		"absent":            {`{}`, attestBasis{}},
		"redacted self":     {`{"authorized_by":"admin","self_assigned_owner":"` + redact.Marker + `"}`, attestBasis{AuthorizedBy: "admin", SelfAssigned: true}},
		"redacted approval": {`{"authorized_by":"` + redact.Marker + `"}`, attestBasis{}},
	} {
		got, err := storedBasis([]byte(c.payload))
		if err != nil || got != c.want {
			t.Errorf("%s: %+v, %v; want %+v", name, got, err, c.want)
		}
	}
}

func TestAttestRegistryUnavailableIsRetryable(t *testing.T) {
	t.Parallel()
	err := fmt.Errorf("%w: redaction lookup failed", ingest.ErrRegistryUnavailable)
	if got := ingestErrorToStatus(err); got != http.StatusServiceUnavailable {
		t.Errorf("status = %d, want 503", got)
	}
}
