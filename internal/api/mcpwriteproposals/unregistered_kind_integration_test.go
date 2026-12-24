//go:build integration

// A proposal whose evidence kind is no longer registered, with a record
// already under its key.

package mcpwriteproposals_test

import (
	"context"
	"fmt"
	"net/http"
	"strings"
	"testing"

	"github.com/mgoodric/security-atlas/internal/api/schemaregistry"
)

func TestProposal_UnregisteredKindStaysClosable(t *testing.T) {
	f := newFiling(t)
	for _, recorded := range []string{"acme.widget.v1", "manual.attestation.v1"} {
		for verb, bearer := range map[string]string{"withdraw": f.userJWT, "reject": f.adminJWT} {
			// A second registry writes the records, so the server never
			// caches the kind that is removed below.
			other := f
			other.reg = schemaregistry.NewService(f.admin)
			other.registerWidget()
			// Filed as a kind the server knows, then renamed, so it has a filer.
			id := f.filedID(f.userJWT, "push_evidence", fmt.Sprintf(
				`{"control_id":%q,"kind":"manual.attestation.v1","result":"pass","payload":{"attestor":"a","statement":"s"}}`, f.controlID))
			if _, err := f.admin.Exec(context.Background(), `UPDATE mcp_write_proposals SET tool_input = $2 WHERE id = $1`,
				id, f.widget("acme.widget.v1", "ok-"+marked)); err != nil {
				t.Fatalf("rename: %v", err)
			}
			var recordID, wantLogged string
			if recorded == "manual.attestation.v1" {
				// Not what the proposal writes, so the decision does not name it.
				recordID = f.written(id, "push_evidence", recorded, `{"attestor":"a","statement":"s"}`)
			} else {
				recordID = other.written(id, "push_evidence", recorded, `{"api_key":"ok-x","label":"kept-label"}`)
				wantLogged = recordID
			}
			if _, err := f.admin.Exec(context.Background(),
				`DELETE FROM evidence_kind_schemas WHERE tenant_id = $1`, f.tenant); err != nil {
				t.Fatalf("unregister: %v", err)
			}

			refusals := func() int {
				return f.count(`SELECT count(*) FROM evidence_audit_log
					WHERE tenant_id = $1 AND decision = 'rejected_unknown_kind'`, f.tenant)
			}
			before := refusals()
			status, body := f.post(f.adminJWT, id, "confirm", "")
			if status != http.StatusBadRequest || !strings.Contains(body, `"unknown_evidence_kind"`) {
				t.Errorf("confirm, record %s: %d %s; want 400 unknown_evidence_kind", recorded, status, body)
			}
			f.read("confirm", body)
			if got := refusals() - before; got != 1 {
				t.Errorf("confirm, record %s: %d evidence_audit_log refusals; want 1", recorded, got)
			}
			status, body = f.post(bearer, id, verb, "")
			if status != http.StatusOK {
				t.Errorf("%s, record %s: %d %s; want 200", verb, recorded, status, body)
			}
			f.keptAndNamed(id, recordID, wantLogged)
		}
	}
}

// keptAndNamed checks that deciding proposal id left the record in the
// ledger, and which record id the decision's audit row carries.
func (f filing) keptAndNamed(id, recordID, wantLogged string) {
	f.t.Helper()
	if n := f.count(`SELECT count(*) FROM evidence_records WHERE tenant_id = $1 AND id = $2`, f.tenant, recordID); n != 1 {
		f.t.Errorf("record %s: %d in the ledger; want 1", recordID, n)
	}
	got := f.scalar(`SELECT coalesce(after->>'recorded_evidence_id', '') FROM me_audit_log
		WHERE tenant_id = $1 AND after->>'proposal_id' = $2`, f.tenant, id)
	if got != wantLogged {
		f.t.Errorf("recorded_evidence_id = %q; want %q", got, wantLogged)
	}
}

// An earlier build took input no record can be built from today.
func TestProposal_UnbuildableInputNamesItsRecord(t *testing.T) {
	f := newFiling(t)
	for verb, bearer := range map[string]string{"withdraw": f.userJWT, "reject": f.adminJWT} {
		id := f.filedID(f.userJWT, "push_evidence", fmt.Sprintf(
			`{"control_id":%q,"kind":"manual.attestation.v1","result":"pass","payload":{"attestor":"a","statement":"s"}}`, f.controlID))
		recordID := f.written(id, "push_evidence", "manual.attestation.v1", `{"attestor":"a","statement":"s"}`)
		if _, err := f.admin.Exec(context.Background(),
			`UPDATE mcp_write_proposals SET tool_input = '{}' WHERE id = $1`, id); err != nil {
			t.Fatalf("empty input: %v", err)
		}
		if status, body := f.post(bearer, id, verb, ""); status != http.StatusOK {
			t.Errorf("%s: %d %s; want 200", verb, status, body)
		}
		f.keptAndNamed(id, recordID, recordID)
	}
}
