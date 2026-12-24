// A grant counts only on an account that can sign in: a users row with status
// 'active' AND active (users.SignInAllowed). Every reader and every "is there
// another super_admin?" check uses the conditions here.
package superadmin

import (
	"context"
	"fmt"
	"log/slog"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/mgoodric/security-atlas/internal/db/advisorylock"
)

// Querier is the QueryRow of a pool, connection or tx.
type Querier interface {
	QueryRow(ctx context.Context, sql string, args ...any) pgx.Row
}

// Lock takes the transaction lock that serialises every change to which
// accounts hold a usable grant, so two of them cannot each count the other's.
func Lock(ctx context.Context, tx pgx.Tx) error {
	if err := advisorylock.Lock(ctx, tx, advisorylock.SuperAdminDemote, 0); err != nil {
		return fmt.Errorf("superadmin: acquire lock: %w", err)
	}
	return nil
}

// OtherUsable reports whether an account other than userID holds a grant and
// can sign in. q must see users rows in every tenant (the BYPASSRLS pool).
func OtherUsable(ctx context.Context, q Querier, userID uuid.UUID) (bool, error) {
	var another bool
	if err := q.QueryRow(ctx,
		`SELECT EXISTS (
		     SELECT 1 FROM super_admins sa JOIN users u ON u.id = sa.user_id
		      WHERE `+UsableAccount("u")+` AND sa.user_id <> $1)`,
		userID,
	).Scan(&another); err != nil {
		return false, fmt.Errorf("superadmin: count usable grants: %w", err)
	}
	return another, nil
}

// UsableAccount is the SQL condition for the users row named alias being able
// to sign in. Every query that asks this uses it. alias is written in this
// repo, never input.
func UsableAccount(alias string) string {
	return fmt.Sprintf(`%[1]s.status = 'active' AND %[1]s.active`, alias)
}

// HasUsableAccount is a SQL condition: col names a users row that can sign
// in. An id with no users row does not pass. col is a column or parameter
// reference written in this repo, never input.
func HasUsableAccount(col string) string {
	return fmt.Sprintf(`EXISTS (SELECT 1 FROM users x WHERE x.id = %s AND %s)`, col, UsableAccount("x"))
}

// NoneUsable reports an install that has been provisioned (it has users or
// grants) and has no account that can act as super_admin. q must see users
// rows in every tenant.
func NoneUsable(ctx context.Context, q Querier) (bool, error) {
	var none bool
	if err := q.QueryRow(ctx,
		`SELECT (EXISTS (SELECT 1 FROM users) OR EXISTS (SELECT 1 FROM super_admins))
		    AND NOT EXISTS (
		        SELECT 1 FROM super_admins sa JOIN users u ON u.id = sa.user_id
		         WHERE `+UsableAccount("u")+`)`,
	).Scan(&none); err != nil {
		return false, fmt.Errorf("superadmin: look for a usable grant: %w", err)
	}
	return none, nil
}

// startupCheckTimeout bounds WarnIfNoneUsable at boot.
const startupCheckTimeout = 5 * time.Second

// WarnIfNoneUsable logs a warning when NoneUsable, and when it cannot tell.
// It never fails a boot: recovery needs the database, not a stopped server.
func WarnIfNoneUsable(ctx context.Context, q Querier, log *slog.Logger) {
	ctx, cancel := context.WithTimeout(ctx, startupCheckTimeout)
	defer cancel()
	none, err := NoneUsable(ctx, q)
	switch {
	case err != nil:
		log.WarnContext(ctx, "atlas: could not check for a usable super_admin", "error", err)
	case none:
		log.WarnContext(ctx, "atlas: no super_admin account can sign in; see \"Super admin grants on accounts that cannot sign in\" in the upgrade notes")
	}
}
