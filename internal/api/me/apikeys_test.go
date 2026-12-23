package me

import (
	"slices"
	"testing"

	"github.com/mgoodric/security-atlas/internal/authz"
)

func TestKeyRoles(t *testing.T) {
	t.Parallel()
	for name, c := range map[string]struct {
		requested []string
		live      []authz.Role
		want      []string
		refused   bool
	}{
		"default for admin is viewer": {nil, []authz.Role{authz.RoleAdmin}, []string{"viewer"}, false},
		"default is the least held":   {nil, []authz.Role{authz.RoleGRCEngineer, authz.RoleControlOwner}, []string{"control_owner"}, false},
		"no role, no key":             {nil, nil, nil, true},
		"admin may name any role":     {[]string{"auditor", "auditor"}, []authz.Role{authz.RoleAdmin}, []string{"auditor"}, false},
		"held role":                   {[]string{"viewer"}, []authz.Role{authz.RoleViewer}, []string{"viewer"}, false},
		"role not held":               {[]string{"admin"}, []authz.Role{authz.RoleViewer}, nil, true},
		"free text is not a key role": {[]string{"security"}, []authz.Role{authz.RoleAdmin}, nil, true},
	} {
		got, msg := keyRoles(c.requested, c.live)
		if (msg != "") != c.refused || !slices.Equal(got, c.want) {
			t.Errorf("%s: keyRoles = %v %q; want %v refused=%v", name, got, msg, c.want, c.refused)
		}
	}
}
