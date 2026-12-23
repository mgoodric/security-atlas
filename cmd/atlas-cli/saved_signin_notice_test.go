package main

// #3291: no password from the issuer URL is printed, a saved sign-in that is
// not a JWT never goes over gRPC, and the "using the saved sign-in" line means
// a request was sent. Not t.Parallel, as saved_signin_test.go.

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

const secret = "s3cretpw"

// withPassword adds userinfo carrying secret to an http URL.
func withPassword(url string) string {
	return strings.Replace(url, "://", "://admin:"+secret+"@", 1)
}

func noSecret(t *testing.T, s string) {
	t.Helper()
	if strings.Contains(s, secret) {
		t.Fatalf("output carries the issuer password: %s", s)
	}
}

func TestIssuerPasswordIsNeverPrinted(t *testing.T) {
	const issuer = "https://admin:" + secret + "@atlas.example.test"
	for name, saved := range map[string]loginCredentials{
		"mismatch": {AccessToken: savedToken, ExpiresAt: time.Now().Add(time.Hour).Format(time.RFC3339), Issuer: issuer},
		"expired":  {AccessToken: savedToken, ExpiresAt: time.Now().Add(-time.Hour).Format(time.RFC3339), Issuer: issuer},
		"expiry":   {AccessToken: savedToken, ExpiresAt: "soon", Issuer: issuer},
	} {
		t.Run(name, func(t *testing.T) {
			cleanSignIn(t)
			if err := persistLoginCredentials(saved); err != nil {
				t.Fatal(err)
			}
			_, err := savedSignInToken("http://localhost:8080")
			if err == nil || !strings.Contains(err.Error(), "atlas.example.test") {
				t.Fatalf("err = %v, want it to name the issuer's host", err)
			}
			noSecret(t, err.Error())
		})
	}

	t.Run("in use", func(t *testing.T) {
		cleanSignIn(t)
		srv, _ := bearerServer(t)
		saveSignIn(t, withPassword(srv.URL), time.Now().Add(time.Hour))
		_, stderr := splitCLI(t, "features", "list", "--http-endpoint", srv.URL)
		if !strings.HasSuffix(stderr, "issuer "+srv.URL+"\n") {
			t.Fatalf("stderr = %q", stderr)
		}
		noSecret(t, stderr)
	})

	t.Run("unparsed endpoint", func(t *testing.T) {
		cleanSignIn(t)
		saveSignIn(t, "https://atlas.example.test", time.Now().Add(time.Hour))
		_, err := savedSignInToken("admin:" + secret + "@localhost:50051")
		if err == nil || !strings.Contains(err.Error(), "that endpoint") {
			t.Fatalf("err = %v", err)
		}
		noSecret(t, err.Error())
	})
}

// userinfo that names the issuer's host does not pass the pin.
func TestSavedSignInIgnoresUserinfoInTheTarget(t *testing.T) {
	cleanSignIn(t)
	saveSignIn(t, "https://atlas.example.test", time.Now().Add(time.Hour))
	token, err := savedSignInToken("https://atlas.example.test@other.example.test")
	if token != "" || err == nil || !strings.Contains(err.Error(), "not sent to https://other.example.test:443") {
		t.Fatalf("token = %q, err = %v", token, err)
	}
}

func TestLoginNeverPrintsTheIssuerPassword(t *testing.T) {
	t.Run("signed in", func(t *testing.T) {
		cleanSignIn(t)
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Path == "/oauth/device_authorization" {
				_, _ = io.WriteString(w, `{"device_code":"d","user_code":"U","verification_uri":"x","expires_in":30,"interval":1}`)
				return
			}
			_, _ = io.WriteString(w, `{"access_token":"`+testJWT(testClaims)+`","expires_in":3600}`)
		}))
		t.Cleanup(srv.Close)
		var out strings.Builder
		prev := noticeOut
		noticeOut = &out
		t.Cleanup(func() { noticeOut = prev })
		if err := runDeviceCodeLogin(context.Background(), &out, withPassword(srv.URL), "c"); err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(out.String(), "issuer "+srv.URL+"\n") {
			t.Fatalf("output = %q", out.String())
		}
		noSecret(t, out.String())
	})

	for name, issuer := range map[string]string{
		"bad escape": "https://admin:" + secret + "%zz@atlas.example.test",
		"no scheme":  "admin:" + secret + "@atlas.example.test",
		"refused":    "http://admin:" + secret + "@127.0.0.1:1",
	} {
		t.Run(name, func(t *testing.T) {
			cleanSignIn(t)
			out, err := runCLI("login", "--issuer", issuer, "--client-id", "c")
			if err == nil {
				t.Fatal("want an error")
			}
			noSecret(t, out)
		})
	}
}

