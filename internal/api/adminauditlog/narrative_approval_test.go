package adminauditlog

import (
	"testing"

	"github.com/mgoodric/security-atlas/internal/audit/unifiedlog"
)

// A record that does not parse reaches a tenant admin as stored and nobody
// else.
func TestNarrativeApproval_UnreadableRecord(t *testing.T) {
	t.Parallel()
	for _, payload := range []string{`{"reason":"not json"}`, `{"reason":"null"}`, `{}`, `[`} {
		e := unifiedlog.Entry{Kind: unifiedlog.KindDecision, PayloadJSON: []byte(payload)}
		admin := &payloadGate{admin: true}
		if got := string(admin.narrativeApproval(e)); got != payload {
			t.Errorf("admin, %s: got %q", payload, got)
		}
		reader := &payloadGate{allowed: map[string]bool{"admin/audit-log": true, "audit-periods/": true}}
		if got := reader.narrativeApproval(e); got != nil {
			t.Errorf("reader, %s: got %q, want none", payload, got)
		}
	}
}
