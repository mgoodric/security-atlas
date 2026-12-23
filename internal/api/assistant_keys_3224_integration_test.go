//go:build integration

// #3224: atlas-mcp's client signs in with a personal API key against the
// real server, keeps working past its first token, and says so when the key
// stops working; a person lists their own keys and no one else's.
//
// Requires DATABASE_URL_APP (atlas_app, RLS) and DATABASE_URL (BYPASSRLS).
package api_test

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"net/http/httputil"
	"net/url"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/mgoodric/security-atlas/internal/mcp"
	"github.com/mgoodric/security-atlas/internal/mcp/tools"
)

// recorder3224 sits in front of the server and records every /v1 request's
// bearer and status.
type recorder3224 struct {
	url string
	mu  sync.Mutex
	// bearers and statuses are parallel, one entry per /v1 request.
	bearers  []string
	statuses []int
}

func record3224(t *testing.T, target string) *recorder3224 {
	t.Helper()
	u, err := url.Parse(target)
	if err != nil {
		t.Fatalf("parse: %v", err)
	}
	rec := &recorder3224{}
	proxy := httputil.NewSingleHostReverseProxy(u)
	proxy.ModifyResponse = func(resp *http.Response) error {
		if strings.HasPrefix(resp.Request.URL.Path, "/v1/") {
			rec.mu.Lock()
			defer rec.mu.Unlock()
			rec.bearers = append(rec.bearers, strings.TrimPrefix(resp.Request.Header.Get("Authorization"), "Bearer "))
			rec.statuses = append(rec.statuses, resp.StatusCode)
		}
		return nil
	}
	ts := httptest.NewServer(proxy)
	t.Cleanup(ts.Close)
	rec.url = ts.URL
	return rec
}

func (r *recorder3224) seen() ([]string, []int) {
	r.mu.Lock()
	defer r.mu.Unlock()
	return append([]string(nil), r.bearers...), append([]int(nil), r.statuses...)
}

func tool3224(t *testing.T, client *mcp.Client, name string) mcp.Tool {
	t.Helper()
	for _, tool := range tools.All(client) {
		if tool.Definition().Name == name {
			return tool
		}
	}
	t.Fatalf("no tool %s", name)
	return nil
}

func client3224(t *testing.T, baseURL, key string) *mcp.Client {
	t.Helper()
	client, err := mcp.NewAPIKeyClient(baseURL, key, "v0.0.0-test")
	if err != nil {
		t.Fatalf("client: %v", err)
	}
	return client
}

func callTool3224(client *mcp.Client, t *testing.T, name, args string) error {
	t.Helper()
	_, err := tool3224(t, client, name).Handle(context.Background(), json.RawMessage(args))
	return err
}

// viewerRefused3224 is the read tools the platform's viewer role cannot use.
// docs-site/docs/mcp.md lists them; change both together.
var viewerRefused3224 = []string{"list_evidence", "list_audit_periods", "list_exceptions", "list_action_plans"}

// A key issued with no role named is capped at the least role. It reads
// every tool but the four a viewer is refused.
func TestAssistantKeys3224_DefaultKeyIsViewer(t *testing.T) {
	t.Parallel()
	e := newEnv3223(t)
	_, session := e.person(t, e.tenant, "admin")
	status, issued := e.call(t, http.MethodPost, "/v1/me/api-keys", session, "application/json", `{"ttl_seconds":3600}`)
	if status != http.StatusCreated {
		t.Fatalf("issue = %d %v", status, issued)
	}
	if roles, _ := issued["roles"].([]any); len(roles) != 1 || roles[0] != "viewer" {
		t.Fatalf("an admin's default key roles = %v; want [viewer]", issued["roles"])
	}
	client := client3224(t, e.url, issued["bearer_token"].(string))

	args := map[string]string{
		"get_control": `{"anchor_id":"` + uuid.NewString() + `"}`,
		"get_risk":    `{"risk_id":"` + uuid.NewString() + `"}`,
	}
	var refused []string
	for _, tool := range tools.All(client) {
		name := tool.Definition().Name
		a := args[name]
		if a == "" {
			a = `{}`
		}
		_, err := tool.Handle(context.Background(), json.RawMessage(a))
		var herr *mcp.HTTPError
		switch {
		case errors.As(err, &herr) && herr.StatusCode == http.StatusForbidden:
			refused = append(refused, name)
		case args[name] == "" && err != nil:
			t.Errorf("%s: %v", name, err)
		}
	}
	if !slices.Equal(refused, viewerRefused3224) {
		t.Errorf("viewer is refused %v; want %v", refused, viewerRefused3224)
	}
}

