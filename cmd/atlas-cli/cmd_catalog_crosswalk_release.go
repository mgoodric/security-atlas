package main

import (
	"errors"
	"fmt"

	"github.com/spf13/cobra"

	"github.com/mgoodric/security-atlas/internal/api/soc2import"
)

// newCatalogCrosswalkReleaseCmd wires `atlas-cli catalog crosswalk-release
// <path>`: it loads a crosswalk file through the same loader import-crosswalk
// uses (soc2import.Load: the YAML parser, or the SCF workbook reader for
// .xlsx, plus the loader's validation) and prints only the SCF release the
// file declares. It touches no database.
//
// The docker bootstrap (deploy/docker/bootstrap/crosswalks.sh) asks it
// whether the operator's SOC2_CROSSWALK file pins the bundled SCF sample
// release (#3126). A release is printed only when the file loads cleanly and
// declares one; every other outcome is a non-zero exit with nothing on
// stdout, so a caller that treats "anything but a clean read" as "no" cannot
// be fooled by input the parser reads differently than a line match would.
func newCatalogCrosswalkReleaseCmd() *cobra.Command {
	return &cobra.Command{
		Use:   "crosswalk-release <path>",
		Short: "print the SCF release a crosswalk file declares (reads the file only; no database)",
		Args:  cobra.ExactArgs(1),
		// A failed read prints its error only: stdout stays empty so a
		// caller comparing the output never sees usage text.
		SilenceUsage: true,
		RunE: func(cmd *cobra.Command, args []string) error {
			cw, err := soc2import.Load(args[0])
			if err != nil {
				return err
			}
			if cw.SCFRelease == "" {
				return errors.New("crosswalk: the file declares no scf_release")
			}
			_, err = fmt.Fprintln(cmd.OutOrStdout(), cw.SCFRelease)
			return err
		},
	}
}
