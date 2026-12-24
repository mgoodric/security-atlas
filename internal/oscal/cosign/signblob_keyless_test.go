package cosign

import (
	"context"
	"encoding/base64"
	"errors"
	"os"
	"os/exec"
	"strings"
	"testing"
)

// keylessFakeRunner is a fake exec boundary for the keyless path: it writes
// the bundle cosign would write on sign, with NO real Sigstore.
type keylessFakeRunner struct {
	wantStderr []byte
	wantErr    error
	bundle     string

	gotArgs  []string
	gotStdin []byte
	gotEnv   []string
	all      [][]string
	calls    int
}

func (f *keylessFakeRunner) run(_ context.Context, _ string, env []string, stdin []byte, args ...string) ([]byte, []byte, error) {
	if args[0] == "version" { // see version_test.go
		return nil, nil, nil
	}
	f.calls++
	f.gotArgs = args
	f.all = append(f.all, args)
	f.gotStdin = stdin
	f.gotEnv = env
	if f.wantErr != nil {
		return nil, f.wantStderr, f.wantErr
	}
	if args[0] == "sign-blob" {
		if err := os.WriteFile(flagValue(args, "--bundle"), []byte(f.bundle), 0o600); err != nil {
			return nil, nil, err
		}
	}
	return nil, f.wantStderr, nil
}

// keylessBundle is a bundle holding signature, the certificate bytes "CERT"
// and, unless index is empty, one log entry.
func keylessBundle(signature, index string) string {
	entries := ""
	if index != "" {
		entries = `,"tlogEntries":[{"logIndex":"` + index + `"}]`
	}
	return `{"messageSignature":{"signature":"` + signature + `"},` +
		`"verificationMaterial":{"certificate":{"rawBytes":"Q0VSVA=="}` + entries + `}}`
}

const (
	testFulcio = "https://fulcio.atlas.internal"
	testRekor  = "https://rekor.atlas.internal"
)

func TestSignBlobKeyless_HappyPath(t *testing.T) {
	t.Parallel()
	fr := &keylessFakeRunner{
		bundle:     keylessBundle("BASE64KEYLESSSIG==", ""),
		wantStderr: []byte("Using signing certificate...\ntlog entry created with index: 4242\n"),
	}
	c := New(withRunner(fr))
	out, err := c.SignBlobKeyless(context.Background(), KeylessSignParams{
		Blob:          []byte("digest-bytes"),
		IdentityToken: "header.payload.sig",
		FulcioURL:     testFulcio,
		RekorURL:      testRekor,
	})
	if err != nil {
		t.Fatalf("SignBlobKeyless: %v", err)
	}
	if string(out.Signature) != "BASE64KEYLESSSIG==" {
		t.Errorf("signature = %q", out.Signature)
	}
	if want := "-----BEGIN CERTIFICATE-----\nQ0VSVA==\n-----END CERTIFICATE-----"; out.CertificatePEM != want {
		t.Errorf("certificate = %q, want %q", out.CertificatePEM, want)
	}
	if out.RekorLogIndex != 4242 {
		t.Errorf("rekor log index = %d, want 4242", out.RekorLogIndex)
	}
	if len(fr.all) != 2 {
		t.Fatalf("cosign runs = %q, want a signing config then sign-blob", fr.all)
	}
	config := strings.Join(fr.all[0], " ")
	for _, want := range []string{"signing-config create", "--fulcio url=" + testFulcio + ",", "--rekor url=" + testRekor + ",", "--rekor-config ANY"} {
		if !strings.Contains(config, want) {
			t.Errorf("argv %q missing %q", config, want)
		}
	}
	// The blob is on stdin; the token must NOT appear on the argv (it is
	// passed by file).
	joined := strings.Join(fr.gotArgs, " ")
	for _, want := range []string{"sign-blob", "--signing-config " + flagValue(fr.all[0], "--out"), "--identity-token", "--bundle"} {
		if !strings.Contains(joined, want) {
			t.Errorf("argv %q missing %q", joined, want)
		}
	}
	if strings.Contains(joined, "header.payload.sig") {
		t.Error("identity token must be passed by FILE, never on the argv")
	}
	if string(fr.gotStdin) != "digest-bytes" {
		t.Errorf("blob must be on stdin, got %q", fr.gotStdin)
	}
}

