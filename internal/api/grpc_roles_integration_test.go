//go:build integration

// The role decision for a gRPC evidence push on the database path, and the
// upgrade note's query, which lists exactly the keys that are refused.
//
// Requires DATABASE_URL_APP (atlas_app, RLS) and DATABASE_URL (BYPASSRLS).
package api_test

import (
	"context"
	"os"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	"github.com/mgoodric/security-atlas/internal/api/liveroletest"
	"github.com/mgoodric/security-atlas/internal/auth/apikeystore"
	"github.com/mgoodric/security-atlas/internal/dbtest"
)

type roleKey struct {
	name      string
	id, token string
	allowed   bool
}

// roleKeys issues one key per shape: bound keys by the owner's live roles and
// the key's label, unbound keys by label alone.
func roleKeys(t *testing.T, e *env3211) []roleKey {
	t.Helper()
	var out []roleKey
	for _, c := range []struct {
		name        string
		bound       bool
		live, label []string
		allowed     bool
	}{
		{name: "bound grc_engineer", bound: true, live: []string{"grc_engineer"}, allowed: true},
		{name: "bound admin", bound: true, live: []string{"admin"}, allowed: true},
		{name: "bound control_owner", bound: true, live: []string{"control_owner"}, allowed: true},
		{name: "bound viewer", bound: true, live: []string{"viewer"}},
		{name: "bound auditor", bound: true, live: []string{"auditor"}},
		{name: "bound no role", bound: true},
		{name: "viewer label, engineer owner", bound: true, live: []string{"grc_engineer"}, label: []string{"viewer"}},
		{name: "admin label, viewer owner", bound: true, live: []string{"viewer"}, label: []string{"admin"}},
		{name: "viewer label, admin owner", bound: true, live: []string{"admin"}, label: []string{"viewer"}},
		{name: "engineer label, admin owner", bound: true, live: []string{"admin"}, label: []string{"grc_engineer"}, allowed: true},
		{name: "text label, control owner", bound: true, live: []string{"control_owner"}, label: []string{"team-a"}, allowed: true},
		{name: "text label, engineer owner", bound: true, live: []string{"grc_engineer"}, label: []string{"team-a"}},
		{name: "text label, admin owner", bound: true, live: []string{"admin"}, label: []string{"team-a"}, allowed: true},
		{name: "unbound unlabelled", allowed: true},
		{name: "unbound engineer", label: []string{"grc_engineer"}, allowed: true},
		{name: "unbound viewer", label: []string{"viewer"}},
		{name: "unbound text", label: []string{"team-a"}},
		{name: "unbound text and control_owner", label: []string{"team-a", "control_owner"}, allowed: true},
	} {
		k := roleKey{name: c.name, allowed: c.allowed}
		if c.bound {
			var user uuid.UUID
			if c.live == nil {
				user = e.seedUser(t)
			} else {
				user = liveroletest.Seed(t, e.tenant, c.live...)
			}
			k.id, k.token = e.ownedKey(t, user, apikeystore.IssueInput{OwnerRoles: c.label})
		} else {
			cred, token, err := e.keys.Issue(dbtest.WithTenantCtx(t, e.tenant), e.tenant,
				apikeystore.IssueInput{OwnerRoles: c.label}, apikeystore.Actor{})
			if err != nil {
				t.Fatalf("issue %s: %v", c.name, err)
			}
			k.id, k.token = cred.ID, token
		}
		out = append(out, k)
	}
	return out
}

func (e *env3211) count(t *testing.T, query string, args ...any) (n int) {
	t.Helper()
	if err := e.admin.QueryRow(context.Background(), query, args...).Scan(&n); err != nil {
		t.Fatalf("count: %v", err)
	}
	return n
}

