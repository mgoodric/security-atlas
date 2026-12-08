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
// (#3132). It is a dry run unless --confirm-digest restates the digest the
// dry run printed, the same shape as `oauth unbound-rows --purge` (ADR 0032).
func newCatalogDeleteFrameworkCmd() *cobra.Command {
	var dsn string
	var confirmDigest string
	var deleteTenantData bool
	cmd := &cobra.Command{
		Use:   "delete-framework <slug>",
		Short: "remove one global framework and everything that cascades from it (dry run unless --confirm-digest)",
		Long: "Remove one global framework. What goes with it is computed from the database's foreign " +
			"keys at run time: its versions, requirements and crosswalk edges, the edges' review " +
			"history, and any tenant row that cascades from them (scopes, posture targets, CSF " +
			"ratings and profiles, remap proposals, ...). Tenant rows outside that set that point " +
			"into it through a SET NULL key (a scope's superseded_by) keep existing and have the " +
			"reference cleared; they are listed and need --delete-tenant-data too. Without " +
			"--confirm-digest it prints every table and row count that would go, and a digest of " +
			"them, and changes nothing. A delete needs --confirm-digest set to that digest: it " +
			"covers each table's count, so a plan whose rows moved between tables since the dry " +
			"run is refused even when the total is unchanged. Tenant rows need --delete-tenant-data " +
			"as well. It refuses the SCF itself, any framework that owns SCF anchors, and any " +
			"framework with tenant rows in an append-only ledger or a table a delete trigger guards " +
			"(an audit period, a remap decision), and names every reason at once. The rows are " +
			"locked, so a concurrent writer cannot add a referencer mid-delete; a lock held longer " +
			"than 5 seconds makes the command stop with a \"busy, retry\" error and change nothing. " +
			"A committed delete is recorded in tenant_data_purges, with the tenant rows per table " +
			"and the tenants they belonged to. Needs the atlas_migrate role (--dsn or DATABASE_URL).",
		Args: cobra.ExactArgs(1),
		PreRunE: func(cmd *cobra.Command, _ []string) error {
			if cmd.Flags().Changed("confirm-digest") && confirmDigest == "" {
				return errors.New("--confirm-digest must be the digest the dry run printed")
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
				Execute:          cmd.Flags().Changed("confirm-digest"),
				ConfirmDigest:    confirmDigest,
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
	cmd.Flags().StringVar(&confirmDigest, "confirm-digest", "", "the digest the dry run printed; the delete refuses any other")
	cmd.Flags().BoolVar(&deleteTenantData, "delete-tenant-data", false, "also remove the tenant rows that cascade from the framework, and clear tenant references into it")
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
	for _, b := range p.Blockers {
		_, _ = fmt.Fprintf(w, "  BLOCKED: %s\n", b)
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
		line := fmt.Sprintf("  %s: %d row(s) outside the framework lose this reference (set to NULL)", n.Table, n.Rows)
		if n.TenantRows > 0 {
			line += fmt.Sprintf(", %d of them tenant rows", n.TenantRows)
		}
		if n.TenantRows > 0 && n.Retained != "" {
			line += " in a table that is never changed: " + n.Retained
		}
		_, _ = fmt.Fprintln(w, line)
	}
	for _, tg := range p.Plan.Triggers {
		_, _ = fmt.Fprintf(w, "  trigger %s on %s fires on %s; what a trigger body writes is not proven unchanged\n", tg.Trigger, tg.Table, tg.Describe())
	}
	if p.Deleted {
		_, _ = fmt.Fprintf(w, "recorded in tenant_data_purges id=%s\n", p.AuditID)
		return
	}
	if len(p.Blockers) > 0 {
		_, _ = fmt.Fprintln(w, "dry run: nothing changed; this framework cannot be deleted until the blockers above are cleared")
		return
	}
	hint := fmt.Sprintf("--confirm-digest %s", p.Digest)
	if p.NeedsConsent {
		hint += " --delete-tenant-data"
	}
	_, _ = fmt.Fprintf(w, "digest %s\ndry run: nothing changed; to delete, pass %s\n", p.Digest, hint)
}
