//go:build integration

// Integration tests for the cosign wrapper against the REAL cosign
// binary (slice 413 / ADR-0010 Phase 1, AC-6 Mode A).
//
// These tests exercise the production exec boundary (execRunner) end to
// end: the real argv of SignBlob and VerifyBlob, the empty signing config,
// the env allowlist, and the bundle plumbing — proving the wrapper drives the installed
// cosign correctly.
//
// KMS stand-in (clearly marked per the slice brief): a real cloud KMS is
// not available in CI, so these tests use a LOCALLY-GENERATED throwaway
// cosign key pair (`cosign generate-key-pair`, empty password — no real
// key material, GitGuardian-safe) in place of a cloud-KMS key reference.
// The local-key `--key cosign.key` path drives the same sign-blob /
// verify-blob commands cosign runs for a `awskms://`/`gcpkms://` URI; a shim
// swaps the reference for the key file. The
// dispatch + manifest + Mode logic above the wrapper is fully exercised
// by the no-binary unit tests in sign_cosign_test.go (fake cosign).
//
// If cosign is not installed, every test self-skips with a note (the
// internal/oscal optional-dependency convention).
package cosign

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/x509"
	"encoding/base64"
	"encoding/pem"
	"errors"
	"fmt"
	"math/big"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// requireCosign skips the test when the cosign binary is absent. CI sets
// ATLAS_REQUIRE_COSIGN=1, where an absent binary fails instead, so losing the
// install step cannot quietly turn these tests off (#3371).
func requireCosign(t *testing.T) {
	t.Helper()
	if _, err := exec.LookPath(DefaultBinary); err != nil {
		if os.Getenv("ATLAS_REQUIRE_COSIGN") == "1" {
			t.Fatalf("ATLAS_REQUIRE_COSIGN=1 and cosign is not on PATH: %v", err)
		}
		t.Skipf("cosign binary not found on PATH — skipping real-binary integration test: %v", err)
	}
}

// genLocalKeyPair generates a throwaway, empty-password cosign key pair in
// a temp dir and returns the private + public key paths. Empty password
// is fine — these keys live only for the test and are never committed.
func genLocalKeyPair(t *testing.T) (privPath, pubPath string) {
	t.Helper()
	dir := t.TempDir()
	cmd := exec.Command(DefaultBinary, "generate-key-pair")
	cmd.Dir = dir
	cmd.Env = append(os.Environ(), "COSIGN_PASSWORD=")
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("cosign generate-key-pair failed: %v\n%s", err, out)
	}
	privPath = filepath.Join(dir, "cosign.key")
	pubPath = filepath.Join(dir, "cosign.pub")
	for _, p := range []string{privPath, pubPath} {
		if _, err := os.Stat(p); err != nil {
			t.Fatalf("expected generated key %s: %v", p, err)
		}
	}
	return privPath, pubPath
}

// shimRef stands in for a KMS reference.
const shimRef = "hashivault://atlas-test"

// shimClient is a production Client whose cosign swaps shimRef for a local key
// file: the private key to sign and to export the public half, the public key
// otherwise. seen gets the bundle sign-blob wrote.
func shimClient(t *testing.T, priv, pub string, seen *[]byte) *Client {
	t.Helper()
	real, err := exec.LookPath(DefaultBinary)
	if err != nil {
		t.Fatal(err)
	}
	shim := filepath.Join(t.TempDir(), "cosign")
	body := fmt.Sprintf(`#!/bin/sh
export COSIGN_PASSWORD=
case $1 in sign-blob|public-key) key='%s' ;; *) key='%s' ;; esac
n=$#
while [ "$n" -gt 0 ]; do
  a=$1; shift; n=$((n - 1))
  [ "$a" = %s ] && a=$key
  set -- "$@" "$a"
done
exec '%s' "$@"
`, priv, pub, shimRef, real)
	if err := os.WriteFile(shim, []byte(body), 0o700); err != nil { //nolint:gosec // test shim
		t.Fatalf("write shim: %v", err)
	}
	record := runnerFunc(func(ctx context.Context, bin string, env []string, stdin []byte, args ...string) ([]byte, []byte, error) {
		stdout, stderr, err := execRunner{}.run(ctx, bin, env, stdin, args...)
		if args[0] == "sign-blob" && seen != nil {
			*seen, _ = os.ReadFile(flagValue(args, "--bundle"))
		}
		return stdout, stderr, err
	})
	return New(WithBinary(shim), withRunner(record))
}

