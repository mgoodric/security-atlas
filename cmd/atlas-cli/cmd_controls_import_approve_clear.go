package main

import "github.com/spf13/cobra"

// newControlsImportApproveClearCmd registers `controls import approve-clear`,
// which moved to the web app (#3329).
func newControlsImportApproveClearCmd() *cobra.Command {
	return webAppOnlyAt("approve-clear", "Approving clear rows", controlImportPage)
}