// #3355: cosign v3.1.7 prints no index, so it comes from the bundle file.
func TestSignBlobKeyless_RekorIndexFromBundle(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		index string
		want  int64
	}{
		"index":          {"77", 77},
		"index zero":     {"0", 0},
		"no rekor entry": {"", -1},
		"not a number":   {"nope", -1},
	} {
		fr := &keylessFakeRunner{bundle: keylessBundle("SIG", tc.index)}
		out, err := New(withRunner(fr)).SignBlobKeyless(context.Background(), KeylessSignParams{
			Blob: []byte("d"), IdentityToken: "t", FulcioURL: testFulcio, RekorURL: testRekor,
		})
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		if out.RekorLogIndex != tc.want {
			t.Errorf("%s: rekor log index = %d, want %d", name, out.RekorLogIndex, tc.want)
		}
	}
}

func TestSignBlobKeyless_RequiresPrivateEndpoints(t *testing.T) {
	t.Parallel()
	cases := map[string]KeylessSignParams{
		"missing fulcio":  {Blob: []byte("b"), IdentityToken: "t", RekorURL: testRekor},
		"missing rekor":   {Blob: []byte("b"), IdentityToken: "t", FulcioURL: testFulcio},
		"non-http fulcio": {Blob: []byte("b"), IdentityToken: "t", FulcioURL: "fulcio.local", RekorURL: testRekor},
	}
	for name, p := range cases {
		fr := &keylessFakeRunner{}
		c := New(withRunner(fr))
		_, err := c.SignBlobKeyless(context.Background(), p)
		if !errors.Is(err, ErrKeylessConfig) {
			t.Errorf("%s: err = %v, want ErrKeylessConfig", name, err)
		}
		if fr.calls != 0 {
			t.Errorf("%s: must not spawn cosign on a config error", name)
		}
	}
}

func TestSignBlobKeyless_RejectsEmptyBlobAndToken(t *testing.T) {
	t.Parallel()
	fr := &keylessFakeRunner{}
	c := New(withRunner(fr))
	if _, err := c.SignBlobKeyless(context.Background(), KeylessSignParams{
		IdentityToken: "t", FulcioURL: testFulcio, RekorURL: testRekor,
	}); !errors.Is(err, ErrBadConfig) {
		t.Errorf("empty blob: err = %v, want ErrBadConfig", err)
	}
	if _, err := c.SignBlobKeyless(context.Background(), KeylessSignParams{
		Blob: []byte("b"), FulcioURL: testFulcio, RekorURL: testRekor,
	}); !errors.Is(err, ErrKeylessConfig) {
		t.Errorf("empty token: err = %v, want ErrKeylessConfig", err)
	}
	if fr.calls != 0 {
		t.Error("must not spawn cosign on input validation failures")
	}
}

func TestSignBlobKeyless_PropagatesCosignError(t *testing.T) {
	t.Parallel()
	fr := &keylessFakeRunner{wantErr: errors.New("exit 1"), wantStderr: []byte("fulcio: connection refused")}
	c := New(withRunner(fr))
	_, err := c.SignBlobKeyless(context.Background(), KeylessSignParams{
		Blob: []byte("b"), IdentityToken: "t", FulcioURL: testFulcio, RekorURL: testRekor,
	})
	if !errors.Is(err, ErrSignFailed) {
		t.Fatalf("err = %v, want ErrSignFailed", err)
	}
	if !strings.Contains(err.Error(), "connection refused") {
		t.Errorf("error should carry cosign stderr, got %v", err)
	}
}

func TestSignBlobKeyless_BinaryNotFound(t *testing.T) {
	t.Parallel()
	fr := &keylessFakeRunner{wantErr: &exec.Error{Name: "cosign", Err: exec.ErrNotFound}}
	c := New(withRunner(fr))
	_, err := c.SignBlobKeyless(context.Background(), KeylessSignParams{
		Blob: []byte("b"), IdentityToken: "t", FulcioURL: testFulcio, RekorURL: testRekor,
	})
	if !errors.Is(err, ErrCosignNotFound) {
		t.Fatalf("err = %v, want ErrCosignNotFound", err)
	}
}

func TestSignBlobKeyless_EmptyOutputsFail(t *testing.T) {
	t.Parallel()
	for name, bundle := range map[string]string{
		"no signature":   keylessBundle("", ""),
		"no certificate": `{"messageSignature":{"signature":"sig"}}`,
		"not JSON":       "nope",
	} {
		fr := &keylessFakeRunner{bundle: bundle}
		if _, err := New(withRunner(fr)).SignBlobKeyless(context.Background(), KeylessSignParams{
			Blob: []byte("b"), IdentityToken: "t", FulcioURL: testFulcio, RekorURL: testRekor,
		}); !errors.Is(err, ErrSignFailed) {
			t.Errorf("%s: err = %v, want ErrSignFailed", name, err)
		}
	}
}

