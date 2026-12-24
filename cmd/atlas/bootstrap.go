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

// syncBootstrapTokenFile brings the bootstrap-token file (mode 0600, slice 073)
// in line at start. Once first install has ended (the marker is set) it
// removes the file whatever it holds, so a replica that did not see that
// sign-in drops its copy. Until then, token (empty when none is registered) is
// written while nobody has signed in; afterwards a file holding it is removed
// and any other value (a reset-bootstrap recovery key) is left alone. The file
// is a convenience, since the operator already holds the value, so nothing is
// changed when the answer is unknown.
func syncBootstrapTokenFile(
	ctx context.Context,
	isFirstInstall, anyoneSignedIn func(context.Context) (bool, error),
	token, dataDir string, log io.Writer,
) {
	path := platform.BootstrapTokenPath(dataDir)
	remove := func() {
		_, statErr := os.Stat(path)
		if err := platform.DeleteBootstrapToken(path, nil); err != nil {
			_, _ = fmt.Fprintf(log, "atlas: bootstrap-token file not removed: %v\n", err)
			return
		}
		if statErr == nil {
			_, _ = fmt.Fprintf(log, "atlas: removed the bootstrap-token file at %s: someone has signed in\n", path)
		}
	}
	first, err := isFirstInstall(ctx)
	if err != nil {
		_, _ = fmt.Fprintf(log, "atlas: bootstrap-token file left as it is: cannot read the install state: %v\n", err)
		return
	}
	if !first {
		remove()
		return
	}
	if token == "" {
		return
	}
	signedIn, err := anyoneSignedIn(ctx)
	switch {
	case err != nil:
		_, _ = fmt.Fprintf(log, "atlas: bootstrap-token file not written: cannot tell whether anyone has signed in: %v\n", err)
	case signedIn:
		if held, err := os.ReadFile(path); err == nil && string(held) == token {
			remove()
		}
	default:
		if err := platform.WriteBootstrapToken(path, token); err != nil {
			_, _ = fmt.Fprintf(log, "atlas: bootstrap-token file write skipped: %v\n", err)
			return
		}
		_, _ = fmt.Fprintf(log, "atlas: bootstrap-token file written at %s (mode 0600)\n", path)
	}
}
