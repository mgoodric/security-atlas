//go:build integration

package auth_test

import (
	"context"
	"errors"
	"testing"

	"github.com/google/uuid"

	"github.com/mgoodric/security-atlas/internal/scim"
	"github.com/mgoodric/security-atlas/internal/tenancy"
)

// An admin that SCIM provisioned keeps its address, so a sign-in carrying
// another address does not reach the account.
func TestOIDCCallback_SCIMAdmin_AddressIsKept(t *testing.T) {
	h := newHarness(t)
	tenant := uuid.New()
	h.insertTenant(t, tenant, "SCIM Org", "scim-org", true)
	userID := h.insertUser(t, tenant, seedUser{})
	if _, err := h.admin.Exec(context.Background(),
		`INSERT INTO user_roles (tenant_id, user_id, role, granted_by, origin)
		 VALUES ($1, $2, 'admin', 'admin:test', 'manual')`, tenant, userID.String()); err != nil {
		t.Fatalf("grant admin: %v", err)
	}
	ctx, err := tenancy.WithTenant(context.Background(), tenant.String())
	if err != nil {
		t.Fatalf("tenant context: %v", err)
	}
	_, err = scim.NewStore(h.app).WithAuthPool(h.admin).Replace(ctx, uuid.New(), tenant.String(), userID,
		scim.ReplaceInput{UserName: "renamed@example.com", DisplayName: "Founder", Active: true})
	if !errors.Is(err, scim.ErrAddressKept) {
		t.Errorf("replace err = %v, want ErrAddressKept", err)
	}

	idp := newFakeIdP(t)
	idp.emailVerified = true
	idp.email = "renamed@example.com"
	h.callbackVia(t, idp, tenant)

	if iss, sub := h.idpTuple(t, userID); iss != "" || sub != "" {
		t.Errorf("account idp tuple = (%q, %q), want empty", iss, sub)
	}
	if n := h.count(t, `SELECT COUNT(*) FROM sessions WHERE user_id = $1`, userID); n != 0 {
		t.Errorf("sessions for the account = %d, want 0", n)
	}
	if n := h.count(t, `SELECT COUNT(*) FROM users u JOIN user_roles r ON r.user_id = u.id::text
		WHERE u.id = $1 AND u.email = 'Founder@Example.com' AND r.role = 'admin'`, userID); n != 1 {
		t.Error("the account's address or role changed")
	}
}
