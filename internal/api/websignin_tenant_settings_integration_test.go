//go:build integration

// Changing Allow self-approval, setting the bundle gate to advisory, or moving
// it off mandatory_tests takes a web sign-in; the organisation's other
// settings stay open to a command-line login.
package api_test

import (
	"context"
	"net/http"
	"strconv"
	"testing"
)

func (e *env3230) patchTenant(t *testing.T, token, body string) (int, map[string]any) {
	t.Helper()
	return e.call(t, http.MethodPatch, "/v1/tenants/"+e.tenant, token, "application/json", body)
}

func (e *env3230) tenantSettings(t *testing.T) (name string, allow bool, days, audits int) {
	t.Helper()
	if err := e.admin.QueryRow(context.Background(),
		`SELECT name, allow_self_approval, risk_review_cadence_days,
		        (SELECT count(*) FROM me_audit_log
		          WHERE tenant_id = t.id AND action = 'tenant_self_approval_update')
		   FROM tenants t WHERE id = $1`, e.tenant).Scan(&name, &allow, &days, &audits); err != nil {
		t.Fatalf("read tenant: %v", err)
	}
	return name, allow, days, audits
}

func TestChangingSelfApprovalNeedsAWebSignIn(t *testing.T) {
	e := newEnv3230(t)
	cli := e.device(t)
	name, _, days, _ := e.tenantSettings(t)

	for label, token := range map[string]string{"command-line login": cli, "tenant switched": e.switchTenant(t, cli)} {
		status, out := e.patchTenant(t, token,
			`{"allow_self_approval":true,"name":"changed `+e.tenant+`","risk_review_cadence_days":7}`)
		if status != http.StatusForbidden || out["code"] != "web_sign_in_required" {
			t.Fatalf("%s: turn on = %d %v; want 403 web_sign_in_required", label, status, out)
		}
		if n, allow, d, audits := e.tenantSettings(t); n != name || allow || d != days || audits != 0 {
			t.Fatalf("%s: refused request wrote: name %q allow %v days %d audits %d", label, n, allow, d, audits)
		}
	}

	// The current value is no change, so the rest of the request goes through.
	if status, out := e.patchTenant(t, cli, `{"allow_self_approval":false,"risk_review_cadence_days":7}`); status != http.StatusOK {
		t.Fatalf("current value plus another field = %d %v; want 200", status, out)
	}
	if _, allow, d, audits := e.tenantSettings(t); allow || d != 7 || audits != 0 {
		t.Fatalf("after no-change: allow %v days %d audits %d", allow, d, audits)
	}
	if status, out := e.patchTenant(t, cli, `{"risk_review_cadence_days":8}`); status != http.StatusOK {
		t.Fatalf("other field alone = %d %v; want 200", status, out)
	}

	if status, out := e.patchTenant(t, e.web, `{"allow_self_approval":true}`); status != http.StatusOK {
		t.Fatalf("web turn on = %d %v; want 200", status, out)
	}
	if _, allow, _, audits := e.tenantSettings(t); !allow || audits != 1 {
		t.Fatalf("after web change: allow %v audits %d", allow, audits)
	}
	if status, out := e.patchTenant(t, cli, `{"allow_self_approval":false}`); status != http.StatusForbidden {
		t.Fatalf("command-line turn off = %d %v; want 403", status, out)
	}
}

func TestBundleGateModeChangesAndSignIn(t *testing.T) {
	e := newEnv3230(t)
	cli := e.device(t)
	gate := func() (mode string) {
		if err := e.admin.QueryRow(context.Background(),
			`SELECT bundle_gate_mode FROM tenants WHERE id = $1`, e.tenant).Scan(&mode); err != nil {
			t.Fatalf("read gate: %v", err)
		}
		return mode
	}
	refused := func(mode string) {
		t.Helper()
		name, _, days, _ := e.tenantSettings(t)
		was := gate()
		status, out := e.patchTenant(t, cli,
			`{"bundle_gate_mode":"`+mode+`","name":"changed `+e.tenant+`","risk_review_cadence_days":`+strconv.Itoa(days+1)+`}`)
		if status != http.StatusForbidden || out["code"] != "web_sign_in_required" {
			t.Fatalf("command-line %s to %s = %d %v; want 403 web_sign_in_required", was, mode, status, out)
		}
		if n, _, d, _ := e.tenantSettings(t); n != name || d != days || gate() != was {
			t.Fatalf("refused request wrote: name %q days %d gate %s", n, d, gate())
		}
	}
	allowed := func(token, mode string) {
		t.Helper()
		was := gate()
		status, out := e.patchTenant(t, token, `{"bundle_gate_mode":"`+mode+`"}`)
		if status != http.StatusOK || gate() != mode {
			t.Fatalf("%s to %s = %d %v, gate %s; want 200", was, mode, status, out, gate())
		}
	}

	refused("advisory") // from strict
	allowed(cli, "mandatory_tests")
	allowed(cli, "mandatory_tests") // the stored value is no change
	refused("strict")
	refused("advisory")
	allowed(e.web, "strict")
	allowed(e.web, "advisory")
	allowed(cli, "advisory") // the stored value is no change
	allowed(cli, "strict")
	allowed(e.web, "advisory")
	allowed(cli, "mandatory_tests")
	allowed(e.web, "advisory")
}

// The value compared is the one the write replaces: a change still open when
// the request arrives is waited for, not read around.
func TestSelfApprovalComparedUnderTheRowLock(t *testing.T) {
	e := newEnv3230(t)
	cli := e.device(t)
	name, _, _, _ := e.tenantSettings(t)

	ctx := context.Background()
	tx, err := e.admin.Begin(ctx)
	if err != nil {
		t.Fatalf("begin: %v", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	if _, err := tx.Exec(ctx, `UPDATE tenants SET allow_self_approval = true WHERE id = $1`, e.tenant); err != nil {
		t.Fatalf("turn on: %v", err)
	}

	done := make(chan int, 1)
	go func() {
		status, _ := e.patchTenant(t, cli, `{"allow_self_approval":false,"name":"changed `+e.tenant+`"}`)
		done <- status
	}()
	e.lockWaiters(t, 1)
	if err := tx.Commit(ctx); err != nil {
		t.Fatalf("commit: %v", err)
	}

	if status := <-done; status != http.StatusForbidden {
		t.Fatalf("status = %d; want 403", status)
	}
	if n, allow, _, _ := e.tenantSettings(t); n != name || !allow {
		t.Fatalf("name %q allow %v; want unchanged name and the setting on", n, allow)
	}
}
