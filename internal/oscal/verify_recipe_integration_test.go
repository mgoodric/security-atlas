//go:build integration

package oscal

import (
	"context"
	"crypto"
	"crypto/ecdsa"
	"crypto/ed25519"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	_ "crypto/sha512" // SHA-384 and SHA-512
	"crypto/x509"
	"encoding/asn1"
	"encoding/base64"
	"encoding/pem"
	"math/big"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// #3355: verify-export.sh with the real cosign and a .pub file, for each key
// type and each hash a signature may have been made with: SHA-256, which Vault
// used with older cosign whatever the key, and the key's own. The signatures
// are made here, so no KMS is needed.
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

			// A hash outside the three, by the script and by the Go verifier.
			if tc.hash != 0 {
				weak := sha256.Sum224(digest[:])
				sig, err := tc.key.Sign(rand.Reader, weak[:], crypto.SHA224)
				if err != nil {
					t.Fatalf("sign: %v", err)
				}
				out, code := run(base64.StdEncoding.EncodeToString(sig))
				if code != 1 || !strings.Contains(out, "cosign did not verify the signature") {
					t.Errorf("SHA-224 signature: exit %d:\n%s", code, out)
				}
				if err := VerifyBundleWithCosign(context.Background(), bundle, cosignFor(t, "", pub)); err == nil {
					t.Error("Go: a SHA-224 signature verified")
				}
			}
		})
	}
}

// #3355: up to cosign v3.1.3 an Azure RSA signature was wrapped in ASN.1, its
// two halves as integers. The guide says such a bundle does not verify against
// a .pub file: the script ends in STOP. Built here, so no Key Vault is needed.
func TestIntegration_VerifyExportScript_OldAzureRSA(t *testing.T) {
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
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatalf("rsa key: %v", err)
	}
	der, err := x509.MarshalPKIXPublicKey(key.Public())
	if err != nil {
		t.Fatalf("public key: %v", err)
	}
	pub := filepath.Join(t.TempDir(), "operator.pub")
	if err := os.WriteFile(pub, pem.EncodeToMemory(&pem.Block{Type: "PUBLIC KEY", Bytes: der}), 0o600); err != nil {
		t.Fatalf("write public key: %v", err)
	}

	bundle := signedKMSBundle(1)
	digest := bundleDigest(bundle)
	hashed := crypto.SHA256.New()
	hashed.Write(digest[:])
	raw, err := rsa.SignPKCS1v15(rand.Reader, key, crypto.SHA256, hashed.Sum(nil))
	if err != nil {
		t.Fatalf("sign: %v", err)
	}
	wrapped, err := asn1.Marshal(struct{ R, S *big.Int }{
		new(big.Int).SetBytes(raw[:len(raw)/2]),
		new(big.Int).SetBytes(raw[len(raw)/2:]),
	})
	if err != nil {
		t.Fatalf("wrap: %v", err)
	}

	for name, tc := range map[string]struct {
		signature []byte
		code      int
		says      string
	}{
		"bare":    {raw, 0, "OK: "},
		"wrapped": {wrapped, 1, "STOP, do not trust this bundle"},
	} {
		bundle.Signature.Signature = base64.StdEncoding.EncodeToString(tc.signature)
		dir := t.TempDir()
		if _, err := bundle.WriteBundle(dir); err != nil {
			t.Fatalf("write bundle: %v", err)
		}
		out, err := exec.Command("bash", script, dir, pub).CombinedOutput() //nolint:gosec // test-controlled arguments
		if code := exitCode(err); code != tc.code || !strings.Contains(string(out), tc.says) {
			t.Errorf("%s: exit %d, want %d and %q:\n%s", name, code, tc.code, tc.says, out)
		}
	}
}