func TestIntegration_SignVerifyRoundTrip_LocalKey(t *testing.T) {
	requireCosign(t)
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()

	priv, pub := genLocalKeyPair(t)
	blob := []byte("atlas-oscal-bundle-digest-0123456789abcdef")
	var bundle []byte
	c := shimClient(t, priv, pub, &bundle)

	sig, err := c.SignBlob(ctx, shimRef, blob)
	if err != nil {
		t.Fatalf("SignBlob: %v", err)
	}
	if err := c.VerifyBlob(ctx, shimRef, blob, sig); err != nil {
		t.Fatalf("VerifyBlob of a freshly signed blob: %v", err)
	}
	// P0-413-1: cosign-kms never depends on Rekor.
	if len(bundle) == 0 || strings.Contains(string(bundle), "tlogEntries") {
		t.Errorf("the signed bundle must exist and hold no transparency-log entry:\n%s", bundle)
	}
}

// The public key is exported by the real cosign here, and a refusal that the
// direct check cannot lift stays one.
func TestIntegration_VerifyFailsOnTamper_LocalKey(t *testing.T) {
	requireCosign(t)
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()

	priv, pub := genLocalKeyPair(t)
	c := shimClient(t, priv, pub, nil)
	sig, err := c.SignBlob(ctx, shimRef, []byte("original-digest"))
	if err != nil {
		t.Fatalf("SignBlob: %v", err)
	}
	err = c.VerifyBlob(ctx, shimRef, []byte("TAMPERED-digest"), sig)
	if !errors.Is(err, ErrVerifyFailed) || strings.Contains(err.Error(), "export the public key") {
		t.Fatalf("err = %v, want cosign's refusal and an exported public key", err)
	}
}

// No Sigstore runs here, so keyless signing and verifying cannot be tried. What
// can: the pinned cosign takes both argv and goes to the operator's addresses.
// Port 1 has no listener, and the dead proxy keeps the rest off the network.
func TestIntegration_KeylessArgvReachesTheOperatorsServices(t *testing.T) {
	requireCosign(t)
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	real, err := exec.LookPath(DefaultBinary)
	if err != nil {
		t.Fatal(err)
	}
	shim := filepath.Join(t.TempDir(), "cosign")
	body := "#!/bin/sh\nexport HTTPS_PROXY=http://127.0.0.1:9 HTTP_PROXY=http://127.0.0.1:9\nexec '" + real + "' \"$@\"\n"
	if err := os.WriteFile(shim, []byte(body), 0o700); err != nil { //nolint:gosec // test shim
		t.Fatalf("write shim: %v", err)
	}
	c := New(WithBinary(shim))
	payload := func(v string) string { return base64.RawURLEncoding.EncodeToString([]byte(v)) }
	token := payload(`{"alg":"none"}`) + "." + payload(`{"iss":"https://atlas.test","sub":"signer","aud":"sigstore","exp":4102444800}`) + ".c2ln"

	_, err = c.SignBlobKeyless(ctx, KeylessSignParams{
		Blob: []byte("digest"), IdentityToken: token,
		FulcioURL: "http://127.0.0.1:1", RekorURL: "http://127.0.0.1:1",
	})
	if !errors.Is(err, ErrSignFailed) || !strings.Contains(err.Error(), "127.0.0.1:1/") {
		t.Errorf("sign: err = %v, want a failure to reach 127.0.0.1:1", err)
	}

	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	template := &x509.Certificate{SerialNumber: big.NewInt(1), NotAfter: time.Now().Add(time.Hour)}
	der, err := x509.CreateCertificate(rand.Reader, template, template, key.Public(), key)
	if err != nil {
		t.Fatal(err)
	}
	err = c.VerifyBlobKeyless(ctx, KeylessVerifyParams{
		Blob: []byte("digest"), Signature: []byte("c2ln"),
		CertificatePEM:      string(pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der})),
		CertificateIdentity: "signer", CertificateOIDCIssuer: "https://atlas.test",
		RekorURL: "http://127.0.0.1:1",
	})
	if !errors.Is(err, ErrVerifyFailed) || !strings.Contains(err.Error(), "127.0.0.1:1/") {
		t.Errorf("verify: err = %v, want a failure to reach 127.0.0.1:1", err)
	}
}

// TestIntegration_ClientAvailable confirms the Client.Available pre-flight
// reports true when cosign is genuinely installed.
func TestIntegration_ClientAvailable(t *testing.T) {
	requireCosign(t)
	if !New().Available() {
		t.Fatal("Client.Available must be true when cosign is on PATH")
	}
}
