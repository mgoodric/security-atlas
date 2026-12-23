package tools

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/mgoodric/security-atlas/internal/mcp"
)

func namesClient(t *testing.T, status int) *mcp.Client {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v1/controls/names" {
			t.Errorf("path = %q", r.URL.Path)
		}
		w.WriteHeader(status)
		_, _ = w.Write([]byte(`{"controls":[{"id":"a","org_control_id":"ACME-21"},{"id":"b","org_control_id":""}]}`))
	}))
	t.Cleanup(srv.Close)
	client, err := mcp.NewClient(srv.URL, "t", "test")
	if err != nil {
		t.Fatalf("client: %v", err)
	}
	return client
}

// #3344: exception and risk rows gain the own ID; other rows are untouched.
func TestOwnControlIDAnnotations(t *testing.T) {
	t.Parallel()
	ctx, client := context.Background(), namesClient(t, http.StatusOK)
	rows, err := withOwnControlID(ctx, client, []json.RawMessage{
		json.RawMessage(`{"control_id":"a"}`), json.RawMessage(`{"control_id":"b"}`),
	})
	if err != nil {
		t.Fatalf("annotate: %v", err)
	}
	if got := string(rows[0]); got != `{"control_id":"a","org_control_id":"ACME-21"}` {
		t.Errorf("own row = %s", got)
	}
	if got := string(rows[1]); got != `{"control_id":"b"}` {
		t.Errorf("plain row = %s", got)
	}
	risks := []riskRow{{LinkedControlIDs: []string{"a", "b"}}, {LinkedControlIDs: []string{"b"}}}
	if err := nameLinkedControls(ctx, client, risks); err != nil {
		t.Fatalf("name: %v", err)
	}
	if risks[0].LinkedControlOrgIDs["a"] != "ACME-21" || len(risks[0].LinkedControlOrgIDs) != 1 || risks[1].LinkedControlOrgIDs != nil {
		t.Errorf("risks = %+v", risks)
	}
}

// A failed names read leaves the rows as the platform sent them and says so.
func TestOwnControlIDAnnotations_NamesReadFails(t *testing.T) {
	t.Parallel()
	ctx, client := context.Background(), namesClient(t, http.StatusForbidden)
	rows, err := withOwnControlID(ctx, client, []json.RawMessage{json.RawMessage(`{"control_id":"a"}`)})
	if got := string(rows[0]); err == nil || got != `{"control_id":"a"}` {
		t.Errorf("row = %s, err = %v", got, err)
	}
	if err := nameLinkedControls(ctx, client, []riskRow{{LinkedControlIDs: []string{"a"}}}); err == nil {
		t.Error("risks: want the lookup error")
	}
}

// #3344: list_policies names linked controls, and a failed lookup is reported
// on the result rather than passing for controls with no own ID.
func TestListPolicies_LinkedControlOwnIDs(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		status      int
		want        string
		wantMissing bool
	}{
		{http.StatusOK, `{"linked_control_ids":["a","b"],"linked_control_org_ids":{"a":"ACME-21"}}`, false},
		{http.StatusForbidden, `{"linked_control_ids":["a","b"]}`, true},
	} {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			switch r.URL.Path {
			case "/v1/policies":
				_, _ = w.Write([]byte(`{"policies":[{"linked_control_ids":["a","b"]},{"linked_control_ids":[]}]}`))
			case "/v1/controls/names":
				w.WriteHeader(tc.status)
				_, _ = w.Write([]byte(`{"controls":[{"id":"a","org_control_id":"ACME-21"}]}`))
			}
		}))
		t.Cleanup(srv.Close)
		client, err := mcp.NewClient(srv.URL, "t", "test")
		if err != nil {
			t.Fatalf("client: %v", err)
		}
		res, err := NewListPolicies(client).Handle(context.Background(), json.RawMessage(`{}`))
		if err != nil {
			t.Fatalf("handle: %v", err)
		}
		out := res.(map[string]any)
		rows := out["policies"].([]json.RawMessage)
		if got := string(rows[0]); got != tc.want {
			t.Errorf("status %d: row = %s", tc.status, got)
		}
		if got := string(rows[1]); got != `{"linked_control_ids":[]}` {
			t.Errorf("status %d: unlinked row = %s", tc.status, got)
		}
		if _, missing := out[ownIDsMissingKey]; missing != tc.wantMissing {
			t.Errorf("status %d: missing note = %v", tc.status, missing)
		}
	}
}
