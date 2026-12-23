package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"net/url"
	"strconv"
	"strings"

	"github.com/spf13/cobra"

	"github.com/mgoodric/security-atlas/internal/controlimport"
)

// newControlsImportApproveCmd registers `controls import approve <batch>
// <row>` (#1782): approve a staged row with one of its candidates
// (--candidate) or any anchor of the batch's SCF release (--scf-id),
// creating a control in the credential's tenant. A row is named by its ID
// or its sheet row number. The credential must belong to a person.
func newControlsImportApproveCmd() *cobra.Command {
	var (
		candidate  int
		scfID      string
		expectID   string
		notMapped  bool
		fit        string
		fitNote    string
		implType   string
		applExpr   string
		jsonOutput bool
	)
	cmd := &cobra.Command{
		Use:   "approve <batch> <row>",
		Short: "approve a staged control, creating a real control in the organisation",
		Long: "Approve one staged control of an import batch. --candidate N picks the row's " +
			"candidate of rank N (see `controls import show`); --scf-id picks any anchor of the " +
			"batch's SCF release; --not-mapped approves it as not mapped yet, with no SCF anchor " +
			"and no framework credit. With --candidate or --scf-id, say how well the anchor fits: " +
			"--fit exact, or --fit partial with --fit-note saying what it misses. With --candidate also " +
			"give --expect-scf-id, the code that candidate showed; a changed candidate is refused. " +
			"From the release that includes #3329 (3.0.0), approving needs a web sign-in, and this " +
			"command is refused with an API key or CLI token. The control is created with the row's title and description, " +
			"the organisation control ID and tested-under criteria as external references, and " +
			"--implementation-type / --applicability-expr when given (otherwise the row's, then " +
			"manual_attested and applicable everywhere). <row> is the row's ID or its sheet row " +
			"number. The credential must belong to a person: a machine credential cannot approve.",
		Args: cobra.ExactArgs(2),
		PreRunE: func(_ *cobra.Command, _ []string) error {
			choices := 0
			for _, chosen := range []bool{candidate > 0, strings.TrimSpace(scfID) != "", notMapped} {
				if chosen {
					choices++
				}
			}
			if choices != 1 {
				return fmt.Errorf("give exactly one of --candidate, --scf-id or --not-mapped")
			}
			if (candidate > 0) != (strings.TrimSpace(expectID) != "") {
				return fmt.Errorf("--candidate and --expect-scf-id go together: give the SCF code the candidate showed")
			}
			if !notMapped && fit == "" {
				return fmt.Errorf("--fit is required: exact, or partial with --fit-note saying what the anchor misses")
			}
			return resolveHTTP()
		},
		RunE: func(cmd *cobra.Command, args []string) error {
			body := map[string]any{}
			switch {
			case notMapped:
				body["not_mapped"] = true
			case candidate > 0:
				body["candidate_rank"] = candidate
				body["expected_scf_id"] = strings.TrimSpace(expectID)
			default:
				body["scf_id"] = strings.TrimSpace(scfID)
			}
			if fit != "" {
				body["anchor_fit"] = fit
			}
			if fitNote != "" {
				body["anchor_fit_note"] = fitNote
			}
			if implType != "" {
				body["implementation_type"] = implType
			}
			if applExpr != "" {
				var expr map[string]any
				if err := json.Unmarshal([]byte(applExpr), &expr); err != nil {
					return fmt.Errorf("--applicability-expr must be a JSON object: %w", err)
				}
				body["applicability_expr"] = expr
			}
			return decideImportRow(cmd.OutOrStdout(), args[0], args[1], "approve", body, jsonOutput)
		},
	}
	cmd.Flags().IntVar(&candidate, "candidate", 0, "approve with the row's candidate of this rank")
	cmd.Flags().StringVar(&expectID, "expect-scf-id", "", "the SCF code the --candidate showed (required with it)")
	cmd.Flags().StringVar(&scfID, "scf-id", "", "approve with this SCF anchor code from the batch's SCF release")
	cmd.Flags().BoolVar(&notMapped, "not-mapped", false, "approve as not mapped yet, with no SCF anchor")
	cmd.Flags().StringVar(&fit, "fit", "", "how well the anchor covers the control: exact or partial (no default)")
	cmd.Flags().StringVar(&fitNote, "fit-note", "", "what the anchor misses, with --fit partial")
	cmd.Flags().StringVar(&implType, "implementation-type", "", "automated, semi_automated, manual_attested or manual_periodic")
	cmd.Flags().StringVar(&applExpr, "applicability-expr", "", "applicability expression as JSON (default: applies everywhere)")
	cmd.Flags().BoolVar(&jsonOutput, "json", false, "print the API response as JSON")
	return cmd
}

