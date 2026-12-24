package main

// #3226: the recovery path for a locked-out only admin. It writes to the
// database directly, so it needs what only the operator holds.

import (
	"bufio"
	"context"
	"fmt"
	"os"
	"strings"
	"text/tabwriter"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/spf13/cobra"

	"github.com/mgoodric/security-atlas/internal/auth/localpassword"
	"github.com/mgoodric/security-atlas/internal/auth/users"
)

func newUsersCmd() *cobra.Command {
	cmd := &cobra.Command{
		Use:   "users",
		Short: "operator actions on user accounts",
	}
	cmd.AddCommand(newUsersResetPasswordCmd())
	cmd.AddCommand(newUsersDuplicateEmailsCmd())
	return cmd
}

func newUsersResetPasswordCmd() *cobra.Command {
	var dsn, tenant, email string
	cmd := &cobra.Command{
		Use:   "reset-password",
		Short: "set a local account's password, read from stdin, and end its sessions",
		Long: "Set the password of an existing local account and sign it out everywhere. " +
			"For when nobody can sign in to issue a reset link. Reads the new password from " +
			"the first line of stdin. Needs the atlas_migrate role (--dsn or DATABASE_URL).",
		Args: cobra.NoArgs,
		PreRunE: func(_ *cobra.Command, _ []string) error {
			if dsn == "" {
				dsn = os.Getenv("DATABASE_URL")
			}
			if dsn == "" {
				return fmt.Errorf("--dsn or DATABASE_URL is required (use atlas_migrate role for write access)")
			}
			if email == "" {
				return fmt.Errorf("--email is required")
			}
			return nil
		},
		RunE: func(cmd *cobra.Command, _ []string) error {
			// The password is read from stdin, never a flag, so it stays
			// out of the process list.
			line, err := bufio.NewReader(cmd.InOrStdin()).ReadString('\n')
			if err != nil && line == "" {
				return fmt.Errorf("read password from stdin: %w", err)
			}
			ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
			defer cancel()
			pool, err := pgxpool.New(ctx, dsn)
			if err != nil {
				return fmt.Errorf("pgxpool: %w", err)
			}
			defer pool.Close()
			tenantID, err := chooseTenant(ctx, cmd.ErrOrStderr(), "--tenant-id", tenant, newTenantResolver(pool))
			if err != nil {
				return err
			}
			if err := localpassword.NewStore(pool, nil, nil).OperatorSet(ctx, tenantID, email, strings.TrimRight(line, "\r\n")); err != nil {
				return err
			}
			_, _ = fmt.Fprintf(cmd.OutOrStdout(), "password set for %s; their other sessions have ended\n", email)
			return nil
		},
	}
	cmd.Flags().StringVar(&dsn, "dsn", "", "Postgres DSN (env: DATABASE_URL)")
	cmd.Flags().StringVar(&tenant, "tenant-id", "", tenantFlagHelp)
	cmd.Flags().StringVar(&email, "email", "", "the account's email address")
	return cmd
}

func newUsersDuplicateEmailsCmd() *cobra.Command {
	var dsn string
	cmd := &cobra.Command{
		Use:   "duplicate-emails",
		Short: "list accounts in one tenant whose email addresses differ only in letter case",
		Long: "List, per tenant, the accounts that stop an upgrade because another account " +
			"of the tenant has the same email address in another letter case. It changes " +
			"nothing. Needs the atlas_migrate role (--dsn or DATABASE_URL).",
		Args: cobra.NoArgs,
		PreRunE: func(_ *cobra.Command, _ []string) error {
			if dsn == "" {
				dsn = os.Getenv("DATABASE_URL")
			}
			if dsn == "" {
				return fmt.Errorf("--dsn or DATABASE_URL is required (use atlas_migrate role to see every tenant)")
			}
			return nil
		},
		RunE: func(cmd *cobra.Command, _ []string) error {
			ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
			defer cancel()
			pool, err := pgxpool.New(ctx, dsn)
			if err != nil {
				return fmt.Errorf("pgxpool: %w", err)
			}
			defer pool.Close()
			accounts, err := users.DuplicateEmails(ctx, pool)
			if err != nil {
				return err
			}
			if len(accounts) == 0 {
				_, _ = fmt.Fprintln(cmd.OutOrStdout(), "no duplicate email addresses")
				return nil
			}
			w := tabwriter.NewWriter(cmd.OutOrStdout(), 0, 4, 2, ' ', 0)
			_, _ = fmt.Fprintln(w, "TENANT\tUSER ID\tEMAIL\tSTATUS\tSIGN-IN")
			for _, a := range accounts {
				_, _ = fmt.Fprintf(w, "%s\t%s\t%s\t%s\t%s\n", a.TenantID, a.UserID, a.Email, a.Status, a.SignIn)
			}
			return w.Flush()
		},
	}
	cmd.Flags().StringVar(&dsn, "dsn", "", "Postgres DSN (env: DATABASE_URL)")
	return cmd
}
