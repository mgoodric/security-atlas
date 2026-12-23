package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"net/url"
	"strings"

	"github.com/spf13/cobra"

	"github.com/mgoodric/security-atlas/internal/controlimport"
)

// newControlsImportApproveClearCmd registers `controls import approve-clear
// <batch>` (#1783): approve several clear rows in one action, each with the
// fit the person states for its top candidate (#3319). The credential must
// belong to a person.
func newControlsImportApproveClearCmd() *cobra.Command {
	var (
		exact      []string
		partial    []string
		jsonOutput bool
	)
	cmd := &cobra.Command{
		Use:   "approve-clear <batch> --exact ROW:SCF_ID ... --partial ROW:SCF_ID=NOTE ...",
		Short: "approve several clear rows at once, saying for each how well its anchor fits",
		Long: "Approve, in one action, rows of an import batch whose top candidate comes from the " +
			"SCF crosswalk and reaches every one of the row's tested-under criteria. Answer each row " +
			"you want approved: --exact ROW:SCF_ID when the anchor covers the control, or " +
			"--partial ROW:SCF_ID=NOTE with what the anchor misses. SCF_ID is the row's top candidate " +
			"as `controls import show` lists it; if it has changed since, the row is skipped. ROW is " +
			"the row's ID or sheet row number. Both flags repeat. There is no flag that answers every " +
			"row: a row you do not answer stays pending. The credential must belong to a person. " +
			"From the release that includes #3329 (3.0.0), approving needs a web sign-in, and this " +
			"command is refused with an API key or CLI token.",
		Args: cobra.ExactArgs(1),
		PreRunE: func(_ *cobra.Command, _ []string) error {
			if len(exact)+len(partial) == 0 {
				return fmt.Errorf("answer at least one row: --exact ROW:SCF_ID or --partial ROW:SCF_ID=NOTE")
			}
			return resolveHTTP()
		},
		RunE: func(cmd *cobra.Command, args []string) error {
			answers, err := parseClearAnswers(exact, partial)
			if err != nil {
				return err
			}
			return approveClearImport(cmd.OutOrStdout(), args[0], answers, jsonOutput)
		},
	}
	cmd.Flags().StringArrayVar(&exact, "exact", nil, "ROW:SCF_ID whose anchor covers the control (repeatable)")
	cmd.Flags().StringArrayVar(&partial, "partial", nil, "ROW:SCF_ID=NOTE whose anchor misses what NOTE says (repeatable)")
	cmd.Flags().BoolVar(&jsonOutput, "json", false, "print the API response as JSON")
	return cmd
}

// parseClearAnswers reads the --exact and --partial values. RowID holds the
// row as given, an ID or a sheet row number.
func parseClearAnswers(exact, partial []string) ([]controlimport.ClearAnswer, error) {
	out := make([]controlimport.ClearAnswer, 0, len(exact)+len(partial))
	for _, v := range exact {
		row, scfID, ok := strings.Cut(v, ":")
		if !ok || row == "" || scfID == "" || strings.Contains(scfID, "=") {
			return nil, fmt.Errorf("--exact %q must be ROW:SCF_ID", v)
		}
		out = append(out, controlimport.ClearAnswer{RowID: row, SCFID: scfID, AnchorFit: "exact"})
	}
	for _, v := range partial {
		row, rest, ok := strings.Cut(v, ":")
		scfID, note, hasNote := strings.Cut(rest, "=")
		if !ok || !hasNote || row == "" || scfID == "" || strings.TrimSpace(note) == "" {
			return nil, fmt.Errorf("--partial %q must be ROW:SCF_ID=NOTE", v)
		}
		out = append(out, controlimport.ClearAnswer{RowID: row, SCFID: scfID, AnchorFit: "partial", AnchorFitNote: note})
	}
	return out, nil
}

func approveClearImport(out io.Writer, batch string, answers []controlimport.ClearAnswer, jsonOutput bool) error {
	rows := make([]string, len(answers))
	for i, a := range answers {
		rows[i] = a.RowID
	}
	ids, err := resolveImportRowIDs(batch, rows)
	if err != nil {
		return err
	}
	for i := range answers {
		answers[i].RowID = ids[i]
	}
	payload, err := json.Marshal(map[string]any{"answers": answers})
	if err != nil {
		return fmt.Errorf("encode request: %w", err)
	}
	raw, err := callPlatformAPI("POST", "/v1/controls/imports/"+url.PathEscape(batch)+"/approve-clear", payload)
	if err != nil {
		return err
	}
	if jsonOutput {
		var pretty bytes.Buffer
		if err := json.Indent(&pretty, raw, "", "  "); err != nil {
			return fmt.Errorf("format response: %w", err)
		}
		_, _ = fmt.Fprintln(out, pretty.String())
		return nil
	}
	var res controlimport.ApproveClearResult
	if err := json.Unmarshal(raw, &res); err != nil {
		return fmt.Errorf("decode response: %w", err)
	}
	_, _ = fmt.Fprintf(out, "approved %d of %d answered rows (%d duplicate, %d skipped)\n",
		res.ApprovedCount, len(answers), len(res.Duplicates), len(res.Skipped))
	for _, d := range res.Approved {
		_, _ = fmt.Fprintf(out, "  row %d  %s  approved  %s -> control %s\n",
			d.RowNumber, printable(d.ExternalID), printable(d.SCFID), printable(d.ControlID))
	}
	for _, d := range res.Duplicates {
		_, _ = fmt.Fprintf(out, "  row %d  %s  duplicate of control %s\n",
			d.RowNumber, printable(d.ExternalID), printable(d.DuplicateOf))
	}
	for _, s := range res.Skipped {
		_, _ = fmt.Fprintf(out, "  row %d  %s  skipped: %s\n", s.RowNumber, printable(s.ExternalID), printable(s.Reason))
	}
	return nil
}