func TestGRPCPushRoles_Database(t *testing.T) {
	e := newEnv3211(t, nil, nil)
	const method = "/evidence.v1.EvidenceIngestService/Push"
	decisions := `SELECT count(*) FROM decision_audit_log WHERE tenant_id = $1 AND request_path = $2 AND result = $3`
	records := `SELECT count(*) FROM evidence_records WHERE tenant_id = $1`

	keys := roleKeys(t, e)
	var refused []string
	for _, k := range keys {
		want, result := codes.OK, "allow"
		if !k.allowed {
			want, result = codes.PermissionDenied, "deny"
			refused = append(refused, k.id)
		}
		rows, pushed := e.count(t, decisions, e.tenant, method, result), e.count(t, records, e.tenant)
		e.requirePush(t, want, k.name, k.token)
		if got := e.count(t, decisions, e.tenant, method, result); got != rows+1 {
			t.Errorf("%s: %s rows = %d; want %d", k.name, result, got, rows+1)
		}
		if !k.allowed && e.count(t, records, e.tenant) != pushed {
			t.Errorf("%s: a refused push wrote evidence", k.name)
		}
	}

	// The upgrade note's query returns exactly the refused keys.
	doc, err := os.ReadFile("../../docs-site/docs/upgrade.md")
	if err != nil {
		t.Fatalf("read upgrade note: %v", err)
	}
	_, rest, ok := strings.Cut(string(doc), "```sql\nWITH keys AS (")
	query, _, closed := strings.Cut(rest, "\n```")
	if !ok || !closed {
		t.Fatal("upgrade note has no key query")
	}
	// A revoked key that would otherwise be listed is left out.
	gone, token, err := e.keys.Issue(dbtest.WithTenantCtx(t, e.tenant), e.tenant,
		apikeystore.IssueInput{OwnerRoles: []string{"viewer"}}, apikeystore.Actor{})
	if err != nil {
		t.Fatalf("issue: %v", err)
	}
	if err := e.keys.Revoke(dbtest.WithTenantCtx(t, e.tenant), e.tenant,
		uuid.MustParse(strings.TrimPrefix(gone.ID, "key_")), apikeystore.Actor{}); err != nil {
		t.Fatalf("revoke: %v", err)
	}
	e.requirePush(t, codes.Unauthenticated, "revoked", token)

	rows, err := e.admin.Query(context.Background(),
		"SELECT key_id FROM (WITH keys AS ("+strings.TrimSuffix(query, ";")+") q WHERE tenant_id = $1", e.tenant)
	if err != nil {
		t.Fatalf("query: %v", err)
	}
	defer rows.Close()
	var listed []string
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			t.Fatalf("scan: %v", err)
		}
		listed = append(listed, id)
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("rows: %v", err)
	}
	slices.Sort(listed)
	slices.Sort(refused)
	if !slices.Equal(listed, refused) {
		names := map[string]string{}
		for _, k := range keys {
			names[k.id] = k.name
		}
		for _, id := range listed {
			if !slices.Contains(refused, id) {
				t.Errorf("listed but not refused: %s", names[id])
			}
		}
		for _, id := range refused {
			if !slices.Contains(listed, id) {
				t.Errorf("refused but not listed: %s", names[id])
			}
		}
	}
}

func TestGRPCRoleLookupIsBounded(t *testing.T) {
	e := newEnv3211(t, nil, nil)
	user := liveroletest.Seed(t, e.tenant, "grc_engineer")
	_, token := e.ownedKey(t, user, apikeystore.IssueInput{})

	tx, err := e.admin.Begin(context.Background())
	if err != nil {
		t.Fatalf("begin: %v", err)
	}
	defer func() { _ = tx.Rollback(context.Background()) }()
	if _, err := tx.Exec(context.Background(), `LOCK TABLE user_roles IN ACCESS EXCLUSIVE MODE`); err != nil {
		t.Fatalf("lock: %v", err)
	}
	start := time.Now()
	_, err = e.push(t, token, kind3211)
	if status.Code(err) != codes.Unavailable {
		t.Errorf("push = %v; want Unavailable", err)
	}
	if took := time.Since(start); took > 10*time.Second {
		t.Errorf("push took %s", took)
	}
}