func TestSignBlobKeyless_MissingRekorIndexIsNotFatal(t *testing.T) {
	t.Parallel()
	fr := &keylessFakeRunner{bundle: keylessBundle("sig", ""), wantStderr: []byte("no index line here")}
	c := New(withRunner(fr))
	out, err := c.SignBlobKeyless(context.Background(), KeylessSignParams{
		Blob: []byte("b"), IdentityToken: "t", FulcioURL: testFulcio, RekorURL: testRekor,
	})
	if err != nil {
		t.Fatalf("SignBlobKeyless should not fail on a missing index: %v", err)
	}
	if out.RekorLogIndex != -1 {
		t.Errorf("rekor index = %d, want -1 (not captured)", out.RekorLogIndex)
	}
}

// Manifests hold the certificate as PEM; bundle create takes its base64.
func TestVerifyBlobKeyless_HappyPath(t *testing.T) {
	t.Parallel()
	const pemCert = "-----BEGIN CERTIFICATE-----\nx\n-----END CERTIFICATE-----"
	asBase64 := base64.StdEncoding.EncodeToString([]byte(pemCert + "\n"))
	for name, stored := range map[string]string{"PEM": pemCert, "PEM with blank lines around": "\n" + pemCert + "\n\n"} {
		var certFile string
		fr := &keylessFakeRunner{}
		capture := runnerFunc(func(ctx context.Context, bin string, env []string, stdin []byte, args ...string) ([]byte, []byte, error) {
			if path := flagValue(args, "--certificate"); path != "" {
				raw, err := os.ReadFile(path) //nolint:gosec // the path under test
				if err != nil {
					t.Fatalf("read certificate: %v", err)
				}
				certFile = string(raw)
			}
			return fr.run(ctx, bin, env, stdin, args...)
		})
		err := New(withRunner(capture)).VerifyBlobKeyless(context.Background(), KeylessVerifyParams{
			Blob:                  []byte("digest-bytes"),
			Signature:             []byte("BASE64SIG=="),
			CertificatePEM:        stored,
			CertificateIdentity:   "https://atlas.example/client:oscal-signer",
			CertificateOIDCIssuer: "https://atlas.example/oauth",
			RekorURL:              testRekor,
		})
		if err != nil {
			t.Fatalf("%s: VerifyBlobKeyless: %v", name, err)
		}
		if certFile != asBase64 {
			t.Errorf("%s: certificate file = %q, want the base64 of the PEM", name, certFile)
		}
		if len(fr.all) != 2 {
			t.Fatalf("%s: cosign runs = %q, want bundle create then verify-blob", name, fr.all)
		}
		create, verify := strings.Join(fr.all[0], " "), strings.Join(fr.all[1], " ")
		for _, want := range []string{"bundle create --artifact", "--signature", "--certificate", "--rekor-url " + testRekor, "--out"} {
			if !strings.Contains(create, want) {
				t.Errorf("%s: argv %q missing %q", name, create, want)
			}
		}
		if strings.Contains(create, "--ignore-tlog") {
			t.Errorf("%s: a keyless signature must keep its log entry: %q", name, create)
		}
		for _, want := range []string{"verify-blob --bundle", "--certificate-identity https://atlas.example/client:oscal-signer", "--certificate-oidc-issuer https://atlas.example/oauth"} {
			if !strings.Contains(verify, want) {
				t.Errorf("%s: argv %q missing %q", name, verify, want)
			}
		}
		if strings.Contains(verify, "--rekor-threshold") {
			t.Errorf("%s: the log entry must be required: %q", name, verify)
		}
	}
}

func TestVerifyBlobKeyless_Validation(t *testing.T) {
	t.Parallel()
	full := KeylessVerifyParams{
		Blob:                  []byte("b"),
		Signature:             []byte("sig"),
		CertificatePEM:        "cert",
		CertificateIdentity:   "id",
		CertificateOIDCIssuer: "iss",
		RekorURL:              testRekor,
	}
	cases := map[string]func(KeylessVerifyParams) KeylessVerifyParams{
		"missing rekor":    func(p KeylessVerifyParams) KeylessVerifyParams { p.RekorURL = ""; return p },
		"empty blob":       func(p KeylessVerifyParams) KeylessVerifyParams { p.Blob = nil; return p },
		"empty signature":  func(p KeylessVerifyParams) KeylessVerifyParams { p.Signature = nil; return p },
		"empty cert":       func(p KeylessVerifyParams) KeylessVerifyParams { p.CertificatePEM = ""; return p },
		"missing identity": func(p KeylessVerifyParams) KeylessVerifyParams { p.CertificateIdentity = ""; return p },
		"missing issuer":   func(p KeylessVerifyParams) KeylessVerifyParams { p.CertificateOIDCIssuer = ""; return p },
	}
	for name, mutate := range cases {
		fr := &keylessFakeRunner{}
		c := New(withRunner(fr))
		if err := c.VerifyBlobKeyless(context.Background(), mutate(full)); err == nil {
			t.Errorf("%s: VerifyBlobKeyless must fail", name)
		}
		if fr.calls != 0 {
			t.Errorf("%s: must not spawn cosign on a validation failure", name)
		}
	}
}

