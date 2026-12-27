package localpassword

// #3377: super_admin is not granted to a person while a password of theirs
// that can sign in was last set through a reset link.

import (
	"context"
	"fmt"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/mgoodric/security-atlas/internal/auth/superadmin"
	"github.com/mgoodric/security-atlas/internal/db/advisorylock"
)

// LockAgainstGrants serialises a link's redemption against a super_admin
// grant until tx ends. It is the first lock either transaction takes.
func LockAgainstGrants(ctx context.Context, tx pgx.Tx) error {
	if err := advisorylock.Lock(ctx, tx, advisorylock.PasswordResetGrant, 0); err != nil {
		return fmt.Errorf("localpassword: acquire lock: %w", err)
	}
	return nil
}

// lastSetByLinkSQL looks at $1's row and every row sharing its identity, as
// superadmin's grant lookup does. A row's password was last set by a link when
// the newest of its password events in me_audit_log is a redemption; each
// event is written in the transaction that writes the password. A row with no
// event never had one. ActionResetIssue is left out: its row names the issuer.
var lastSetByLinkSQL = `
	WITH person AS (
		SELECT id, tenant_id, status, active FROM users WHERE id = $1
		UNION
		SELECT u.id, u.tenant_id, u.status, u.active
		  FROM users me
		  JOIN users u
		    ON u.idp_issuer = me.idp_issuer
		   AND u.idp_subject = me.idp_subject
		 WHERE me.id = $1
		   AND me.idp_issuer <> '' AND me.idp_subject <> ''
		   AND u.idp_issuer <> '' AND u.idp_subject <> ''
	)
	SELECT COALESCE(bool_or(p.id = $1), false), COALESCE(bool_or(p.id <> $1), false)
		  FROM person p
		  JOIN local_credentials c ON c.tenant_id = p.tenant_id AND c.user_id = p.id
		 WHERE ` + superadmin.UsableAccount("p") + `
		   AND (SELECT a.action FROM me_audit_log a
		         WHERE a.tenant_id = p.tenant_id AND a.user_id = p.id
		           AND a.action IN ($2, $3, $4)
		         ORDER BY a.occurred_at DESC, a.id DESC
		         LIMIT 1) = $3`

// SetByLink reports whether userID's own account, or another account of the
// same person, can sign in and has a password last set through a reset link. q
// must see users, local_credentials and me_audit_log in every tenant (the
// BYPASSRLS pool).
func SetByLink(ctx context.Context, q superadmin.Querier, userID uuid.UUID) (own, other bool, err error) {
	if err := q.QueryRow(ctx, lastSetByLinkSQL, userID,
		ActionChange, ActionResetAccept, ActionResetOperator).Scan(&own, &other); err != nil {
		return false, false, fmt.Errorf("localpassword: read password history: %w", err)
	}
	return own, other, nil
}
