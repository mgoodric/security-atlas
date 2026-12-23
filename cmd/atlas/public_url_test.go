package main

import (
	"errors"
	"os"
	"os/exec"
	"regexp"
	"strings"
	"testing"
)

func TestResolvePublicURL(t *testing.T) {
	t.Parallel()
	const own = "https://atlas.example.com"
	for _, tc := range []struct {
		name, set, def, want string
		warns, fails         bool
	}{
		{name: "nothing set"},
		{name: "default", def: "http://localhost:3000", want: "http://localhost:3000"},
		{name: "operator wins over a bad default", set: own, def: "http://localhost:127.0.0.1:3000", want: own},
		{name: "bad default is dropped", def: "http://localhost:127.0.0.1:3000", warns: true},
		{name: "bad operator value", set: "atlas.example.com", def: "http://localhost:3000", fails: true},
	} {
		got, warning, err := resolvePublicURL(tc.set, tc.def)
		if got != tc.want || (warning != "") != tc.warns || (err != nil) != tc.fails {
			t.Errorf("%s: got (%q, %q, %v)", tc.name, got, warning, err)
		}
		// The warning must say what breaks, not only what to set.
		if tc.warns && !strings.Contains(warning, "ATLAS_ISSUER_URL") {
			t.Errorf("%s: warning does not name the effect: %q", tc.name, warning)
		}
	}
}

// Both compose files must hand the port-built value over as the default, not
// as the operator's own setting: atlas cannot tell them apart otherwise, and
// an address in the port variable would stop startup.
func TestComposeDefaultWithAddressInPortStillStarts(t *testing.T) {
	t.Parallel()
	for file, portVar := range map[string]string{
		"../../deploy/docker/docker-compose.yml":      "WEB_PORT",
		"../../deploy/docker/docker-compose.edge.yml": "EDGE_WEB_PORT",
	} {
		raw, err := os.ReadFile(file)
		if err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(string(raw), "ATLAS_PUBLIC_BASE_URL: ${ATLAS_PUBLIC_BASE_URL:-}\n") {
			t.Errorf("%s: ATLAS_PUBLIC_BASE_URL must carry only the operator's value", file)
		}
		m := regexp.MustCompile(`ATLAS_PUBLIC_BASE_URL_DEFAULT: (\S+)\$\{` + portVar + `:-\d+\}\n`).FindStringSubmatch(string(raw))
		if m == nil {
			t.Errorf("%s: no ATLAS_PUBLIC_BASE_URL_DEFAULT built from %s", file, portVar)
			continue
		}
		for _, port := range []string{"127.0.0.1:3000", "0.0.0.0:3000", "[::1]:3000", "127.0.0.1:", "3000-3005"} {
			got, warning, err := resolvePublicURL("", m[1]+port)
			if err != nil || got != "" || warning == "" {
				t.Errorf("%s=%s: got (%q, %q, %v), want a warning and no URL", portVar, port, got, warning, err)
			}
		}
	}
}

// The test binary re-runs itself as atlas, which must exit before it opens
// any connection or port.
func TestStartupExitsOnBadPublicURL(t *testing.T) {
	if os.Getenv("ATLAS_TEST_RUN_MAIN") == "1" {
		main()
		return
	}
	t.Parallel()
	cmd := exec.Command(os.Args[0], "-test.run=^TestStartupExitsOnBadPublicURL$")
	cmd.Env = []string{
		"ATLAS_TEST_RUN_MAIN=1",
		"ATLAS_PUBLIC_BASE_URL=https://user:hunter2@atlas.example.com",
	}
	out, err := cmd.CombinedOutput()
	var exit *exec.ExitError
	if !errors.As(err, &exit) || exit.ExitCode() != 1 {
		t.Fatalf("err = %v, want exit status 1; output:\n%s", err, out)
	}
	if !strings.Contains(string(out), "ATLAS_PUBLIC_BASE_URL must be an absolute") {
		t.Errorf("output does not name the variable:\n%s", out)
	}
	if strings.Contains(string(out), "hunter2") {
		t.Errorf("output prints the password:\n%s", out)
	}
}
