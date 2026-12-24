package main

import (
	"io"
	"strings"
	"testing"
)

func TestOAuthRoleCommandsRefuseBeforeConnecting(t *testing.T) {
	t.Setenv("DATABASE_URL", "")
	for _, verb := range []string{"grant-role", "revoke-role"} {
		for args, want := range map[string]string{
			"example-client owner": "unknown role",
			"example-client admin": "DATABASE_URL",
		} {
			cmd := newOAuthCmd()
			cmd.SetOut(io.Discard)
			cmd.SetErr(io.Discard)
			cmd.SetArgs(append([]string{verb}, strings.Fields(args)...))
			if err := cmd.Execute(); err == nil || !strings.Contains(err.Error(), want) {
				t.Errorf("%s %s: err = %v, want %q", verb, args, err, want)
			}
		}
	}
}