func TestSavedSignInSilentWhenNothingIsSent(t *testing.T) {
	const line = "using the saved sign-in"

	t.Run("unreadable import file", func(t *testing.T) {
		cleanSignIn(t)
		srv, got := bearerServer(t)
		saveSignIn(t, srv.URL, time.Now().Add(time.Hour))
		out, err := runCLI("risks", "import", filepath.Join(t.TempDir(), "missing.csv"), "--endpoint", srv.URL)
		if err == nil || len(got()) != 0 {
			t.Fatalf("err = %v, requests = %d", err, len(got()))
		}
		if strings.Contains(out, line) {
			t.Fatalf("output = %q", out)
		}
	})

	t.Run("connection refused", func(t *testing.T) {
		cleanSignIn(t)
		srv, _ := bearerServer(t)
		url := srv.URL
		srv.Close()
		saveSignIn(t, url, time.Now().Add(time.Hour))
		out, err := runCLI("features", "list", "--http-endpoint", url)
		if err == nil {
			t.Fatal("want an error")
		}
		if strings.Contains(out, line) {
			t.Fatalf("output = %q", out)
		}
	})

	t.Run("redirect followed once", func(t *testing.T) {
		cleanSignIn(t)
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Path != "/moved" {
				http.Redirect(w, r, "/moved", http.StatusTemporaryRedirect)
				return
			}
			_, _ = io.WriteString(w, `{}`)
		}))
		t.Cleanup(srv.Close)
		saveSignIn(t, srv.URL, time.Now().Add(time.Hour))
		out, err := runCLI("features", "list", "--http-endpoint", srv.URL)
		if err != nil {
			t.Fatal(err)
		}
		if n := strings.Count(out, line); n != 1 {
			t.Fatalf("%d notice lines in %q, want 1", n, out)
		}
	})
}

func TestSavedSignInNotAJWTNeverGoesOverGRPC(t *testing.T) {
	cleanSignIn(t)
	httpSrv, got := bearerServer(t)
	fake := &fakeResetServer{}
	startFakeResetServer(t, fake, "")
	grpcEndpoint := common.endpoint
	if err := persistLoginCredentials(loginCredentials{
		AccessToken: "malformed-saved-token", ExpiresAt: time.Now().Add(time.Hour).Format(time.RFC3339), Issuer: httpSrv.URL,
	}); err != nil {
		t.Fatal(err)
	}
	args := []string{"credentials", "issue", "--reset-bootstrap", "--insecure",
		"--endpoint", grpcEndpoint, "--http-endpoint", httpSrv.URL}

	out, err := runCLI(args...)
	if err == nil || !strings.Contains(err.Error(), "not sent over gRPC") {
		t.Fatalf("err = %v, want the refusal", err)
	}
	if fake.gotReq != nil || len(got()) != 0 {
		t.Fatalf("gRPC saw %q, HTTP saw %q; want nothing sent", fake.gotAuth, got())
	}
	if strings.Contains(out, "using the saved sign-in") || strings.Contains(out, "malformed-saved-token") {
		t.Fatalf("output = %q", out)
	}

	// A key the user passes still goes over gRPC.
	common.token = ""
	if _, err := runCLI(append(args, "--token", "bootstrap-api-key")...); err != nil {
		t.Fatal(err)
	}
	if fake.gotAuth != "Bearer bootstrap-api-key" {
		t.Fatalf("authorization = %q", fake.gotAuth)
	}
}

// A claim is shown escaped, so it cannot write to the terminal. The control
// characters are JSON escapes: raw ones would make the claims unreadable.
func TestSignInIdentityEscapesControlCharactersInAClaim(t *testing.T) {
	token := testJWT(`{"sub":"a\u001b[2J\nb","atlas:current_tenant_id":"t\r\u0007"}`)
	got := signInIdentity(token, "https://a")
	want := `user "a\x1b[2J\nb", tenant "t\r\a", issuer https://a:443`
	if got != want {
		t.Fatalf("signInIdentity = %q, want %q", got, want)
	}
}
