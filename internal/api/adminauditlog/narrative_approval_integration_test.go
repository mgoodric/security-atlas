//go:build integration

// #3508: who reads a board narrative approval row, on each route that serves
// audit-log payloads. The difference goes to tenant admins only.
package adminauditlog_test

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"

	"github.com/mgoodric/security-atlas/internal/api/adminauditlog"
	"github.com/mgoodric/security-atlas/internal/api/authctx"
	"github.com/mgoodric/security-atlas/internal/api/credstore"
	"github.com/mgoodric/security-atlas/internal/api/tenancymw"
	"github.com/mgoodric/security-atlas/internal/authz"
)

const approvalMarker = "made-up-draft-line"

// storedApproveAction is the literal on rows already written. The gate matches
// it, so it is spelled out here rather than taken from the constant.
const storedApproveAction = "board_narrative.approve"

type approvalView int

const (
	viewRefused  approvalView = iota // the route answers 403
	viewEnvelope                     // the row, with a null payload
	viewMetadata                     // the row, without the difference
	viewFull                         // the row, with the difference
)

func seedApprovalRow(t *testing.T, tenant uuid.UUID) {
	t.Helper()
	ctx := context.Background()
	tx, err := appPool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin: %v", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	if _, err := tx.Exec(ctx, "SELECT set_config('app.current_tenant', $1, true)", tenant.String()); err != nil {
		t.Fatalf("set_config: %v", err)
	}
	reason := `{"section":"control_coverage_summary","period_end":"2026-05-31","model_name":"stub",` +
		`"model_version":"v1","prompt_version":"p1","text_changed":true,` +
		`"difference":["- ` + approvalMarker + `"],"difference_truncated":true}`
	if _, err := tx.Exec(ctx, `
		INSERT INTO decision_audit_log (tenant_id, user_id, action, resource_type, resource_id, result, reason)
		VALUES ($1, $2, $3, 'board_narrative_section', $4, 'allow', $5)`,
		tenant, uuid.NewString(), storedApproveAction, uuid.NewString(), reason); err != nil {
		t.Fatalf("insert: %v", err)
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatalf("commit: %v", err)
	}
}

// approvalRouter mounts every route that serves audit-log payloads for a
// signed-in user holding role. The OPA middleware is not mounted, so what is
// tested is each handler and the payload gate.
func approvalRouter(t *testing.T, tenant, user uuid.UUID, role authz.Role) http.Handler {
	t.Helper()
	engine, err := authz.NewEngine(context.Background(), fixedRoles{role: role})
	if err != nil {
		t.Fatalf("authz.NewEngine: %v", err)
	}
	h := adminauditlog.New(appPool).WithAuthz(engine)
	r := chi.NewRouter()
	r.Use(func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
			ctx := authctx.WithCredential(req.Context(), credstore.Credential{
				ID:          "jwt:test-approval",
				TenantID:    tenant.String(),
				UserID:      user.String(),
				OwnerRoles:  []string{string(role)},
				TenantRoles: []string{string(role)},
			})
			next.ServeHTTP(w, req.WithContext(ctx))
		})
	})
	r.Use(tenancymw.Middleware)
	r.Get("/v1/activity/unified", h.ActivityList)
	r.Get("/v1/admin/audit-log/unified", h.UnifiedList)
	r.Get("/v1/admin/audit-log/export", h.ExportUnified)
	r.Get("/v1/admin/audit-log", h.List)
	return r
}

// approvalPayload returns the approval row's payload as the route serves it
// ("" when null) and whether the row is there.
func approvalPayload(t *testing.T, route string, body []byte) (string, bool) {
	t.Helper()
	var rows []map[string]any
	switch route {
	case "export":
		if err := json.Unmarshal(body, &rows); err != nil {
			t.Fatalf("decode export: %v: %s", err, body)
		}
	default:
		var resp map[string]any
		if err := json.Unmarshal(body, &resp); err != nil {
			t.Fatalf("decode: %v: %s", err, body)
		}
		key := "entries"
		if route == "admin-log" {
			key = "rows"
		}
		list, _ := resp[key].([]any)
		for _, e := range list {
			m, _ := e.(map[string]any)
			rows = append(rows, m)
		}
	}
	for _, row := range rows {
		action, _ := row["action"].(string)
		if route == "admin-log" {
			action, _ = row["event_type"].(string)
		}
		if action != storedApproveAction {
			continue
		}
		var payload any
		switch route {
		case "export":
			s, _ := row["payload_json"].(string)
			return s, true
		case "admin-log":
			payload = row["summary"]
		default:
			payload = row["payload_json"]
		}
		if payload == nil {
			return "", true
		}
		b, err := json.Marshal(payload)
		if err != nil {
			t.Fatalf("marshal: %v", err)
		}
		return string(b), true
	}
	return "", false
}

