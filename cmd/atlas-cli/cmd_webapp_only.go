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
	msg := fmt.Sprintf("%s is done in the web app: %s. The platform refuses it from an API key or a command-line login (#3329).", action, where)
	return &cobra.Command{
		Use:                name,
		Short:              action + " (web app only)",
		Long:               msg,
		Args:               cobra.ArbitraryArgs,
		FParseErrWhitelist: cobra.FParseErrWhitelist{UnknownFlags: true},
		RunE:               func(*cobra.Command, []string) error { return fmt.Errorf("%s", msg) },
	}
}
