//go:build integration

package mcpwriteproposals_test

import (
	"context"
	"net/http"
	"strings"
	"testing"
)

// A proposal whose kind's stored rules are broken cannot be confirmed, and
// can still be withdrawn or rejected.
func TestProposal_UnusableSchemaStaysClosable(t *testing.T) {
	f := newFiling(t)
	f.registerWidget()
	for _, verb := range []string{"withdraw", "reject"} {
		bearer := f.userJWT
		if verb == "reject" {
			bearer = f.adminJWT
		}
		f.setRules(`["$.api_key"]`)
		id := f.filedID(f.userJWT, "push_evidence", f.widget("acme.widget.v1", "ok-x"))
		recordID := f.written(id, "push_evidence", "acme.widget.v1", `{"api_key":"ok-x","label":"kept-label"}`)
		f.setRules(`["api_key"]`)

		status, body := f.post(f.adminJWT, id, "confirm", "")
		if status != http.StatusUnprocessableEntity || !strings.Contains(body, `"schema_unusable"`) {
			t.Errorf("confirm: %d %s; want 422 schema_unusable", status, body)
		}
		if status, body = f.post(bearer, id, verb, ""); status != http.StatusOK {
			t.Errorf("%s: %d %s; want 200", verb, status, body)
		}
		f.keptAndNamed(id, recordID, recordID)
	}
}

func (f filing) setRules(rules string) {
	f.t.Helper()
	if _, err := f.admin.Exec(context.Background(), `
		UPDATE evidence_kind_schemas SET schema_json = jsonb_set(schema_json, '{x-redaction-rules}', $2::jsonb)
		WHERE tenant_id = $1`, f.tenant, rules); err != nil {
		f.t.Fatalf("set rules: %v", err)
	}
}
