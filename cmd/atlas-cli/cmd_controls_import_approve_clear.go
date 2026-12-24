package main

import "github.com/spf13/cobra"

// newControlsImportApproveClearCmd registers `controls import approve-clear`,
// which moved to the web app (#3329).
func newControlsImportApproveClearCmd() *cobra.Command {
	return webAppOnly("approve-clear", "Approving clear rows",
		"open the import from Import controls on the Controls page (/controls/imports)")
}
