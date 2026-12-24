package main

import (
	"context"
	"errors"
	"fmt"
	"os"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/spf13/cobra"

	"github.com/mgoodric/security-atlas/internal/auth/oauthclient"
	"github.com/mgoodric/security-atlas/internal/authz"
)

func newOAuthGrantRoleCmd() *cobra.Command {
	return newOAuthRoleCmd("grant-role", "give an OAuth client a role in its tenant",
		(*oauthclient.Store).Lookup, (*oauthclient.Store).GrantRole)
}

func newOAuthRevokeRoleCmd() *cobra.Command {
	// Disabled clients included: a role outlives the disable, on tokens
	// already issued and if the client is enabled again.
	return newOAuthRoleCmd("revoke-role", "take a role from an OAuth client",
		(*oauthclient.Store).LookupIncludingDisabled, (*oauthclient.Store).RevokeRole)
}

func newOAuthRoleCmd(
	use, short string,
	lookup func(*oauthclient.Store, context.Context, string) (*oauthclient.Client, error),
	apply func(*oauthclient.Store, context.Context, uuid.UUID, string, string) error,
) *cobra.Command {
	return &cobra.Command{
		Use:   use + " <client_id> <role>",
		Short: short,
		Long: short + `.

The role is one of admin, grc_engineer, control_owner, auditor or viewer, and
applies in the tenant the client is bound to. Uploading a control bundle takes
admin.

A client's token also carries a grc_engineer default, and a granted role is
added to it: granting viewer or auditor does not restrict a client.

Disabling a client stops new tokens, not the ones already issued, and leaves
its roles in place. revoke-role works on a disabled client; grant-role does
not.

Requires DATABASE_URL in the environment.`,
		Args: cobra.ExactArgs(2),
		RunE: func(cmd *cobra.Command, args []string) error {
			clientID, role := args[0], authz.Role(args[1])
			if !authz.IsCanonical(role) {
				return fmt.Errorf("unknown role %q; use one of %v", role, authz.CanonicalRoles())
			}
			dsn := os.Getenv("DATABASE_URL")
			if dsn == "" {
				return fmt.Errorf("DATABASE_URL is required for `oauth %s`", use)
			}
			ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
			defer cancel()
			pool, err := pgxpool.New(ctx, dsn)
			if err != nil {
				return fmt.Errorf("open pgxpool: %w", err)
			}
			defer pool.Close()

			store := oauthclient.New(pool)
			client, err := lookup(store, ctx, clientID)
			if errors.Is(err, oauthclient.ErrUnknownClient) {
				return fmt.Errorf("no OAuth client with client_id %q", clientID)
			} else if err != nil {
				return fmt.Errorf("look up client: %w", err)
			}
			if client.TenantID == nil || *client.TenantID == uuid.Nil {
				return fmt.Errorf("client %q is bound to no tenant; run `oauth bind-client` first", clientID)
			}
			if err := apply(store, ctx, *client.TenantID, client.ClientID, string(role)); err != nil {
				return fmt.Errorf("%s: %w", use, err)
			}
			_, err = fmt.Fprintf(cmd.OutOrStdout(), "%s: client_id %s role %s tenant_id %s\n", use, client.ClientID, role, *client.TenantID)
			return err
		},
	}
}