func TestVerifyBlobKeyless_PropagatesFailure(t *testing.T) {
	t.Parallel()
	fr := &keylessFakeRunner{wantErr: errors.New("exit 1"), wantStderr: []byte("certificate identity mismatch")}
	c := New(withRunner(fr))
	err := c.VerifyBlobKeyless(context.Background(), KeylessVerifyParams{
		Blob: []byte("b"), Signature: []byte("sig"), CertificatePEM: "cert",
		CertificateIdentity: "id", CertificateOIDCIssuer: "iss", RekorURL: testRekor,
	})
	if !errors.Is(err, ErrVerifyFailed) {
		t.Fatalf("err = %v, want ErrVerifyFailed", err)
	}
	if !strings.Contains(err.Error(), "identity mismatch") {
		t.Errorf("error should carry cosign stderr, got %v", err)
	}
}

func TestParseRekorLogIndex(t *testing.T) {
	t.Parallel()
	cases := map[string]int64{
		"tlog entry created with index: 0\n":                0,
		"prefix\ntlog entry created with index: 99\nsuffix": 99,
		"tlog entry created with index: 12345 (extra)":      12345,
		"no marker at all":                                  -1,
		"tlog entry created with index: notanumber":         -1,
		"": -1,
	}
	for in, want := range cases {
		if got := parseRekorLogIndex([]byte(in)); got != want {
			t.Errorf("parseRekorLogIndex(%q) = %d, want %d", in, got, want)
		}
	}
}

func TestValidateKeylessEndpoints(t *testing.T) {
	t.Parallel()
	if err := validateKeylessEndpoints("https://f", "https://r"); err != nil {
		t.Errorf("valid https endpoints rejected: %v", err)
	}
	if err := validateKeylessEndpoints("http://f", "http://r"); err != nil {
		t.Errorf("valid http endpoints rejected: %v", err)
	}
	if err := validateKeylessEndpoints("", "https://r"); !errors.Is(err, ErrKeylessConfig) {
		t.Errorf("empty fulcio: err = %v", err)
	}
	if err := validateKeylessEndpoints("ftp://f", "https://r"); !errors.Is(err, ErrKeylessConfig) {
		t.Errorf("non-http fulcio: err = %v", err)
	}
}

func TestWritePrivateTemp(t *testing.T) {
	t.Parallel()
	path, cleanup, err := writePrivateTemp("atlas-test-*.tmp", []byte("secret"))
	if err != nil {
		t.Fatalf("writePrivateTemp: %v", err)
	}
	defer cleanup()
	got, err := os.ReadFile(path) //nolint:gosec // test temp file
	if err != nil {
		t.Fatalf("read temp: %v", err)
	}
	if string(got) != "secret" {
		t.Errorf("contents = %q, want secret", got)
	}
	info, err := os.Stat(path)
	if err != nil {
		t.Fatalf("stat: %v", err)
	}
	if info.Mode().Perm() != 0o600 {
		t.Errorf("perm = %v, want 0600", info.Mode().Perm())
	}
	cleanup()
	if _, err := os.Stat(path); !os.IsNotExist(err) {
		t.Error("cleanup must remove the temp file")
	}
}

func TestWritePrivateTemp_CreateError(t *testing.T) {
	t.Parallel()
	// A pattern containing a path separator forces os.CreateTemp to fail
	// (it rejects patterns with separators), exercising the error branch.
	_, _, err := writePrivateTemp("nonexistent-dir/sub/atlas-*.tmp", []byte("x"))
	if err == nil {
		t.Error("writePrivateTemp must surface a CreateTemp error")
	}
}

func TestWritePrivateTemp_NoContents(t *testing.T) {
	t.Parallel()
	// The nil-contents branch (the sign path creates empty output files).
	path, cleanup, err := writePrivateTemp("atlas-empty-*.tmp", nil)
	if err != nil {
		t.Fatalf("writePrivateTemp(nil): %v", err)
	}
	defer cleanup()
	got, err := os.ReadFile(path) //nolint:gosec // test temp file
	if err != nil {
		t.Fatalf("read: %v", err)
	}
	if len(got) != 0 {
		t.Errorf("expected empty file, got %q", got)
	}
}
