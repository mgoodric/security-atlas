package main

import (
	"fmt"

	"github.com/spf13/cobra"
)

// webAppOnly stands in for a command whose API route takes a web-app sign-in
// (#3329), which no command-line credential is. It stays registered so a
// script that still runs it is told where to go. It accepts any arguments and
// flags, so an old invocation reaches this message, and it calls nothing.
func webAppOnly(name, action, where string) *cobra.Command {
	return webAppOnlyAt(name, action, func([]string) string { return where })
}

// webAppOnlyAt is webAppOnly for a page that depends on the command's arguments.
func webAppOnlyAt(name, action string, where func(args []string) string) *cobra.Command {
	message := func(args []string) string {
		return fmt.Sprintf("%s is done in the web app: %s. The platform refuses it from an API key or a command-line login (#3329).", action, where(args))
	}
	return &cobra.Command{
		Use:                name,
		Short:              action + " (web app only)",
		Long:               message(nil),
		Args:               cobra.ArbitraryArgs,
		FParseErrWhitelist: cobra.FParseErrWhitelist{UnknownFlags: true},
		RunE: func(_ *cobra.Command, args []string) error {
			return fmt.Errorf("%s", message(args))
		},
	}
}

// controlImportPage points at the batch a command named. The Import controls
// page only uploads; it does not list batches.
func controlImportPage(args []string) string {
	batch := "<batch id>"
	if len(args) > 0 {
		batch = printable(args[0])
	}
	return "open /controls/imports/" + batch
}
