package main

// #3248 review: the saved sign-in stays on its issuer's origin across
// redirects, and says whose it is. Not t.Parallel, as saved_signin_test.go.

import (
	"context"
	"encoding/base64"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// redirecting answers every request with a redirect to the same path on to.
func redirecting(t *testing.T, to string) *httptest.Server {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.Copy(io.Discard, r.Body)
		http.Redirect(w, r, to+r.URL.Path, http.StatusTemporaryRedirect)
	}))
	t.Cleanup(srv.Close)
	return srv
}

// everyHTTPClient is one command per way the CLI builds an HTTP client.
func everyHTTPClient(t *testing.T, url string) map[string][]string {
	t.Helper()
	file := filepath.Join(t.TempDir(), "in.csv")
	if err := os.WriteFile(file, []byte("id,title\nC-1,One\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	batch := filepath.Join(t.TempDir(), "in.jsonl")
	if err := os.WriteFile(batch, []byte(`{"k":"v"}`+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	return map[string][]string{
		"features":        {"features", "list", "--http-endpoint", url},
		"taxonomy":        {"taxonomy", "themes", "list", "--endpoint", url},
		"controls import": {"controls", "import", file, "--framework", "soc2", "--endpoint", url},
		"evidence import": {"evidence", "import", batch, "--historical", "--source", "s", "--endpoint", url},
		"risks import":    {"risks", "import", file, "--endpoint", url},
	}
}

func TestSavedSignInRefusesCrossOriginRedirect(t *testing.T) {
	for name := range everyHTTPClient(t, "") {
		t.Run(name, func(t *testing.T) {
			cleanSignIn(t)
			other, got := bearerServer(t)
			issuer := redirecting(t, other.URL)
			saveSignIn(t, issuer.URL, time.Now().Add(time.Hour))

			_, err := runCLI(everyHTTPClient(t, issuer.URL)[name]...)
			if err == nil || !strings.Contains(err.Error(), "saved sign-in") || !strings.Contains(err.Error(), other.URL) {
				t.Fatalf("err = %v, want the saved sign-in redirect refusal naming the target", err)
			}
			// The server chose that address: no sign-in there is suggested.
			if strings.Contains(err.Error(), "login --issuer") {
				t.Fatalf("err = %v, want no sign-in hint", err)
			}
			if g := got(); len(g) != 0 {
				t.Fatalf("the redirect target saw %q; want no request", g)
			}

			// An explicit token keeps the old redirect behaviour.
			common.token = ""
			_, _ = runCLI(append(everyHTTPClient(t, issuer.URL)[name], "--token", "from-flag")...)
			if g := got(); len(g) != 1 || g[0] != "Bearer from-flag" {
				t.Fatalf("with --token the target saw %q", g)
			}
		})
	}
}

func TestSavedSignInFollowsSameOriginRedirect(t *testing.T) {
	cleanSignIn(t)
	var bearer string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/moved" {
			http.Redirect(w, r, "/moved", http.StatusTemporaryRedirect)
			return
		}
		bearer = r.Header.Get("Authorization")
		_, _ = io.WriteString(w, `{}`)
	}))
	t.Cleanup(srv.Close)
	saveSignIn(t, srv.URL, time.Now().Add(time.Hour))

	if _, err := runCLI("features", "list", "--http-endpoint", srv.URL); err != nil {
		t.Fatal(err)
	}
	if bearer != "Bearer "+savedToken {
		t.Fatalf("bearer = %q", bearer)
	}
}

func testJWT(claims string) string {
	enc := base64.RawURLEncoding.EncodeToString
	return enc([]byte(`{"alg":"ES256"}`)) + "." + enc([]byte(claims)) + ".sig"
}

const testClaims = `{"sub":"user:u-1","atlas:current_tenant_id":"t-1"}`

// splitCLI runs the root command with stdout and stderr kept apart.
func splitCLI(t *testing.T, args ...string) (stdout, stderr string) {
	t.Helper()
	root := newRootCmd()
	var out, errOut strings.Builder
	root.SetOut(&out)
	root.SetErr(&errOut)
	root.SetArgs(args)
	if err := root.Execute(); err != nil {
		t.Fatalf("%v: %v", args, err)
	}
	return out.String(), errOut.String()
}

func TestSavedSignInSaysWhoOnStderr(t *testing.T) {
	cleanSignIn(t)
	srv, _ := bearerServer(t)
	token := testJWT(testClaims)
	if err := persistLoginCredentials(loginCredentials{
		AccessToken: token, ExpiresAt: time.Now().Add(time.Hour).Format(time.RFC3339), Issuer: srv.URL,
	}); err != nil {
		t.Fatal(err)
	}

	stdout, stderr := splitCLI(t, "features", "list", "--http-endpoint", srv.URL)
	want := `using the saved sign-in: user "user:u-1", tenant "t-1", issuer ` + srv.URL + "\n"
	if stderr != want {
		t.Fatalf("stderr = %q, want %q", stderr, want)
	}
	if stdout != "{}\n" {
		t.Fatalf("stdout = %q, want only the response", stdout)
	}

	common.token = ""
	if _, stderr := splitCLI(t, "features", "list", "--http-endpoint", srv.URL, "--token", "from-flag"); stderr != "" {
		t.Fatalf("with --token, stderr = %q", stderr)
	}
}

func TestLoginSaysWhoOnStderr(t *testing.T) {
	cleanSignIn(t)
	token := testJWT(testClaims)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/oauth/device_authorization" {
			_, _ = io.WriteString(w, `{"device_code":"d","user_code":"U","verification_uri":"x","expires_in":30,"interval":1}`)
			return
		}
		_, _ = io.WriteString(w, `{"access_token":"`+token+`","expires_in":3600}`)
	}))
	t.Cleanup(srv.Close)

	var stderr strings.Builder
	prev := noticeOut
	noticeOut = &stderr
	t.Cleanup(func() { noticeOut = prev })
	var stdout strings.Builder
	if err := runDeviceCodeLogin(context.Background(), &stdout, srv.URL, "c"); err != nil {
		t.Fatal(err)
	}
	want := `signed in: user "user:u-1", tenant "t-1", issuer ` + srv.URL + "\n"
	if stderr.String() != want {
		t.Fatalf("stderr = %q, want %q", stderr.String(), want)
	}
	if strings.Contains(stdout.String(), "u-1") || strings.Contains(stdout.String(), token) {
		t.Fatalf("stdout = %q", stdout.String())
	}
}

func TestSignInIdentityOfAnOpaqueToken(t *testing.T) {
	for _, token := range []string{"", "opaque", "a.!!.c", testJWT(`[1]`), testJWT(`{}`)} {
		if got := signInIdentity(token, "https://a"); got != `user "unknown", tenant "unknown", issuer https://a:443` {
			t.Errorf("signInIdentity(%q) = %q", token, got)
		}
	}
}

func TestSavedSignInInvalidFields(t *testing.T) {
	for want, saved := range map[string]loginCredentials{
		"no valid expiry": {AccessToken: savedToken, ExpiresAt: "soon", Issuer: "https://a.example.test"},
		"no valid issuer": {AccessToken: savedToken, ExpiresAt: time.Now().Add(time.Hour).Format(time.RFC3339), Issuer: "a.example.test"},
	} {
		cleanSignIn(t)
		if err := persistLoginCredentials(saved); err != nil {
			t.Fatal(err)
		}
		_, err := savedSignInToken("https://a.example.test")
		if err == nil || !strings.Contains(err.Error(), want) || strings.Contains(err.Error(), "eyJ") {
			t.Errorf("err = %v, want %q and no token", err, want)
		}
	}
}
