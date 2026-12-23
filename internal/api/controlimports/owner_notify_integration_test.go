//go:build integration

// #3256: the owner of imported controls, which start as draft, is sent to a
// list that shows them. The needs-attention list shows active controls only.

package controlimports_test

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/google/uuid"

	"github.com/mgoodric/security-atlas/internal/api"
	"github.com/mgoodric/security-atlas/internal/api/testjwt"
	"github.com/mgoodric/security-atlas/internal/authz"
	"github.com/mgoodric/security-atlas/internal/dbtest"
)

func TestNewOwnerOfImportedDraftsIsLinkedToAListThatShowsThem(t *testing.T) {
	ctx := context.Background()
	admin := dbtest.NewMigratePool(t)
	app := dbtest.NewAppPool(t)
	cat := seedCatalog(t, admin)
	tenant := freshTenant(t, admin)

	srv := api.New(api.Config{})
	srv.AttachDB(app)
	attachAuthz(t, srv, app)
	lead := personBearer(t, admin, srv, tenant, authz.RoleGRCEngineer)
	ownerID := uuid.New()
	if _, err := admin.Exec(ctx, `INSERT INTO users (id, tenant_id, email, display_name, status)
		VALUES ($1, $2, $3, 'owner', 'active')`, ownerID, tenant, ownerID.String()+"@controlimports.test"); err != nil {
		t.Fatalf("seed owner: %v", err)
	}
	if _, err := admin.Exec(ctx, `INSERT INTO user_roles (tenant_id, user_id, role, granted_by)
		VALUES ($1, $2, 'control_owner', 'test-controlimports')`, tenant, ownerID.String()); err != nil {
		t.Fatalf("grant: %v", err)
	}
	claims := testjwt.OwnerFor(uuid.MustParse(tenant), []string{"control_owner"})
	claims.Subject = "user:" + ownerID.String()
	owner := srv.IssueTestJWT(t, claims)
	ts := httptest.NewServer(srv.HTTPHandlerForTests())
	t.Cleanup(ts.Close)
	t.Cleanup(func() {
		for _, table := range []string{"notifications", "control_owner_assignment_audit_log", "control_owner_assignments"} {
			_, _ = admin.Exec(context.Background(), "DELETE FROM "+table+" WHERE tenant_id = $1", tenant)
		}
	})
	env := testEnv{server: ts, bearer: lead}

	b := stageFixture(t, env, cat.framework)
	var ids []string
	for _, orgID := range []string{"ORG-AC-01", "ORG-AC-02"} {
		status, raw := doPost(t, env, lead, decisionPath(b.ID, rowByOrgID(t, b, orgID).ID, "approve"), map[string]any{"candidate_rank": 1, "anchor_fit": "exact"})
		if status != http.StatusOK {
			t.Fatalf("approve %s = %d; body=%s", orgID, status, raw)
		}
		ids = append(ids, decodeDecision(t, raw).ControlID)
	}
	var drafts int
	if err := admin.QueryRow(ctx, `SELECT count(*) FROM controls WHERE id = ANY($1::uuid[]) AND lifecycle_state = 'draft'`, ids).
		Scan(&drafts); err != nil || drafts != 2 {
		t.Fatalf("imported drafts = %d (%v), want 2", drafts, err)
	}

	status, raw := doPost(t, env, lead, "/v1/controls:bulk-assign-owner",
		map[string]any{"owner_user_id": ownerID.String(), "control_ids": ids})
	if status != http.StatusOK {
		t.Fatalf("bulk assign = %d; body=%s", status, raw)
	}

	var link string
	if err := admin.QueryRow(ctx, `SELECT payload->>'link' FROM notifications
		WHERE tenant_id = $1 AND recipient_user_id = $2 AND type = 'control.owner_assigned'`,
		tenant, ownerID.String()).Scan(&link); err != nil {
		t.Fatalf("read notification: %v", err)
	}
	if want := "/controls?owner=" + ownerID.String(); link != want {
		t.Fatalf("link = %q, want %q", link, want)
	}

	// The list that link opens, read as the new owner.
	req, _ := http.NewRequest(http.MethodGet, ts.URL+"/v1/controls?include=state&owner="+ownerID.String(), nil)
	req.Header.Set("Authorization", "Bearer "+owner)
	status, raw = do(t, req)
	if status != http.StatusOK {
		t.Fatalf("list = %d; body=%s", status, raw)
	}
	for _, id := range ids {
		if !strings.Contains(string(raw), id) {
			t.Errorf("imported draft %s is not on the linked list: %s", id, raw)
		}
	}
}
