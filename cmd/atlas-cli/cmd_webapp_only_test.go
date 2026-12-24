package main

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

// #3329: each command whose route takes a web sign-in says so, takes the
// arguments and flags a script already passes, and calls nothing.
func TestWebAppOnlyCommands(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
		t.Errorf("called the API: %s %s", r.Method, r.URL.Path)
	}))
	t.Cleanup(srv.Close)

	for line, where := range map[string]string{
		"controls import approve batch-1 2 --candidate 1 --expect-scf-id IAC-01 --fit exact": "/controls/imports/batch-1",
		"controls import approve-clear batch-1 --exact 2:IAC-01":                             "/controls/imports/batch-1",
		"catalog remap approve prop-1 --scf-id IAC-60 --reason same":                         "/controls/remap",
		"catalog remap approve-unchanged --json":                                             "/controls/remap",
		"mappings overlay add soc2 CC1.1 HRS-07.1 --strength 0.8 --scf-release 2025.2":       "/catalog/audited-under",
		"mappings overlay import overlays.csv --partial":                                     "/catalog/frameworks",
		"mappings overlay retire e-1 --reason withdrawn":                                     "/catalog/frameworks",
	} {
		resetControlsAuth(t)
		_, err := runImportCmd(t, append([]string{"--endpoint", srv.URL, "--token", "tok"}, strings.Fields(line)...)...)
		if err == nil || !strings.Contains(err.Error(), "web app") || !strings.Contains(err.Error(), where) {
			t.Errorf("%s: err = %v; want it to name the web app and %s", line, err, where)
		}
	}
}
