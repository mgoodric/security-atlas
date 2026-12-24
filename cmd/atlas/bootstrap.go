package main

import (
	"context"
	"fmt"
	"io"
	"os"
	"strings"

	"github.com/mgoodric/security-atlas/internal/api/credstore"
	"github.com/mgoodric/security-atlas/internal/platform"
)

// isPlaceholder reports a value copied from an example, however padded.
func isPlaceholder(token string) bool {
	t := strings.ToLower(strings.TrimSpace(token))
	return t == "none" || strings.HasPrefix(t, "changeme") || strings.HasPrefix(t, "change_me")
}

// registerBootstrapAdmin registers the operator's ATLAS_BOOTSTRAP_TOKEN as an
// admin credential for tenant, and reports whether it did. The token is a
// secret: nothing here writes it to log. A placeholder copied from an example
// file is refused, because anyone can guess it.
func registerBootstrapAdmin(
	issue func(tenantID, token string) (credstore.Credential, error),
	tenant, token string, log io.Writer,
) (bool, error) {
	switch {
	case token == "" && tenant == "":
		return false, nil
	case token == "":
		_, _ = fmt.Fprintln(log, "atlas: ATLAS_BOOTSTRAP_TOKEN is not set — no bootstrap credential registered")
		return false, nil
	case tenant == "":
		_, _ = fmt.Fprintln(log, "atlas: ATLAS_BOOTSTRAP_TOKEN set but ATLAS_BOOTSTRAP_TENANT empty — no bootstrap credential registered")
		return false, nil
	case strings.EqualFold(strings.TrimSpace(token), "none"):
		_, _ = fmt.Fprintln(log, "atlas: ATLAS_BOOTSTRAP_TOKEN is none — bootstrap token turned off")
		return false, nil
	case isPlaceholder(token):
		_, _ = fmt.Fprintln(log, "atlas: ATLAS_BOOTSTRAP_TOKEN is a placeholder value — no bootstrap credential registered. "+
			"Set it to a random value (openssl rand -hex 32).")
		return false, nil
	}
	cred, err := issue(tenant, token)
	if err != nil {
		return false, err
	}
	_, _ = fmt.Fprintf(log, "atlas: fixed-token admin credential registered: id=%s tenant=%s last4=%s\n",
		cred.ID, cred.TenantID, cred.Last4)
	return true, nil
}

// syncBootstrapTokenFile keeps the bootstrap-token file (mode 0600, slice 073)
// for a first sign-in only. Until someone has signed in it writes the file;
// after that it removes a file holding this token and leaves any other value
// (a reset-bootstrap recovery key) alone. The file is a convenience, since the
// operator already holds the value, so nothing is written when the answer is
// unknown.
func syncBootstrapTokenFile(
	ctx context.Context,
	anyoneSignedIn func(context.Context) (bool, error),
	token, dataDir string, log io.Writer,
) {
	path := platform.BootstrapTokenPath(dataDir)
	signedIn, err := anyoneSignedIn(ctx)
	switch {
	case err != nil:
		_, _ = fmt.Fprintf(log, "atlas: bootstrap-token file not written: cannot tell whether anyone has signed in: %v\n", err)
	case signedIn:
		held, err := os.ReadFile(path)
		if err != nil || string(held) != token {
			return
		}
		if err := platform.DeleteBootstrapToken(path, nil); err != nil {
			_, _ = fmt.Fprintf(log, "atlas: bootstrap-token file not removed: %v\n", err)
			return
		}
		_, _ = fmt.Fprintf(log, "atlas: removed the bootstrap-token file at %s: someone has signed in\n", path)
	default:
		if err := platform.WriteBootstrapToken(path, token); err != nil {
			_, _ = fmt.Fprintf(log, "atlas: bootstrap-token file write skipped: %v\n", err)
			return
		}
		_, _ = fmt.Fprintf(log, "atlas: bootstrap-token file written at %s (mode 0600)\n", path)
	}
}
