package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"net/url"

	"github.com/spf13/cobra"

	"github.com/mgoodric/security-atlas/internal/control"
)

// newControlsCarryForwardCmd registers `controls carry-forward <control-id>`
// (#3161): re-point a superseded control's owner, exception, risk, decision,
// action-plan, change, incident and personnel-checklist links to its
// successor. --dry-run prints the per-table counts without writing. The
// credential must belong to a tenant admin.
func newControlsCarryForwardCmd() *cobra.Command {
	var (
		dryRun     bool
		jsonOutput bool
	)
	cmd := &cobra.Command{
		Use:   "carry-forward <control-id>",
		Short: "re-point a superseded control's links to its successor",
		Long: "A superseding upload gives a control a new id and leaves its owner, exceptions, " +
			"risk, decision, action-plan, change, incident and personnel-checklist links on the " +
			"old one. This moves them to the control's current version, in one transaction, and " +
			"records the counts in an audit log. It is safe to run twice: the second run moves " +
			"nothing. Evidence, walkthroughs, checklist items, evaluations, freshness, audit " +
			"populations and policy links stay where they are (evidence is an append-only ledger); " +
			"new evidence lands on the current version automatically (#1910). --dry-run prints what would move and changes nothing. Tenant admin only. " +
			"Refused with 409 when <control-id> is already the current version.",
		Args:    cobra.ExactArgs(1),
		PreRunE: func(_ *cobra.Command, _ []string) error { return resolveCommon() },
		RunE: func(cmd *cobra.Command, args []string) error {
			path := "/v1/controls/" + url.PathEscape(args[0]) + "/carry-forward"
			if dryRun {
				path += "?dry_run=true"
			}
			raw, err := callPlatformAPI("POST", path, nil)
			if err != nil {
				return err
			}
			out := cmd.OutOrStdout()
			if jsonOutput {
				var pretty bytes.Buffer
				if err := json.Indent(&pretty, raw, "", "  "); err != nil {
					return fmt.Errorf("format response: %w", err)
				}
				_, _ = fmt.Fprintln(out, pretty.String())
				return nil
			}
			var res control.CarryForwardResult
			if err := json.Unmarshal(raw, &res); err != nil {
				return fmt.Errorf("decode response: %w", err)
			}
			renderCarryForward(out, res)
			return nil
		},
	}
	cmd.Flags().BoolVar(&dryRun, "dry-run", false, "print the per-table counts it would move; change nothing")
	cmd.Flags().BoolVar(&jsonOutput, "json", false, "print the API response as JSON")
	return cmd
}

func renderCarryForward(out io.Writer, res control.CarryForwardResult) {
	verb := "moved"
	if res.DryRun {
		verb = "would move"
		_, _ = fmt.Fprintln(out, "dry run: nothing was changed")
	}
	_, _ = fmt.Fprintf(out, "%s -> %s\n", res.OldControlID, res.NewControlID)
	var total int64
	for _, t := range res.Tables {
		total += t.Moved
		_, _ = fmt.Fprintf(out, "  %-30s %s %d, left on the old control %d\n", t.Table, verb, t.Moved, t.LeftBehind)
	}
	_, _ = fmt.Fprintf(out, "%s %d row(s)\n", verb, total)
}
