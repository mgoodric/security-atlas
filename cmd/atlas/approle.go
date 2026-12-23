package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"time"

	"github.com/jackc/pgx/v5"
)

// appRole is the application role of the install guides. The migrations grant
// to it by name, and row-level security binds it.
const appRole = "atlas_app"

const (
	appRoleAttemptTimeout = 5 * time.Second
	appRoleRetryInterval  = 2 * time.Second
	// Retries between two "cannot check yet" lines (about 30 seconds).
	appRoleLogEvery = 15
)

// errWrongAppRole stops the server: DATABASE_URL_APP connected, but not as a
// role that tenant isolation holds on.
var errWrongAppRole = errors.New("DATABASE_URL_APP must connect as the " + appRole + " role")

type rowQuerier interface {
	QueryRow(ctx context.Context, sql string, args ...any) pgx.Row
}

// checkAppRole asks the database which role the application pool has. It
// returns errWrongAppRole (wrapped) for a wrong role. Any other error means the
// question could not be asked, and is not a verdict on the role. That does not
// keep the server up: loading stored credentials exits when it cannot reach the
// database, and over the app pool (no DATABASE_URL) also on a refused login.
func checkAppRole(ctx context.Context, db rowQuerier) error {
	ctx, cancel := context.WithTimeout(ctx, appRoleAttemptTimeout)
	defer cancel()

	var role string
	var super, bypass bool
	if err := db.QueryRow(ctx,
		`SELECT rolname, rolsuper, rolbypassrls FROM pg_roles WHERE rolname = current_user`,
	).Scan(&role, &super, &bypass); err != nil {
		return err
	}
	if role == appRole && !super && !bypass {
		return nil
	}
	return fmt.Errorf("%w: it connects as %q (superuser=%t, bypassrls=%t). "+
		"Set DATABASE_URL_APP to the %s connection string; %s must be NOSUPERUSER NOBYPASSRLS. "+
		"DATABASE_URL is the separate atlas_migrate connection",
		errWrongAppRole, role, super, bypass, appRole, appRole)
}

// awaitAppRole repeats checkAppRole until the database answers. It returns the
// wrong-role error, or nil for the right role and on shutdown.
func awaitAppRole(ctx context.Context, db rowQuerier, interval time.Duration, log io.Writer) error {
	for attempt := 1; ; attempt++ {
		err := checkAppRole(ctx, db)
		switch {
		case err == nil:
			_, _ = fmt.Fprintln(log, "atlas: DATABASE_URL_APP role check passed")
			return nil
		case errors.Is(err, errWrongAppRole):
			return err
		case ctx.Err() != nil:
			return nil
		case attempt%appRoleLogEvery == 1:
			_, _ = fmt.Fprintf(log, "atlas: cannot check the DATABASE_URL_APP role yet (retrying): %v\n", err)
		}
		select {
		case <-ctx.Done():
			return nil
		case <-time.After(interval):
		}
	}
}

// verifyAppRoleAtStart makes the first attempt. A wrong role exits the process.
// It returns false when the database could not be asked, so the caller keeps
// trying while the server runs.
func verifyAppRoleAtStart(ctx context.Context, db rowQuerier) bool {
	err := checkAppRole(ctx, db)
	if errors.Is(err, errWrongAppRole) {
		fmt.Fprintf(os.Stderr, "atlas: %v\n", err)
		os.Exit(1)
	}
	return err == nil
}
