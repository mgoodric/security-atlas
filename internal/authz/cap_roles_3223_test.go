package authz_test

import (
	"slices"
	"testing"

	"github.com/mgoodric/security-atlas/internal/api/credstore"
	"github.com/mgoodric/security-atlas/internal/authz"
)

func TestCapRoles(t *testing.T) {
	t.Parallel()
	live := []authz.Role{authz.RoleAdmin}
	bound := credstore.Credential{ID: "key_1", UserID: "u", OwnerRoles: []string{"viewer"}}
	if got := authz.CapRoles(bound, live); !slices.Equal(got, []authz.Role{authz.RoleViewer}) {
		t.Errorf("capped key = %v; want [viewer]", got)
	}
	session := credstore.Credential{ID: "jwt:1", UserID: "u", OwnerRoles: []string{"viewer"}}
	if got := authz.CapRoles(session, live); !slices.Equal(got, live) {
		t.Errorf("session = %v; want the live roles", got)
	}
}
