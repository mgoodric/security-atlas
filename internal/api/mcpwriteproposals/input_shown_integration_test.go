//go:build integration

// What a reader of a proposal gets for the fields its evidence kind redacts.

package mcpwriteproposals_test

import (
	"context"
	"fmt"
	"net/http"
	"strings"
	"testing"

	"github.com/mgoodric/security-atlas/internal/api/schemaregistry"
)

const (
	marked    = "zz-marked-7f3a"
	noteShown = "payload withheld: its redaction rules could not be applied"
)

func (f filing) registerWidget() {
	f.t.Helper()
	if _, err := f.reg.Register(context.Background(), schemaregistry.RegisterRequest{
		TenantID: f.tenant, Kind: "acme.widget.v1", Semver: "1.0.0", Owner: "acme",
		IsAdmin: true, HasCredential: true,
		SchemaJSON: []byte(`{"$schema":"https://json-schema.org/draft/2020-12/schema","type":"object",
			"x-redaction-rules":["$.api_key"],"additionalProperties":true,
			"properties":{"api_key":{"type":"string","pattern":"^ok-"}}}`),
	}); err != nil {
		f.t.Fatalf("register: %v", err)
	}
}

func (f filing) widget(kind, key string) string {
	return fmt.Sprintf(`{"control_id":%q,"kind":%q,"result":"pass","payload":{"api_key":%q,"label":"kept-label"}}`,
		f.controlID, kind, key)
}

func (f filing) scalar(sql string, args ...any) string {
	f.t.Helper()
	var out string
	if err := f.admin.QueryRow(context.Background(), sql, args...).Scan(&out); err != nil {
		f.t.Fatalf("query: %v", err)
	}
	return out
}

func (f filing) read(what, body string) {
	f.t.Helper()
	if strings.Contains(body, marked) {
		f.t.Errorf("%s carries the value: %s", what, body)
	}
}

func (f filing) get(bearer, id string) string {
	f.t.Helper()
	resp, raw := doJSON(f.t, http.MethodGet, f.url+"/"+id, bearer, "")
	if resp.StatusCode != http.StatusOK {
		f.t.Fatalf("get: %d %s", resp.StatusCode, raw)
	}
	return string(raw)
}

func TestProposalInput_ReadsAreRedactedAndApprovalUsesStored(t *testing.T) {
	f := newFiling(t)
	f.registerWidget()
	admin := f.admin3229()

	status, created := f.file(f.userJWT, "push_evidence", f.widget("acme.widget.v1", "ok-"+marked))
	if status != http.StatusCreated {
		t.Fatalf("file: %d %s", status, created)
	}
	f.read("create", created)
	id := f.scalar(`SELECT id::text FROM mcp_write_proposals WHERE tenant_id = $1`, f.tenant)

	for _, bearer := range []string{admin, f.userJWT} {
		body := f.get(bearer, id)
		f.read("get pending", body)
		if !strings.Contains(body, "kept-label") {
			t.Errorf("unredacted fields are gone: %s", body)
		}
		resp, raw := doJSON(t, http.MethodGet, f.url, bearer, "")
		if resp.StatusCode != http.StatusOK {
			t.Fatalf("list: %d", resp.StatusCode)
		}
		f.read("list", string(raw))
	}
	stored := `SELECT tool_input->'payload'->>'api_key' FROM mcp_write_proposals WHERE id = $1`
	if got := f.scalar(stored, id); got != "ok-"+marked {
		t.Fatalf("stored input = %q, want the original", got)
	}

	status, body := f.approve(admin, id, f.review(admin, id))
	if status != http.StatusOK {
		t.Fatalf("confirm: %d %s", status, body)
	}
	f.read("confirm", body)
	f.read("get applied", f.get(admin, id))
	if got := f.scalar(`SELECT payload->>'api_key' FROM evidence_records WHERE tenant_id = $1`, f.tenant); got != "<<REDACTED>>" {
		t.Errorf("ledger api_key = %q", got)
	}

	rejected := f.mustFile("push_evidence", f.widget("acme.widget.v1", "ok-"+marked))
	status, body = f.reject(admin, rejected, "no")
	if status != http.StatusOK {
		t.Fatalf("reject: %d %s", status, body)
	}
	f.read("reject", body)
	f.read("get rejected", f.get(admin, rejected))

	withdrawn := f.mustFile("push_evidence", f.widget("acme.widget.v1", "ok-"+marked))
	resp, raw := doJSON(t, http.MethodPost, f.url+"/"+withdrawn+"/withdraw", f.userJWT, "")
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("withdraw: %d %s", resp.StatusCode, raw)
	}
	f.read("withdraw", string(raw))
}

func TestProposalInput_UnknownKindIsWithheld(t *testing.T) {
	f := newFiling(t)
	admin := f.admin3229()
	id := f.pend("push_evidence", f.widget("acme.absent.v1", marked))

	body := f.get(admin, id)
	f.read("get", body)
	if !strings.Contains(body, `"payload_withheld":"`+noteShown) {
		t.Errorf("no note: %s", body)
	}
	if got := f.review(admin, id); !strings.Contains(got.shown(), noteShown) {
		t.Errorf("page does not say it: %s", got.shown())
	}
	resp, raw := doJSON(t, http.MethodGet, f.url, admin, "")
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("list: %d", resp.StatusCode)
	}
	f.read("list", string(raw))
}

func TestProposalInput_RefusalNamesTheFieldAndRule(t *testing.T) {
	f := newFiling(t)
	f.registerWidget()
	admin := f.admin3229()
	id := f.pend("push_evidence", f.widget("acme.widget.v1", marked))

	f.read("get blocked", f.get(admin, id))
	status, body := f.approve(admin, id, f.review(admin, id))
	if status != http.StatusBadRequest {
		t.Fatalf("confirm: %d %s", status, body)
	}
	f.read("confirm refusal", body)
	reason := f.scalar(`SELECT reason_code FROM evidence_audit_log WHERE tenant_id = $1 AND decision = 'rejected_validation'`, f.tenant)
	f.read("audit reason", reason)
	for _, want := range []string{"/api_key", "pattern"} {
		if !strings.Contains(reason, want) {
			t.Errorf("audit reason %q lacks %q", reason, want)
		}
	}
}