// newControlsImportRejectCmd registers `controls import reject <batch> <row>
// --reason <text>` (#1782).
func newControlsImportRejectCmd() *cobra.Command {
	var (
		reason     string
		jsonOutput bool
	)
	cmd := &cobra.Command{
		Use:   "reject <batch> <row>",
		Short: "reject a staged control with a reason",
		Long: "Reject one staged control of an import batch; the reason is kept with the row " +
			"and in the audit log. <row> is the row's ID or its sheet row number. The credential " +
			"must belong to a person.",
		Args: cobra.ExactArgs(2),
		PreRunE: func(_ *cobra.Command, _ []string) error {
			if strings.TrimSpace(reason) == "" {
				return fmt.Errorf("--reason is required")
			}
			return resolveHTTP()
		},
		RunE: func(cmd *cobra.Command, args []string) error {
			return decideImportRow(cmd.OutOrStdout(), args[0], args[1], "reject",
				map[string]any{"reason": reason}, jsonOutput)
		},
	}
	cmd.Flags().StringVar(&reason, "reason", "", "why the control is not imported (required)")
	cmd.Flags().BoolVar(&jsonOutput, "json", false, "print the API response as JSON")
	return cmd
}

func decideImportRow(out io.Writer, batch, row, verb string, body map[string]any, jsonOutput bool) error {
	rowID, err := resolveImportRowID(batch, row)
	if err != nil {
		return err
	}
	payload, err := json.Marshal(body)
	if err != nil {
		return fmt.Errorf("encode request: %w", err)
	}
	path := "/v1/controls/imports/" + url.PathEscape(batch) + "/rows/" + url.PathEscape(rowID) + "/" + verb
	raw, err := callPlatformAPI("POST", path, payload)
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
	var d controlimport.RowDecision
	if err := json.Unmarshal(raw, &d); err != nil {
		return fmt.Errorf("decode response: %w", err)
	}
	renderRowDecision(out, d)
	return nil
}

// resolveImportRowID returns row as given when it is not a number, and
// otherwise looks up the staged row with that sheet row number.
func resolveImportRowID(batch, row string) (string, error) {
	ids, err := resolveImportRowIDs(batch, []string{row})
	if err != nil {
		return "", err
	}
	return ids[0], nil
}

// resolveImportRowIDs resolves several rows, reading the batch's row list
// once, and only when one of them is a sheet row number.
func resolveImportRowIDs(batch string, rows []string) ([]string, error) {
	out := make([]string, len(rows))
	var byNumber map[int]string
	for i, row := range rows {
		n, err := strconv.Atoi(row)
		if err != nil {
			out[i] = row
			continue
		}
		if byNumber == nil {
			raw, err := getControlImport("/v1/controls/imports/" + url.PathEscape(batch) + "/rows")
			if err != nil {
				return nil, err
			}
			var list controlimport.RowList
			if err := json.Unmarshal(raw, &list); err != nil {
				return nil, fmt.Errorf("decode rows: %w", err)
			}
			byNumber = make(map[int]string, len(list.Rows))
			for _, r := range list.Rows {
				byNumber[r.RowNumber] = r.ID
			}
		}
		id, ok := byNumber[n]
		if !ok {
			return nil, fmt.Errorf("import batch %s has no staged row %d", batch, n)
		}
		out[i] = id
	}
	return out, nil
}

func renderRowDecision(out io.Writer, d controlimport.RowDecision) {
	_, _ = fmt.Fprintf(out, "row %d  %s  %s\n", d.RowNumber, printable(d.ExternalID), printable(d.Status))
	switch d.Status {
	case controlimport.RowStatusApproved:
		_, _ = fmt.Fprintf(out, "  control: %s (bundle %s)\n", printable(d.ControlID), printable(d.BundleID))
		if d.NotMapped {
			_, _ = fmt.Fprintln(out, "  anchor:  not mapped yet")
		} else {
			_, _ = fmt.Fprintf(out, "  anchor:  %s in SCF release %s\n", printable(d.SCFID), printable(d.SCFRelease))
		}
		for _, r := range d.ExternalRefs {
			_, _ = fmt.Fprintf(out, "  ref:     %s %s %s\n", printable(r.System), printable(r.Kind), printable(r.ID))
		}
	case controlimport.RowStatusRejected:
		_, _ = fmt.Fprintf(out, "  reason:  %s\n", printable(d.RejectionReason))
	}
	_, _ = fmt.Fprintf(out, "  decided by %s\n", printable(d.DecidedBy))
}
