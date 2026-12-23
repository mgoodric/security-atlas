package main

// #3248: commands use the sign-in `login` saves when no token is given.
// These tests are not t.Parallel: they set HOME, the environment and the
// package-level flags.

import (
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"
)

// TestMain points HOME at an empty directory, so no test in this package
// reads the developer's own saved sign-in.
func TestMain(m *testing.M) {
	home, err := os.MkdirTemp("", "atlas-cli-home-")
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
	real := os.Getenv("HOME")
	// The go tool's caches default under HOME; keep them where they were.
	if os.Getenv("GOPATH") == "" && real != "" {
		_ = os.Setenv("GOPATH", filepath.Join(real, "go"))
	}
	_ = os.Setenv("HOME", home)
	_ = os.Setenv("USERPROFILE", home)
	code := m.Run()
	_ = os.RemoveAll(home)
	os.Exit(code)
}

const savedToken = "eyJsaved.sign-in.jwt"

// bearerServer records the Authorization header of every request.
func bearerServer(t *testing.T) (*httptest.Server, func() []string) {
	t.Helper()
	var mu sync.Mutex
	var got []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		got = append(got, r.Header.Get("Authorization"))
		mu.Unlock()
		_, _ = io.WriteString(w, `{}`)
	}))
	t.Cleanup(srv.Close)
	return srv, func() []string {
		mu.Lock()
		defer mu.Unlock()
		return append([]string(nil), got...)
	}
}

// cleanSignIn gives the test its own HOME and no token from anywhere else.
func cleanSignIn(t *testing.T) string {
	t.Helper()
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	for _, name := range []string{"SECURITY_ATLAS_TOKEN", "SECURITY_ATLAS_ENDPOINT", "ATLAS_ADMIN_TOKEN", "ATLAS_HTTP_ENDPOINT"} {
		t.Setenv(name, "")
	}
	prev := common
	common.endpoint, common.token, common.insecure, common.allowInsecureHTTP = "", "", false, false
	t.Cleanup(func() { common = prev })
	return filepath.Join(home, loginCredentialsDir, loginCredentialsFile)
}

func saveSignIn(t *testing.T, issuer string, expires time.Time) {
	t.Helper()
	if err := persistLoginCredentials(loginCredentials{
		AccessToken: savedToken,
		ExpiresAt:   expires.Format(time.RFC3339),
		Issuer:      issuer,
	}); err != nil {
		t.Fatalf("persistLoginCredentials: %v", err)
	}
}

// runCLI runs the root command and returns everything it printed and its
// error, which is what main prints.
func runCLI(args ...string) (string, error) {
	root := newRootCmd()
	var out strings.Builder
	root.SetOut(&out)
	root.SetErr(&out)
	root.SetArgs(args)
	err := root.Execute()
	if err != nil {
		out.WriteString(err.Error())
	}
	return out.String(), err
}

// httpCommands covers both bearer paths: --endpoint and --http-endpoint.
func httpCommands(url string) map[string][]string {
	return map[string][]string{
		"endpoint":      {"taxonomy", "themes", "list", "--endpoint", url},
		"http-endpoint": {"features", "list", "--http-endpoint", url},
	}
}

func TestSavedSignInPrecedence(t *testing.T) {
	for name := range httpCommands("") {
		t.Run(name, func(t *testing.T) {
			cleanSignIn(t)
			srv, got := bearerServer(t)
			saveSignIn(t, srv.URL, time.Now().Add(time.Hour))
			args := httpCommands(srv.URL)[name]

			run := func(extra ...string) {
				common.token = ""
				out, err := runCLI(append(append([]string{}, args...), extra...)...)
				if err != nil {
					t.Fatalf("%v: %v", args, err)
				}
				if strings.Contains(out, savedToken) {
					t.Fatalf("output carries the token: %s", out)
				}
			}
			run()
			t.Setenv("SECURITY_ATLAS_TOKEN", "from-env")
			run()
			run("--token", "from-flag")

			want := []string{"Bearer " + savedToken, "Bearer from-env", "Bearer from-flag"}
			if g := got(); strings.Join(g, "|") != strings.Join(want, "|") {
				t.Fatalf("bearers = %q, want %q", g, want)
			}
		})
	}
}

func TestSavedSignInRefused(t *testing.T) {
	cases := map[string]struct {
		arrange func(t *testing.T, path, serverURL string)
		want    string
	}{
		"expired": {func(t *testing.T, _, url string) {
			saveSignIn(t, url, time.Now().Add(-time.Minute))
		}, "sign in again"},
		"other server": {func(t *testing.T, _, _ string) {
			saveSignIn(t, "https://atlas.example.test", time.Now().Add(time.Hour))
		}, "is not sent to"},
		"not json": {func(t *testing.T, path, url string) {
			saveSignIn(t, url, time.Now().Add(time.Hour))
			if err := os.WriteFile(path, []byte(savedToken), 0o600); err != nil {
				t.Fatal(err)
			}
		}, "sign in again"},
		"open to others": {func(t *testing.T, path, url string) {
			if runtime.GOOS == "windows" {
				t.Skip("no mode bits")
			}
			saveSignIn(t, url, time.Now().Add(time.Hour))
			if err := os.Chmod(path, 0o644); err != nil {
				t.Fatal(err)
			}
		}, "chmod 600"},
		"nothing saved": {func(*testing.T, string, string) {}, "token"},
	}
	for name, tc := range cases {
		for kind := range httpCommands("") {
			t.Run(name+"/"+kind, func(t *testing.T) {
				path := cleanSignIn(t)
				srv, got := bearerServer(t)
				tc.arrange(t, path, srv.URL)

				out, err := runCLI(httpCommands(srv.URL)[kind]...)
				if err == nil || !strings.Contains(err.Error(), tc.want) {
					t.Fatalf("err = %v, want it to contain %q", err, tc.want)
				}
				if strings.Contains(out, "eyJ") {
					t.Fatalf("output carries the token: %s", out)
				}
				if g := got(); len(g) != 0 {
					t.Fatalf("server saw %q; a refused sign-in must send nothing", g)
				}
				// An explicit token does not depend on the saved file.
				common.token = ""
				if _, err := runCLI(append(httpCommands(srv.URL)[kind], "--token", "from-flag")...); err != nil {
					t.Fatalf("with --token: %v", err)
				}
			})
		}
	}
}

