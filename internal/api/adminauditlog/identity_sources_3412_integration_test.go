//go:build integration

// #3412: scim_audit_log and group_role_audit_log are part of the unified
// audit log, the activity feed and the export, within the caller's tenant
// and only for the roles that may see tenant administration.
package adminauditlog_test

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/mgoodric/security-atlas/internal/api/adminauditlog"
	"github.com/mgoodric/security-atlas/internal/authz"
)

// seed3412 writes one scim and one group_role row for tenant at ts and
// returns the user both rows are about.
func seed3412(t *testing.T, tenant uuid.UUID, ts time.Time) uuid.UUID {
	t.Helper()
	user := uuid.New()
	inTenantTx(t, tenant,
		`INSERT INTO scim_audit_log (tenant_id, occurred_at, actor_credential_id, target_user_id, action)
		 VALUES ($1, $2, gen_random_uuid(), $3, 'user.deprovision')`,
		tenant, ts, user)
	inTenantTx(t, tenant,
		`INSERT INTO group_role_audit_log (tenant_id, occurred_at, user_id, role, change, source, triggering_group)
		 VALUES ($1, $2, $3, 'auditor', 'grant', 'scim', 'audit-team')`,
		tenant, ts, user.String())
	return user
}

func cleanup3412(t *testing.T, tenant uuid.UUID) {
	t.Helper()
	cleanupUnifiedTables(t, tenant)
	// atlas_app has no DELETE on the two append-only tables, so their rows
	// stay; every test uses fresh tenant ids.
}

func window3412() string {
	return fmt.Sprintf("from=%s&to=%s",
		time.Now().Add(-2*time.Hour).UTC().Format(time.RFC3339),
		time.Now().Add(-30*time.Minute).UTC().Format(time.RFC3339))
}

func page3412(t *testing.T, r http.Handler, url string) adminauditlog.UnifiedListResponse {
	t.Helper()
	rec := httptest.NewRecorder()
	r.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, url, nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("GET %s: status = %d; body = %s", url, rec.Code, rec.Body.String())
	}
	var resp adminauditlog.UnifiedListResponse
	if err := json.NewDecoder(rec.Body).Decode(&resp); err != nil {
		t.Fatalf("decode: %v", err)
	}
	return resp
}

func export3412(t *testing.T, r http.Handler, query string) []adminauditlog.UnifiedEntry {
	t.Helper()
	url := "/v1/admin/audit-log/export?format=json&" + query
	rec := httptest.NewRecorder()
	r.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, url, nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("GET %s: status = %d; body = %s", url, rec.Code, rec.Body.String())
	}
	var out []adminauditlog.UnifiedEntry
	if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
		t.Fatalf("decode export: %v; body = %s", err, rec.Body.String())
	}
	return out
}

// check3412 asserts entries are exactly the two rows seed3412 wrote for
// tenant and user.
func check3412(t *testing.T, surface string, tenant, user uuid.UUID, entries []adminauditlog.UnifiedEntry) {
	t.Helper()
	got := []string{}
	for _, e := range entries {
		if e.Kind != "scim" && e.Kind != "group_role" {
			continue
		}
		if e.TenantID != tenant {
			t.Errorf("%s: %s row of tenant %s returned to tenant %s", surface, e.Kind, e.TenantID, tenant)
		}
		got = append(got, fmt.Sprintf("%s %s %s %s %s", e.Kind, e.ActorID, e.TargetType, e.TargetID, e.Action))
	}
	want := []string{
		"group_role system:group-mapping user " + user.String() + " grant",
		"scim system:scim user " + user.String() + " user.deprovision",
	}
	if !slices.Equal(got, want) {
		t.Errorf("%s: rows = %q; want %q", surface, got, want)
	}
}

func TestUnified3412_EachTenantSeesOnlyItsOwnRows(t *testing.T) {
	ts := time.Now().Add(-45 * time.Minute)
	tenantA, tenantB := uuid.New(), uuid.New()
	cleanup3412(t, tenantA)
	cleanup3412(t, tenantB)
	userA := seed3412(t, tenantA, ts)
	userB := seed3412(t, tenantB, ts)
	window := window3412()

	for _, c := range []struct{ tenant, user uuid.UUID }{{tenantA, userA}, {tenantB, userB}} {
		admin := newUnifiedRouter(t, c.tenant, true)
		check3412(t, "admin log", c.tenant, c.user,
			page3412(t, admin, "/v1/admin/audit-log/unified?"+window).Entries)
		activity := newActivityRouter(t, c.tenant, uuid.NewString(), true)
		check3412(t, "activity", c.tenant, c.user,
			page3412(t, activity, "/v1/activity/unified?"+window).Entries)
		check3412(t, "export", c.tenant, c.user,
			export3412(t, newExportRouter(t, c.tenant, true), window))
		actors := queryActors(t, c.tenant, true, false)
		// queryActors reads the hour either side of now; the rows are inside it.
		for _, a := range []string{"system:scim", "system:group-mapping"} {
			if !slices.Contains(actors, a) {
				t.Errorf("actors = %q; want %s", actors, a)
			}
		}
	}
}

