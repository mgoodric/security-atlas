//go:build integration

package oscal

import (
	"crypto"
	"crypto/ecdsa"
	"crypto/ed25519"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/rsa"
	_ "crypto/sha512" // SHA-384 and SHA-512
	"crypto/x509"
	"encoding/base64"
	"encoding/pem"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// #3355: verify-export.sh with the real cosign and a .pub file, for each key
// type and each hash a signature may have been made with. SHA-256 is what
// cosign before v3.1 used whatever the key; the key's own hash is what v3.1
// uses. The signatures are made here, so no KMS is needed.
func TestIntegration_VerifyExportScript_EachKeyAndHash(t *testing.T) {
	inCI := os.Getenv("CI") != ""
	requireRecipeTools(t, inCI)
	if _, err := exec.LookPath("cosign"); err != nil {
		if inCI {
			t.Fatalf("cosign not on PATH in CI: %v", err)
		}
		t.Skipf("cosign not on PATH: %v", err)
	}
	script, err := filepath.Abs(verifyExportScript)
	if err != nil {
		t.Fatalf("abs: %v", err)
	}

	ec := func(curve elliptic.Curve) crypto.Signer {
		k, err := ecdsa.GenerateKey(curve, rand.Reader)
		if err != nil {
			t.Fatalf("ecdsa key: %v", err)
		}
		return k
	}
	rsaKey := func(bits int) crypto.Signer {
		k, err := rsa.GenerateKey(rand.Reader, bits)
		if err != nil {
			t.Fatalf("rsa key: %v", err)
		}
		return k
	}
	_, edKey, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatalf("ed25519 key: %v", err)
	}
	cases := map[string]struct {
		key  crypto.Signer
		hash crypto.Hash
	}{
		"P-256 SHA-256":    {ec(elliptic.P256()), crypto.SHA256},
		"P-384 SHA-256":    {ec(elliptic.P384()), crypto.SHA256},
		"P-384 SHA-384":    {ec(elliptic.P384()), crypto.SHA384},
		"P-521 SHA-256":    {ec(elliptic.P521()), crypto.SHA256},
		"P-521 SHA-512":    {ec(elliptic.P521()), crypto.SHA512},
		"RSA-2048 SHA-256": {rsaKey(2048), crypto.SHA256},
		"RSA-3072 SHA-384": {rsaKey(3072), crypto.SHA384},
		"RSA-4096 SHA-512": {rsaKey(4096), crypto.SHA512},
		"ed25519":          {edKey, crypto.Hash(0)},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			bundle := signedKMSBundle(1)
			digest := bundleDigest(bundle)
			sign := func(message []byte) string {
				if tc.hash != 0 {
					h := tc.hash.New()
					h.Write(message)
					message = h.Sum(nil)
				}
				sig, err := tc.key.Sign(rand.Reader, message, tc.hash)
				if err != nil {
					t.Fatalf("sign: %v", err)
				}
				return base64.StdEncoding.EncodeToString(sig)
			}
			der, err := x509.MarshalPKIXPublicKey(tc.key.Public())
			if err != nil {
				t.Fatalf("public key: %v", err)
			}
			pub := filepath.Join(t.TempDir(), "operator.pub")
			if err := os.WriteFile(pub, pem.EncodeToMemory(&pem.Block{Type: "PUBLIC KEY", Bytes: der}), 0o600); err != nil {
				t.Fatalf("write public key: %v", err)
			}

			run := func(signature string) (string, int) {
				bundle.Signature.Signature = signature
				dir := t.TempDir()
				if _, err := bundle.WriteBundle(dir); err != nil {
					t.Fatalf("write bundle: %v", err)
				}
				out, err := exec.Command("bash", script, dir, pub).CombinedOutput() //nolint:gosec // test-controlled arguments
				return string(out), exitCode(err)
			}
			if out, code := run(sign(digest[:])); code != 0 || !strings.HasPrefix(out, "OK: ") {
				t.Errorf("good signature: exit %d:\n%s", code, out)
			}
			out, code := run(sign([]byte("something else")))
			if code != 1 || !strings.Contains(out, "cosign did not verify the signature") {
				t.Errorf("wrong signature: exit %d:\n%s", code, out)
			}
		})
	}
}