func TestAssistantKeys3224_KeepsWorkingAfterTheFirstTokenExpires(t *testing.T) {
	t.Parallel()
	e := newEnv3223With(t, 4*time.Second)
	_, session := e.person(t, e.tenant, "viewer")
	_, key := e.issue(t, session, `{"ttl_seconds":3600}`)
	rec := record3224(t, e.url)
	client := client3224(t, rec.url, key)

	if err := callTool3224(client, t, "list_risks", `{}`); err != nil {
		t.Fatalf("first call: %v", err)
	}
	bearers, _ := rec.seen()
	first := bearers[0]
	time.Sleep(4100 * time.Millisecond)
	if status, _ := e.call(t, http.MethodGet, "/v1/risks", first, "", ""); status != http.StatusUnauthorized {
		t.Fatalf("first token after its lifetime = %d; want 401", status)
	}
	if err := callTool3224(client, t, "list_risks", `{}`); err != nil {
		t.Fatalf("call after the first token expired: %v", err)
	}
	bearers, statuses := rec.seen()
	if last := bearers[len(bearers)-1]; last == first {
		t.Errorf("the expired token was sent again")
	}
	for i, s := range statuses {
		if s != http.StatusOK {
			t.Errorf("request %d = %d; want 200 (renewal happens before expiry, not after a 401)", i, s)
		}
	}
}

func TestAssistantKeys3224_RevokedOrExpiredKeySaysSo(t *testing.T) {
	t.Parallel()
	e := newEnv3223(t)
	_, session := e.person(t, e.tenant, "viewer")

	refused := func(name string, err error) {
		t.Helper()
		if !errors.Is(err, mcp.ErrAPIKeyRefused) {
			t.Fatalf("%s: err = %v; want ErrAPIKeyRefused", name, err)
		}
		for _, want := range []string{"revoked", "expired", "Settings > AI assistants"} {
			if !strings.Contains(err.Error(), want) {
				t.Errorf("%s: %q does not say %q", name, err, want)
			}
		}
	}

	id, key := e.issue(t, session, `{"ttl_seconds":3600}`)
	client := client3224(t, e.url, key)
	if err := callTool3224(client, t, "list_risks", `{}`); err != nil {
		t.Fatalf("before revoke: %v", err)
	}
	e.want(t, http.StatusNoContent, "revoke", http.MethodDelete, "/v1/me/api-keys/"+id, session)
	refused("revoked, token still cached", callTool3224(client, t, "list_risks", `{}`))
	refused("revoked, next call", callTool3224(client, t, "list_risks", `{}`))

	_, short := e.issue(t, session, `{"ttl_seconds":60}`)
	e.ahead.Store(int64(2 * time.Minute))
	refused("expired", callTool3224(client3224(t, e.url, short), t, "list_risks", `{}`))
}

func TestAssistantKeys3224_ListIsTheCallersOwn(t *testing.T) {
	t.Parallel()
	e := newEnv3223(t)
	_, alice := e.person(t, e.tenant, "viewer", "control_owner")
	_, bob := e.person(t, e.tenant, "admin")
	other := e.seedTenant(t)
	_, carol := e.person(t, other, "viewer")

	mine, key := e.issue(t, alice, `{"label":"desk","ttl_seconds":3600}`)
	revoked, _ := e.issue(t, alice, `{"ttl_seconds":3600}`)
	e.want(t, http.StatusNoContent, "revoke", http.MethodDelete, "/v1/me/api-keys/"+revoked, alice)
	e.issue(t, bob, `{"ttl_seconds":3600}`)
	e.issue(t, carol, `{"ttl_seconds":3600}`)

	list := func(session string) ([]map[string]any, []any) {
		t.Helper()
		status, out := e.call(t, http.MethodGet, "/v1/me/api-keys", session, "", "")
		if status != http.StatusOK {
			t.Fatalf("list = %d %v", status, out)
		}
		var items []map[string]any
		raw, _ := out["items"].([]any)
		for _, i := range raw {
			items = append(items, i.(map[string]any))
		}
		roles, _ := out["grantable_roles"].([]any)
		for _, item := range items {
			body, _ := json.Marshal(item)
			if strings.Contains(string(body), key) || item["bearer_token"] != nil {
				t.Errorf("the list carries a key")
			}
		}
		return items, roles
	}

	items, roles := list(alice)
	if len(items) != 1 || items[0]["id"] != mine || items[0]["label"] != "desk" {
		t.Fatalf("alice's keys = %v; want only %s", items, mine)
	}
	if items[0]["last_used_at"] != nil {
		t.Errorf("unused key has last_used_at %v", items[0]["last_used_at"])
	}
	if got := len(roles); got != 2 || roles[0] != "viewer" || roles[1] != "control_owner" {
		t.Errorf("alice grantable = %v; want [viewer control_owner]", roles)
	}
	if _, adminRoles := list(bob); len(adminRoles) != 5 {
		t.Errorf("admin grantable = %v; want all five", adminRoles)
	}

	status, tok := e.exchange(t, keyForm(key))
	if status != http.StatusOK {
		t.Fatalf("exchange = %d %v", status, tok)
	}
	// last_used_at is bumped off the request path.
	deadline := time.Now().Add(3 * time.Second)
	for {
		items, _ = list(alice)
		if items[0]["last_used_at"] != nil {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("last_used_at never set after an exchange")
		}
		time.Sleep(50 * time.Millisecond)
	}
	// A key's own token cannot read the key list.
	e.want(t, http.StatusForbidden, "key token", http.MethodGet, "/v1/me/api-keys", tok["access_token"].(string))
}