func TestUnified3412_RolesAndPayload(t *testing.T) {
	ts := time.Now().Add(-45 * time.Minute)
	for _, role := range []authz.Role{authz.RoleViewer, authz.RoleControlOwner, authz.RoleAuditor, authz.RoleGRCEngineer} {
		t.Run(string(role), func(t *testing.T) {
			tenant, caller := uuid.New(), uuid.New()
			cleanup3412(t, tenant)
			user := seed3412(t, tenant, ts)
			privileged := role == authz.RoleAuditor || role == authz.RoleGRCEngineer
			if privileged {
				seedRole(t, tenant, caller.String(), role)
			}
			r := newGateRouter(t, tenant, caller.String(), role)
			for _, filter := range []string{"", "&kind=scim,group_role", "&actor=system:scim"} {
				entries := page3412(t, r, "/v1/activity/unified?"+window3412()+filter).Entries
				seen := 0
				for _, e := range entries {
					if e.Kind != "scim" && e.Kind != "group_role" {
						continue
					}
					seen++
					if p := string(e.PayloadJSON); p != "" && p != "null" {
						t.Errorf("filter %q: %s payload = %s; want null for a non-admin", filter, e.Kind, p)
					}
				}
				want := 0
				if privileged {
					want = 2
					if filter == "&actor=system:scim" {
						want = 1
					}
				}
				if seen != want {
					t.Errorf("filter %q: identity rows = %d; want %d", filter, seen, want)
				}
			}
			// The actor picker follows the same visibility rule.
			rec := httptest.NewRecorder()
			r.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/v1/activity/actors?"+window3412(), nil))
			if rec.Code != http.StatusOK {
				t.Fatalf("actors: status = %d; body = %s", rec.Code, rec.Body.String())
			}
			var listed adminauditlog.ActivityActorsResponse
			if err := json.NewDecoder(rec.Body).Decode(&listed); err != nil {
				t.Fatalf("decode actors: %v", err)
			}
			for _, a := range []string{"system:scim", "system:group-mapping"} {
				if slices.Contains(listed.Actors, a) != privileged {
					t.Errorf("actors = %q; listed %s = %v, want %v", listed.Actors, a, !privileged, privileged)
				}
			}
			if privileged {
				check3412(t, "export", tenant, user, export3412(t, r, window3412()))
			}
		})
	}

	t.Run("admin keeps the payload", func(t *testing.T) {
		tenant := uuid.New()
		cleanup3412(t, tenant)
		seed3412(t, tenant, ts)
		entries := page3412(t, newActivityRouter(t, tenant, uuid.NewString(), true),
			"/v1/activity/unified?kind=group_role&"+window3412()).Entries
		if len(entries) != 1 {
			t.Fatalf("rows = %d; want 1", len(entries))
		}
		var p struct {
			Role  string `json:"role"`
			Group string `json:"triggering_group"`
		}
		if err := json.Unmarshal(entries[0].PayloadJSON, &p); err != nil || p.Role != "auditor" || p.Group != "audit-team" {
			t.Errorf("payload = %s (err %v)", entries[0].PayloadJSON, err)
		}
	})
}

// Rows from the new and old sources that share one occurred_at page in
// (kind, row_id) order with none lost or repeated.
func TestUnified3412_PagingAndOrder(t *testing.T) {
	ts := time.Now().Add(-45 * time.Minute).Truncate(time.Second)
	tenant := uuid.New()
	cleanup3412(t, tenant)
	for _, at := range []time.Time{ts, ts, ts.Add(-time.Minute)} {
		seed3412(t, tenant, at)
		inTenantTx(t, tenant,
			`INSERT INTO exception_audit_log (id, tenant_id, occurred_at, exception_id, action, actor, to_state)
			 VALUES (gen_random_uuid(), $1, $2, gen_random_uuid(), 'requested', 'seeder', 'requested')`,
			tenant, at)
	}

	key := func(e adminauditlog.UnifiedEntry) string {
		return e.OccurredAt.UTC().Format(time.RFC3339) + " " + e.Kind + " " + e.RowID.String()
	}
	window := window3412()
	want := []string{
		"exception", "exception", "group_role", "group_role", "scim", "scim",
		"exception", "group_role", "scim",
	}
	all := export3412(t, newExportRouter(t, tenant, true), window)
	var kinds, exported []string
	for _, e := range all {
		kinds = append(kinds, e.Kind)
		exported = append(exported, key(e))
	}
	if !slices.Equal(kinds, want) {
		t.Fatalf("export order = %v; want %v", kinds, want)
	}

	for surface, path := range map[string]string{
		"activity":  "/v1/activity/unified",
		"admin log": "/v1/admin/audit-log/unified",
	} {
		r := newActivityRouter(t, tenant, uuid.NewString(), true)
		if surface == "admin log" {
			r = newUnifiedRouter(t, tenant, true)
		}
		var got []string
		cursor := ""
		for range len(want) + 1 {
			resp := page3412(t, r, path+"?limit=2&"+window+cursor)
			for _, e := range resp.Entries {
				got = append(got, key(e))
			}
			if resp.NextCursor == "" {
				break
			}
			cursor = "&cursor=" + resp.NextCursor
		}
		if !slices.Equal(got, exported) {
			t.Errorf("%s: paged rows =\n%q\nwant\n%q", surface, got, exported)
		}
	}
}
