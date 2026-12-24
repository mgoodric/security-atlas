// What a SCIM activation change does to a super_admin grant held on the
// account. A deactivation may not take away the last usable grant, and a
// reactivation does not bring one back while another super_admin exists.
package scim

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"

	"github.com/mgoodric/security-atlas/internal/auth/superadmin"
	"github.com/mgoodric/security-atlas/internal/db/dbx"
)

const grantEnded = "ended"

var errNoAuthPool = errors.New("scim: no auth pool to count super_admins")

// grantCounter returns the connection that counts grants across tenants,
// taken before the transaction locks anything. It is nil with no auth pool.
func (s *Store) grantCounter(ctx context.Context) (superadmin.Querier, func(), error) {
	if s.authPool == nil {
		return nil, func() {}, nil
	}
	conn, err := s.authPool.Acquire(ctx)
	if err != nil {
		return nil, nil, fmt.Errorf("scim: acquire auth connection: %w", err)
	}
	return conn, conn.Release, nil
}

// lockAndRead takes the locks a change of `active` or of the address needs and
// then reads the account, so every decision rests on the account and its roles
// as they are under the locks. The order is the tenant's admin roster, then the
// super_admin lock; a request that does neither takes neither.
func (s *Store) lockAndRead(ctx context.Context, tx pgx.Tx, q *dbx.Queries, tenantID pgtype.UUID, id uuid.UUID, lock, deactivates bool) (dbx.User, adminWatch, error) {
	var watch adminWatch
	if lock {
		var err error
		if watch, err = s.watchAdmins(ctx, q, tenantID, deactivates); err != nil {
			return dbx.User{}, adminWatch{}, err
		}
		if err := superadmin.Lock(ctx, tx); err != nil {
			return dbx.User{}, adminWatch{}, err
		}
	}
	user, err := q.GetUserByID(ctx, dbx.GetUserByIDParams{
		TenantID: tenantID, ID: pgtype.UUID{Bytes: id, Valid: true},
	})
	if errors.Is(err, pgx.ErrNoRows) {
		return dbx.User{}, adminWatch{}, ErrUserNotFound
	}
	return user, watch, err
}

// refusalReportTimeout bounds the report of a refusal, which outlives a
// caller that hangs up.
const refusalReportTimeout = 10 * time.Second

// reportIfRefused records a refused request: the caller is a machine, so the
// status code alone may reach nobody. Call it after the refused transaction has
// rolled back. It writes a scim_audit_log row in a transaction of its own, and
// for a refused deactivation notifies the super_admins. A failure is logged and
// the refusal stands.
func (s *Store) reportIfRefused(ctx context.Context, cause error, actorCredentialID uuid.UUID, tenantID pgtype.UUID, targetID uuid.UUID) {
	attrs := []any{"tenant_id", uuid.UUID(tenantID.Bytes), "user_id", targetID, "credential_id", actorCredentialID}
	if errors.Is(cause, ErrAddressKept) {
		s.reportAddressRefused(ctx, actorCredentialID, tenantID, targetID, attrs)
		return
	}
	if !errors.Is(cause, ErrLastSuperAdmin) {
		return
	}
	slog.WarnContext(ctx, "scim: refused to deactivate the last active super_admin; the account stays active", attrs...)
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), refusalReportTimeout)
	defer cancel()
	err := s.inTxWith(ctx, func(ctx context.Context, tx pgx.Tx, q *dbx.Queries) error {
		detail := map[string]any{"reason": "last_active_super_admin"}
		var notified int32
		if err := savepoint(ctx, tx, func(db dbx.DBTX) error {
			return db.QueryRow(ctx,
				`SELECT notify_super_admins_deprovision_refused($1, $2)`, tenantID, targetID,
			).Scan(&notified)
		}); err != nil {
			slog.ErrorContext(ctx, "scim: refused deactivation: notify super-admins failed",
				append(attrs, "error", err)...)
			detail["notify_error"] = notifyErrorDetail(err)
		} else {
			detail["super_admins_notified"] = notified
		}
		return s.writeAudit(ctx, q, tenantID, actorCredentialID, targetID, ActionDeprovisionRefused, detail)
	})
	if err != nil {
		slog.ErrorContext(ctx, "scim: refused deactivation: audit write failed", append(attrs, "error", err)...)
	}
}

func (s *Store) reportAddressRefused(ctx context.Context, actorCredentialID uuid.UUID, tenantID pgtype.UUID, targetID uuid.UUID, attrs []any) {
	slog.WarnContext(ctx, "scim: refused to change the address of an account that keeps it", attrs...)
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), refusalReportTimeout)
	defer cancel()
	err := s.inTx(ctx, func(ctx context.Context, q *dbx.Queries) error {
		return s.writeAudit(ctx, q, tenantID, actorCredentialID, targetID, ActionAddressChangeRefused,
			map[string]any{"reason": "address_kept"})
	})
	if err != nil {
		slog.ErrorContext(ctx, "scim: refused address change: audit write failed", append(attrs, "error", err)...)
	}
}

// guardGrant applies the rules above to an account going from wasUsable to
// usable, before the account is written. The caller holds the super_admin lock
// and has read the account under it and the tenant's RLS. It returns grantEnded when it ends the grant.
func guardGrant(ctx context.Context, tx pgx.Tx, counter superadmin.Querier, actorCredentialID, tenantID, userID uuid.UUID, wasUsable, usable bool) (string, error) {
	if wasUsable == usable {
		return "", nil
	}
	var held bool
	if err := tx.QueryRow(ctx,
		`SELECT EXISTS (SELECT 1 FROM super_admins WHERE user_id = $1)`, userID,
	).Scan(&held); err != nil {
		return "", fmt.Errorf("scim: read super_admin grant: %w", err)
	}
	if !held {
		return "", nil
	}
	if counter == nil {
		return "", errNoAuthPool
	}
	another, err := superadmin.OtherUsable(ctx, counter, userID)
	if err != nil {
		return "", err
	}
	if !usable {
		if !another {
			return "", ErrLastSuperAdmin
		}
		return "", nil
	}
	if !another {
		// Restoring the only grant is how an install with no working
		// super_admin gets one back.
		return "", nil
	}
	if _, err := tx.Exec(ctx, `DELETE FROM super_admins WHERE user_id = $1`, userID); err != nil {
		return "", fmt.Errorf("scim: delete super_admin: %w", err)
	}
	// A SCIM caller has no user id: the actor is its credential.
	payload, err := json.Marshal(map[string]any{
		"super_admin_grant": grantEnded,
		"cause":             "account_reactivated",
		"actor_type":        "scim_credential",
	})
	if err != nil {
		return "", fmt.Errorf("scim: marshal audit payload: %w", err)
	}
	if _, err := tx.Exec(ctx,
		`INSERT INTO super_admin_audit_log
		 (action, target_user_id, actor_user_id, actor_tenant_id, payload_json)
		 VALUES ('super_admin_revoke', $1, $2, $3, $4)`,
		userID, actorCredentialID, tenantID, payload,
	); err != nil {
		return "", fmt.Errorf("scim: insert super_admin_audit_log: %w", err)
	}
	return grantEnded, nil
}
