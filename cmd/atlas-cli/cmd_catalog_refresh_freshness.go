package main

import (
	"context"
	"fmt"
	"os"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/spf13/cobra"

	"github.com/mgoodric/security-atlas/internal/freshness"
	"github.com/mgoodric/security-atlas/internal/tenancy"
)

// newCatalogRefreshFreshnessCmd wires `atlas-cli catalog refresh-freshness`
// (#3360): the docker bootstrap runs it once after its last step that creates
// control versions.
func newCatalogRefreshFreshnessCmd() *cobra.Command {
	var dsn, tenant string
	cmd := &cobra.Command{
		Use:   "refresh-freshness",
		Short: "recompute one tenant's evidence freshness read model now",
		Long: "Recompute the evidence freshness of every active control version of one tenant, " +
			"as the scheduled refresh does. Use it after uploading many control bundles, so the " +
			"new versions are not shown as stale until that refresh.",
		Args: cobra.NoArgs,
		PreRunE: func(_ *cobra.Command, _ []string) error {
			if dsn == "" {
				dsn = os.Getenv("DATABASE_URL")
			}
			if dsn == "" {
				return fmt.Errorf("--dsn or DATABASE_URL is required")
			}
			if _, err := uuid.Parse(tenant); err != nil {
				return fmt.Errorf("--tenant must be a tenant UUID: %w", err)
			}
			return nil
		},
		RunE: func(cmd *cobra.Command, _ []string) error {
			ctx, cancel := context.WithTimeout(cmd.Context(), 5*time.Minute)
			defer cancel()
			pool, err := pgxpool.New(ctx, dsn)
			if err != nil {
				return fmt.Errorf("pgxpool: %w", err)
			}
			defer pool.Close()
			tctx, err := tenancy.WithTenant(ctx, tenant)
			if err != nil {
				return err
			}
			n, err := freshness.NewStore(pool).Refresh(tctx)
			if err != nil {
				return fmt.Errorf("refresh freshness: %w", err)
			}
			_, _ = fmt.Fprintf(cmd.OutOrStdout(), "evidence freshness refreshed for %d control(s)\n", n)
			return nil
		},
	}
	cmd.Flags().StringVar(&dsn, "dsn", "", "Postgres DSN (env: DATABASE_URL)")
	cmd.Flags().StringVar(&tenant, "tenant", "", "tenant UUID (required)")
	return cmd
}
