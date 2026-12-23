package main

import (
	"io"
	"strings"
	"testing"
)

// #3226: the flag and input checks that run before any database write.
func TestUsersResetPasswordRefusesBadInput(t *testing.T) {
	t.Setenv("DATABASE_URL", "")
	cases := map[string]struct {
		args  []string
		stdin string
		want  string
	}{
		"no dsn":   {[]string{"--email=a@example.test"}, "x\n", "DATABASE_URL is required"},
		"no email": {[]string{"--dsn=" + unreachableDSN}, "x\n", "--email is required"},
		"no stdin": {[]string{"--dsn=" + unreachableDSN, "--email=a@example.test"}, "", "read password from stdin"},
		"short password": {
			[]string{"--dsn=" + unreachableDSN, "--email=a@example.test", "--tenant-id=" + soloTenant.ID.String()},
			"short\n", "12 to 128 characters",
		},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			cmd := newUsersResetPasswordCmd()
			cmd.SetArgs(tc.args)
			cmd.SetIn(strings.NewReader(tc.stdin))
			cmd.SetOut(io.Discard)
			cmd.SetErr(io.Discard)
			err := cmd.Execute()
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("error = %v, want %q", err, tc.want)
			}
		})
	}
}
