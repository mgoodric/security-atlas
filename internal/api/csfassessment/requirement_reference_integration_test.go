//go:build integration

package csfassessment_test

import (
	"context"
	"net/http"
	"reflect"
	"testing"

	"github.com/google/uuid"

	"github.com/mgoodric/security-atlas/internal/dbtest"
)

// A requirement id in a selection must be a requirement of the profile's
// framework version that the caller's tenant can see. The foreign key does not
// check that: it bypasses row-level security. An id the tenant cannot see, one
// from a different version, and an unknown one get the same answer.
func TestSelection_RequiresRequirementOfProfileVersion(t *testing.T) {
	ctx := context.Background()
	admin := dbtest.NewMigratePool(t)
	app := dbtest.NewAppPool(t)
	fvID, reqIDs := seedCSFVersion(t, admin)
	_, otherVersionReqs := seedFrameworkVersion(t, admin, "other-"+uuid.NewString(), "Other", "1")
	owner := freshTenant(t, admin)
	tenant := freshTenant(t, admin)

	framework, version, owned := uuid.New(), uuid.New(), uuid.New()
	for _, q := range []struct {
		sql  string
		args []any
	}{
		{`INSERT INTO frameworks (id, tenant_id, slug, name, issuer) VALUES ($1, $2, $3, 'o', 'o')`,
			[]any{framework, owner, "own-" + framework.String()}},
		{`INSERT INTO framework_versions (id, tenant_id, framework_id, version, status) VALUES ($1, $2, $3, '1', 'current')`,
			[]any{version, owner, framework}},
		{`INSERT INTO framework_requirements (id, tenant_id, framework_version_id, code, title, body) VALUES ($1, $2, $3, 'X-1', 'x', '')`,
			[]any{owned, owner, version}},
	} {
		if _, err := admin.Exec(ctx, q.sql, q.args...); err != nil {
			t.Fatalf("seed owned requirement: %v", err)
		}
	}
	t.Cleanup(func() {
		if _, err := admin.Exec(context.Background(), `DELETE FROM frameworks WHERE id = $1`, framework); err != nil {
			t.Logf("cleanup framework: %v", err)
		}
	})

	env := engineerServer(t, admin, app, tenant)
	path := "/v1/csf/profiles/target/selections?framework_version=" + fvID.String()
	put := func(id uuid.UUID) (int, map[string]any) {
		resp, body := do(t, env, http.MethodPut, path,
			`{"requirement_id":"`+id.String()+`","target_outcome":"fully"}`)
		return resp.StatusCode, body
	}

	if status, body := put(reqIDs[0]); status != http.StatusOK {
		t.Fatalf("shared requirement: status %d, want 200; body %v", status, body)
	}

	unknownStatus, unknownBody := put(uuid.New())
	if unknownStatus != http.StatusNotFound {
		t.Errorf("unknown id: status %d, want 404; body %v", unknownStatus, unknownBody)
	}
	for name, id := range map[string]uuid.UUID{"not visible": owned, "different version": otherVersionReqs[0]} {
		if status, body := put(id); status != unknownStatus || !reflect.DeepEqual(body, unknownBody) {
			t.Errorf("%s: %d %v, want the unknown id answer %d %v", name, status, body, unknownStatus, unknownBody)
		}
	}

	var stored int
	if err := admin.QueryRow(ctx,
		`SELECT count(*) FROM csf_profile_selections WHERE tenant_id = $1`, tenant).Scan(&stored); err != nil {
		t.Fatalf("count selections: %v", err)
	}
	if stored != 1 {
		t.Fatalf("stored selections = %d, want 1", stored)
	}
}
