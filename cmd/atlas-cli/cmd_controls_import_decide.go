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

// newControlsImportApproveCmd registers `controls import approve`, which
// moved to the web app (#3329).
func newControlsImportApproveCmd() *cobra.Command {
	return webAppOnly("approve", "Approving a staged control",
		"open the import from Import controls on the Controls page (/controls/imports)")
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
