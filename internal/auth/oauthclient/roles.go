package oauthclient

import (
	"context"
	"encoding/json"
	"fmt"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"

	"github.com/mgoodric/security-atlas/internal/db/dbx"
	"github.com/mgoodric/security-atlas/internal/tenancy"
)

// A client_credentials token holds the roles in user_roles under its
// subject, in the tenant the client is bound to. The server reads them on
// every request, so a grant or a revoke reaches tokens already issued.

// subjectPrefix matches oauth.MachineSubjectPrefix, which this package
// cannot import.
const subjectPrefix = "oauth_client:"

// roleChangeAction and roleChangeActor are the me_audit_log values of a
// grant or revoke: the role-replacement action the API writes, and the
// principal of an operator at the CLI, which names no user.
const (
	roleChangeAction = "user_roles_replace"
	roleChangeActor  = "operator:atlas-cli"
)

// GrantRole gives the client role in tenant. Granting a held role is a no-op.
func (s *Store) GrantRole(ctx context.Context, tenant uuid.UUID, clientID, role string) error {
	return s.changeRole(ctx, tenant, clientID,
		`INSERT INTO user_roles (tenant_id, user_id, role, granted_by)
		 VALUES ($1, $2, $3, 'atlas-cli') ON CONFLICT (tenant_id, user_id, role) DO NOTHING`,
		role)
}

// RevokeRole takes role from the client in tenant. Revoking a role it does
// not hold is a no-op.
func (s *Store) RevokeRole(ctx context.Context, tenant uuid.UUID, clientID, role string) error {
	return s.changeRole(ctx, tenant, clientID,
		`DELETE FROM user_roles WHERE tenant_id = $1 AND user_id = $2 AND role = $3`,
		role)
}

// changeRole runs stmt and, when it changed a row, records the client's roles
// before and after in me_audit_log, in the same transaction.
func (s *Store) changeRole(ctx context.Context, tenant uuid.UUID, clientID, stmt, role string) error {
	tctx, err := tenancy.WithTenant(ctx, tenant.String())
	if err != nil {
		return err
	}
	subject := subjectPrefix + clientID
	err = pgx.BeginFunc(tctx, s.pool, func(tx pgx.Tx) error {
		if err := tenancy.ApplyTenant(tctx, tx); err != nil {
			return err
		}
		before, err := subjectRoles(tctx, tx, tenant, subject)
		if err != nil {
			return err
		}
		tag, err := tx.Exec(tctx, stmt, tenant, subject, role)
		if err != nil || tag.RowsAffected() == 0 {
			return err
		}
		after, err := subjectRoles(tctx, tx, tenant, subject)
		if err != nil {
			return err
		}
		return auditRoleChange(tctx, tx, tenant, clientID, before, after)
	})
	if err != nil {
		return fmt.Errorf("oauthclient: role: %w", err)
	}
	return nil
}

func subjectRoles(ctx context.Context, tx pgx.Tx, tenant uuid.UUID, subject string) ([]string, error) {
	rows, err := tx.Query(ctx,
		`SELECT role FROM user_roles WHERE tenant_id = $1 AND user_id = $2 ORDER BY role`,
		tenant, subject)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, pgx.RowTo[string])
}

// auditRoleChange writes the row in the shape of an API role replacement.
// As for an operator password reset, user_id is the account changed.
func auditRoleChange(ctx context.Context, tx pgx.Tx, tenant uuid.UUID, clientID string, before, after []string) error {
	subject := subjectPrefix + clientID
	beforeJSON, err := json.Marshal(map[string]any{"target_user_id": subject, "roles": before})
	if err != nil {
		return err
	}
	afterJSON, err := json.Marshal(map[string]any{
		"target_user_id": subject,
		"dest_tenant_id": tenant.String(),
		"roles":          after,
		"cross_tenant":   false,
	})
	if err != nil {
		return err
	}
	// client_id is a UUID as issued today; the column takes nothing else.
	userID, err := uuid.Parse(clientID)
	if err != nil {
		userID = uuid.Nil
	}
	principal := roleChangeActor
	return dbx.New(tx).InsertMeAuditLog(ctx, dbx.InsertMeAuditLogParams{
		TenantID:       pgtype.UUID{Bytes: tenant, Valid: true},
		UserID:         pgtype.UUID{Bytes: userID, Valid: true},
		Action:         roleChangeAction,
		Before:         beforeJSON,
		After:          afterJSON,
		ActorPrincipal: &principal,
	})
}
