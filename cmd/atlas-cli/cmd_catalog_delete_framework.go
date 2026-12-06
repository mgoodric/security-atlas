package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/spf13/cobra"

	"github.com/mgoodric/security-atlas/internal/frameworkversion"
)

// newCatalogDeleteFrameworkCmd wires `atlas-cli catalog delete-framework
// <slug>` (#3147): the supported way to remove one stray global framework,
// such as the parallel framework an import commits under the wrong slug
// (#3132). It is a dry run unless --confirm-rows restates the total the dry
// run printed, the same shape as `oauth unbound-rows --purge` (ADR 0032).
func newCatalogDeleteFrameworkCmd() *cobra.Command {
	var dsn string
	var confirmRows int64
	var deleteTenantData bool
	cmd := &cobra.Command{
		Use:   "delete-framework <slug>",
		Short: "remove one global framework and everything that cascades from it (dry run unless --confirm-rows)",
		Long: "Remove one global framework. What goes with it is computed from the database's foreign " +
			"keys at run time: its versions, requirements and crosswalk edges, the edges' review " +
			"history, and any tenant row that cascades from them (scopes, posture targets, CSF " +
			"ratings and profiles, remap proposals, ...). Without --confirm-rows it prints every " +
			"table and row count that would go and changes nothing. A delete needs --confirm-rows " +
			"set to the total the dry run printed. Tenant rows need --delete-tenant-data as well. " +
			"It refuses the SCF itself, any framework that owns SCF anchors, and any framework " +
			"with tenant rows in an append-only ledger or a table a delete trigger guards (an audit " +
			"period, a remap decision). The rows are locked, so a concurrent writer cannot add a " +
			"referencer mid-delete. A committed delete is recorded in tenant_data_purges. Needs the " +
			"atlas_migrate role (--dsn or DATABASE_URL).",
		Args: cobra.ExactArgs(1),
		PreRunE: func(cmd *cobra.Command, _ []string) error {
			if cmd.Flags().Changed("confirm-rows") && confirmRows <= 0 {
				return errors.New("--confirm-rows must be a positive row count")
			}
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

			plan, err := frameworkversion.DeleteFramework(ctx, pool, args[0], frameworkversion.DeleteOptions{
				Execute:          cmd.Flags().Changed("confirm-rows"),
				ConfirmRows:      confirmRows,
				DeleteTenantData: deleteTenantData,
				OSUser:           currentOSUser(),
			})
			// Show the plan even when a refusal follows: it is what the
			// operator needs to act on.
			printDeleteFrameworkPlan(cmd.OutOrStdout(), plan)
			return err
		},
	}
	cmd.Flags().StringVar(&dsn, "dsn", "", "Postgres DSN (env: DATABASE_URL)")
	cmd.Flags().Int64Var(&confirmRows, "confirm-rows", 0, "the total row count the dry run printed; the delete refuses any other number")
	cmd.Flags().BoolVar(&deleteTenantData, "delete-tenant-data", false, "also remove the tenant rows that cascade from the framework")
	return cmd
}

func printDeleteFrameworkPlan(w io.Writer, p frameworkversion.DeletePlan) {
	if len(p.Plan.Tables) == 0 {
		return
	}
	verb := "would delete"
	if p.Deleted {
		verb = "deleted"
	}
	_, _ = fmt.Fprintf(w, "%s framework=%s total_rows=%d\n", verb, p.Slug, p.Plan.Total())
	if p.ActiveOverlayEdges > 0 {
		_, _ = fmt.Fprintf(w, "  BLOCKED: %d active tenant overlay edge(s) on this framework's requirements; retire them first\n", p.ActiveOverlayEdges)
	}
	for _, t := range p.Plan.Tables {
		line := fmt.Sprintf("  %s rows=%d", t.Table, t.Rows)
		if t.TenantRows > 0 {
			line += fmt.Sprintf(" tenant_rows=%d", t.TenantRows)
		}
		if t.Retained != "" && t.TenantRows > 0 {
			line += " retained=" + t.Retained
		}
		_, _ = fmt.Fprintln(w, line)
	}
	for _, n := range p.Plan.Nulled {
		_, _ = fmt.Fprintf(w, "  %s: %d row(s) outside the framework lose this reference (set to NULL)\n", n.Table, n.Rows)
	}
	if p.Deleted {
		_, _ = fmt.Fprintf(w, "recorded in tenant_data_purges id=%s\n", p.AuditID)
		return
	}
	_, _ = fmt.Fprintf(w, "dry run: nothing changed; to delete, pass --confirm-rows %d\n", p.Plan.Total())
}
