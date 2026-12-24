package users

import (
	"context"
	"fmt"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
)

// IsEmailTaken reports whether err is Postgres refusing a second account for
// one email address in a tenant, in the same or another letter case (#3312).
func IsEmailTaken(err error) bool {
	return isUniqueViolationOn(err,
		"users_email_per_tenant_unique", "users_email_lower_per_tenant_unique")
}

// LocalSyntheticIssuer is the idp_issuer a local account is given when it is
// assigned to a tenant (slice 478 D1). No IdP signs it in.
const LocalSyntheticIssuer = "urn:atlas:local"

// DuplicateEmailAccount is one account whose address another account of its
// tenant holds in the same or another letter case.
type DuplicateEmailAccount struct {
	TenantID uuid.UUID
	UserID   uuid.UUID
	Email    string
	Status   string
	// SignIn lists how the account is used: sso, scim, password, super_admin.
	SignIn string
}

// beginner is a pool, or a transaction.
type beginner interface {
	Begin(ctx context.Context) (pgx.Tx, error)
}

// DuplicateEmails lists, across every tenant, the accounts that block
// migration 20261357000000. It reads the schema from before that migration.
// db must be a connection that bypasses RLS (atlas_migrate): row_security = off makes any
// other role fail here instead of reporting no duplicates.
func DuplicateEmails(ctx context.Context, db beginner) ([]DuplicateEmailAccount, error) {
	tx, err := db.Begin(ctx)
	if err != nil {
		return nil, fmt.Errorf("users: duplicate emails: %w", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	if _, err := tx.Exec(ctx, `SET LOCAL row_security = off`); err != nil {
		return nil, fmt.Errorf("users: duplicate emails: %w", err)
	}
	rows, err := tx.Query(ctx, `
		SELECT u.tenant_id, u.id, u.email, u.status,
		       concat_ws(',',
		           CASE WHEN u.idp_issuer NOT IN ('', $1) THEN 'sso' END,
		           CASE WHEN u.scim_managed THEN 'scim' END,
		           CASE WHEN EXISTS (SELECT 1 FROM local_credentials lc WHERE lc.user_id = u.id) THEN 'password' END,
		           CASE WHEN EXISTS (SELECT 1 FROM super_admins sa WHERE sa.user_id = u.id) THEN 'super_admin' END)
		  FROM users u
		 WHERE (u.tenant_id, lower(u.email)) IN (
		           SELECT tenant_id, lower(email) FROM users
		            GROUP BY tenant_id, lower(email) HAVING count(*) > 1)
		 ORDER BY u.tenant_id, lower(u.email), u.created_at, u.id`, LocalSyntheticIssuer)
	if err != nil {
		return nil, fmt.Errorf("users: duplicate emails: %w", err)
	}
	out, err := pgx.CollectRows(rows, pgx.RowToStructByPos[DuplicateEmailAccount])
	if err != nil {
		return nil, fmt.Errorf("users: duplicate emails: %w", err)
	}
	return out, nil
}
