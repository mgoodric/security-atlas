package main

import (
	"context"
	"fmt"
	"io"
	"os"
	"sort"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/spf13/cobra"

	"github.com/mgoodric/security-atlas/internal/api/soc2import"
)

// newCatalogDeleteFrameworkCmd wires `atlas-cli catalog delete-framework
// <slug>` (#3147): the supported way to remove one stray global framework,
// such as the parallel framework an import commits under the wrong slug
// (#3132). It is a dry run unless --yes is passed.
func newCatalogDeleteFrameworkCmd() *cobra.Command {
	var dsn string
	var yes bool
	var deleteTenantData bool
	cmd := &cobra.Command{
		Use:   "delete-framework <slug>",
		Short: "remove one global framework with its versions, requirements and crosswalk edges (dry run unless --yes)",
		Long: "Remove one global framework: its versions, their requirements, and the edges from " +
			"those requirements to SCF anchors. Without --yes it prints what it would remove and " +
			"changes nothing. It refuses the SCF itself, any framework that owns SCF anchors, and any " +
			"framework a tenant audit period, controls-import batch or active overlay edge references. Tenant framework " +
			"scopes, posture targets, CSF ratings and profiles, remap proposals and retired overlay edges refuse it unless " +
			"--delete-tenant-data is passed. Needs the atlas_migrate role (--dsn or DATABASE_URL).",
		Args: cobra.ExactArgs(1),
		PreRunE: func(_ *cobra.Command, _ []string) error {
			if dsn == "" {
				dsn = os.Getenv("DATABASE_URL")
			}
			if dsn == "" {
				return fmt.Errorf("--dsn or DATABASE_URL is required (use atlas_migrate role for write access)")
			}
			return nil
		},
		RunE: func(cmd *cobra.Command, args []string) error {
			ctx, cancel := context.WithTimeout(context.Background(), 5*time.Minute)
			defer cancel()
			pool, err := pgxpool.New(ctx, dsn)
			if err != nil {
				return fmt.Errorf("pgxpool: %w", err)
			}
			defer pool.Close()

			plan, err := soc2import.DeleteFramework(ctx, pool, args[0], soc2import.DeleteFrameworkOptions{
				Execute:          yes,
				DeleteTenantData: deleteTenantData,
			})
			if err != nil {
				return err
			}
			printDeleteFrameworkPlan(cmd.OutOrStdout(), plan)
			return nil
		},
	}
	cmd.Flags().StringVar(&dsn, "dsn", "", "Postgres DSN (env: DATABASE_URL)")
	cmd.Flags().BoolVar(&yes, "yes", false, "perform the delete; without it the command only reports what it would remove")
	cmd.Flags().BoolVar(&deleteTenantData, "delete-tenant-data", false, "also remove tenant framework scopes, posture targets, CSF ratings and profiles, remap proposals and retired overlay edges that reference the framework")
	return cmd
}

func printDeleteFrameworkPlan(w io.Writer, p soc2import.DeleteFrameworkPlan) {
	verb := "would delete"
	if p.Deleted {
		verb = "deleted"
	}
	_, _ = fmt.Fprintf(w, "%s framework=%s versions=%d requirements=%d edges=%d\n",
		verb, p.Slug, p.Versions, p.Requirements, p.Edges)
	if p.LifecycleHistory > 0 {
		_, _ = fmt.Fprintf(w, "lifecycle history rows removed with it=%d\n", p.LifecycleHistory)
	}
	keys := make([]string, 0, len(p.TenantData))
	for k := range p.TenantData {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	for _, k := range keys {
		_, _ = fmt.Fprintf(w, "tenant data %s=%d\n", k, p.TenantData[k])
	}
	if !p.Deleted {
		_, _ = fmt.Fprintln(w, "dry run: nothing changed; pass --yes to delete")
	}
}