func TestSavedSignInAdminTokenComesFirst(t *testing.T) {
	cleanSignIn(t)
	srv, got := bearerServer(t)
	saveSignIn(t, srv.URL, time.Now().Add(time.Hour))
	t.Setenv("ATLAS_ADMIN_TOKEN", "from-admin-env")

	if _, err := runCLI("features", "list", "--http-endpoint", srv.URL); err != nil {
		t.Fatal(err)
	}
	if g := got(); len(g) != 1 || g[0] != "Bearer from-admin-env" {
		t.Fatalf("bearers = %q", g)
	}
}

func TestSavedSignInIsNotUsedOverGRPC(t *testing.T) {
	for _, args := range [][]string{
		{"credentials", "list"},
		{"credentials", "issue"},
		{"evidence", "push", "--kind", "k.v1", "--control", "c", "--scope", "env=prod",
			"--observed-at", "2026-01-01T00:00:00Z", "--result", "pass", "--payload", "{}",
			"--idempotency-key", "i", "--actor-id", "a"},
	} {
		cleanSignIn(t)
		saveSignIn(t, "http://localhost:8080", time.Now().Add(time.Hour))
		_, err := runCLI(append(args, "--endpoint", "localhost:50051")...)
		if err == nil || !strings.Contains(err.Error(), "needs an API key") {
			t.Fatalf("%v: err = %v, want the API-key refusal", args, err)
		}
		if common.token != "" {
			t.Fatalf("%v: a gRPC command took a token from the saved sign-in", args)
		}
	}
}

// The hint points at the saved issuer first, and offers `login` against the
// target only when the target is an http(s) URL.
func TestSavedSignInMismatchHint(t *testing.T) {
	const issuer = "https://atlas.example.test"
	for target, offersLogin := range map[string]bool{
		"http://localhost:8080": true,
		"localhost:50051":       false,
	} {
		cleanSignIn(t)
		saveSignIn(t, issuer, time.Now().Add(time.Hour))
		_, err := savedSignInToken(target)
		if err == nil || !strings.Contains(err.Error(), "at "+issuer+":443") {
			t.Fatalf("%s: err = %v, want it to point at the saved issuer", target, err)
		}
		if got := strings.Contains(err.Error(), "login --issuer"); got != offersLogin {
			t.Fatalf("%s: offers login = %v, want %v: %v", target, got, offersLogin, err)
		}
	}
}

func TestSavedSignInResetBootstrap(t *testing.T) {
	cleanSignIn(t)
	srv, got := bearerServer(t)
	saveSignIn(t, srv.URL, time.Now().Add(time.Hour))

	if _, err := runCLI("credentials", "issue", "--reset-bootstrap",
		"--endpoint", "localhost:50051", "--http-endpoint", srv.URL); err != nil {
		t.Fatal(err)
	}
	if g := got(); len(g) != 1 || g[0] != "Bearer "+savedToken {
		t.Fatalf("bearers = %q", g)
	}
}

func TestLoginTightensAnExistingCredentialsFile(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("no mode bits")
	}
	path := cleanSignIn(t)
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte("{}"), 0o644); err != nil {
		t.Fatal(err)
	}
	saveSignIn(t, "https://atlas.example.test", time.Now().Add(time.Hour))

	info, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	if perm := info.Mode().Perm(); perm != 0o600 {
		t.Fatalf("mode = %04o, want 0600", perm)
	}
	entries, err := os.ReadDir(filepath.Dir(path))
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 1 {
		t.Fatalf("%d entries left in the credentials directory, want 1", len(entries))
	}
}

func TestURLOrigin(t *testing.T) {
	same := [][2]string{
		{"https://Atlas.example.test", "https://atlas.example.test:443/v1"},
		{"HTTP://localhost/", "http://localhost:80"},
		{"http://[::1]:8080", "http://[::1]:8080/x"},
	}
	for _, p := range same {
		a, aok := urlOrigin(p[0])
		b, bok := urlOrigin(p[1])
		if !aok || !bok || a != b {
			t.Errorf("urlOrigin(%q) = %q, urlOrigin(%q) = %q; want equal", p[0], a, p[1], b)
		}
	}
	for _, raw := range []string{"", "localhost:8080", "ftp://atlas.example.test", "https://"} {
		if got, ok := urlOrigin(raw); ok {
			t.Errorf("urlOrigin(%q) = %q, want refusal", raw, got)
		}
	}
}
