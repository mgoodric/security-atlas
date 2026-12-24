package authz

import (
	"context"

	"github.com/mgoodric/security-atlas/internal/api/credstore"
	"github.com/mgoodric/security-atlas/internal/tenancy"
)

// EffectiveRoles is the roles Decide evaluates for cred, for a caller with
// no HTTP request to decide on (a gRPC handler): the roles the credential
// gives, plus the live user_roles of the user it names, inside the key's
// ceiling.
func EffectiveRoles(ctx context.Context, r RolesResolver, cred credstore.Credential) ([]Role, error) {
	var live []Role
	if cred.TenantID != "" && cred.UserID != "" {
		tctx, err := tenancy.WithTenant(ctx, cred.TenantID)
		if err != nil {
			return nil, err
		}
		if live, err = r.RolesFor(tctx, cred.TenantID, cred.UserID); err != nil {
			return nil, err
		}
	}
	return mergeRoles(derivedRolesFor(cred), CapRoles(cred, live)), nil
}
