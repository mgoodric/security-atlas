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
	rows := withOwnControlID(ctx, client, []json.RawMessage{
		json.RawMessage(`{"control_id":"a"}`), json.RawMessage(`{"control_id":"b"}`),
	})
	if got := string(rows[0]); got != `{"control_id":"a","org_control_id":"ACME-21"}` {
		t.Errorf("own row = %s", got)
	}
	if got := string(rows[1]); got != `{"control_id":"b"}` {
		t.Errorf("plain row = %s", got)
	}
	risks := []riskRow{{LinkedControlIDs: []string{"a", "b"}}, {LinkedControlIDs: []string{"b"}}}
	nameLinkedControls(ctx, client, risks)
	if risks[0].LinkedControlOrgIDs["a"] != "ACME-21" || len(risks[0].LinkedControlOrgIDs) != 1 || risks[1].LinkedControlOrgIDs != nil {
		t.Errorf("risks = %+v", risks)
	}
}

// A failed names read leaves the rows as the platform sent them.
func TestOwnControlIDAnnotations_NamesReadFails(t *testing.T) {
	t.Parallel()
	rows := withOwnControlID(context.Background(), namesClient(t, http.StatusForbidden),
		[]json.RawMessage{json.RawMessage(`{"control_id":"a"}`)})
	if got := string(rows[0]); got != `{"control_id":"a"}` {
		t.Errorf("row = %s", got)
	}
}