func TestNarrativeApprovalPayload_EveryRouteAndRole(t *testing.T) {
	from, to := gateWindow()
	window := fmt.Sprintf("from=%s&to=%s", from, to)
	routes := map[string]string{
		"activity":  "/v1/activity/unified?" + window,
		"unified":   "/v1/admin/audit-log/unified?" + window,
		"export":    "/v1/admin/audit-log/export?format=json&" + window,
		"admin-log": "/v1/admin/audit-log",
	}
	views := map[authz.Role]map[string]approvalView{
		authz.RoleAdmin:        {"activity": viewFull, "unified": viewFull, "export": viewFull, "admin-log": viewFull},
		authz.RoleGRCEngineer:  {"activity": viewMetadata, "unified": viewMetadata, "export": viewMetadata, "admin-log": viewRefused},
		authz.RoleAuditor:      {"activity": viewEnvelope, "unified": viewEnvelope, "export": viewEnvelope, "admin-log": viewRefused},
		authz.RoleControlOwner: {"activity": viewEnvelope, "unified": viewRefused, "export": viewRefused, "admin-log": viewRefused},
		authz.RoleViewer:       {"activity": viewEnvelope, "unified": viewRefused, "export": viewRefused, "admin-log": viewRefused},
	}
	for role, byRoute := range views {
		tenant, user := uuid.New(), uuid.New()
		cleanupUnifiedTables(t, tenant)
		seedApprovalRow(t, tenant)
		seedRole(t, tenant, user.String(), role)
		r := approvalRouter(t, tenant, user, role)
		for route, want := range byRoute {
			t.Run(string(role)+"/"+route, func(t *testing.T) {
				rec := httptest.NewRecorder()
				r.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, routes[route], nil))
				if want != viewFull && strings.Contains(rec.Body.String(), approvalMarker) {
					t.Fatalf("the difference is in the response: %s", rec.Body)
				}
				if want == viewRefused {
					if rec.Code != http.StatusForbidden {
						t.Fatalf("status = %d, want 403", rec.Code)
					}
					return
				}
				if rec.Code != http.StatusOK {
					t.Fatalf("status = %d: %s", rec.Code, rec.Body)
				}
				payload, found := approvalPayload(t, route, rec.Body.Bytes())
				if !found {
					t.Fatalf("no approval row: %s", rec.Body)
				}
				if want == viewEnvelope {
					if payload != "" {
						t.Fatalf("payload = %s, want none", payload)
					}
					return
				}
				for _, field := range []string{"control_coverage_summary", "2026-05-31", "stub", "v1", "p1", "text_changed"} {
					if !strings.Contains(payload, field) {
						t.Errorf("payload is missing %q: %s", field, payload)
					}
				}
				if got := strings.Contains(payload, approvalMarker); got != (want == viewFull) {
					t.Errorf("difference shown = %v: %s", got, payload)
				}
				if got := strings.Contains(payload, "difference"); got != (want == viewFull) {
					t.Errorf("difference fields shown = %v: %s", got, payload)
				}
			})
		}
	}
}

func TestNarrativeApprovalPayload_OtherTenantSeesNothing(t *testing.T) {
	tenant, other, user := uuid.New(), uuid.New(), uuid.New()
	cleanupUnifiedTables(t, tenant)
	seedApprovalRow(t, tenant)
	r := approvalRouter(t, other, user, authz.RoleAdmin)
	from, to := gateWindow()
	for _, url := range []string{
		fmt.Sprintf("/v1/activity/unified?from=%s&to=%s", from, to),
		fmt.Sprintf("/v1/admin/audit-log/unified?from=%s&to=%s", from, to),
		fmt.Sprintf("/v1/admin/audit-log/export?format=json&from=%s&to=%s", from, to),
		"/v1/admin/audit-log",
	} {
		rec := httptest.NewRecorder()
		r.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, url, nil))
		if rec.Code != http.StatusOK {
			t.Fatalf("GET %s: %d %s", url, rec.Code, rec.Body)
		}
		if body := rec.Body.String(); strings.Contains(body, approvalMarker) || strings.Contains(body, storedApproveAction) {
			t.Errorf("GET %s: another tenant's row is in the response: %s", url, body)
		}
	}
}
