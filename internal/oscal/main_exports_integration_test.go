//go:build integration

package oscal

import (
	"context"
	"crypto"
	"crypto/ecdsa"
	"crypto/ed25519"
	"crypto/rand"
	"crypto/rsa"
	"crypto/x509"
	"encoding/base64"
	"encoding/hex"
	"encoding/pem"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"testing"

	"github.com/mgoodric/security-atlas/internal/oscal/cosign"
)

// shimRef stands in for a KMS reference.
const shimRef = "hashivault://atlas-test"

// cosignFor is a production cosign.Client whose binary swaps shimRef for a
// local key file: the private key to sign and to export the public half, the
// public key otherwise. Everything else is the real cosign.
func cosignFor(t *testing.T, privPath, pubPath string, opts ...cosign.Option) *cosign.Client {
	t.Helper()
	real, err := exec.LookPath(cosign.DefaultBinary)
	if err != nil {
		t.Fatalf("cosign: %v", err)
	}
	shim := filepath.Join(t.TempDir(), "cosign")
	body := fmt.Sprintf(`#!/bin/sh
export COSIGN_PASSWORD=
key='%s'
case $1 in
  sign-blob) key='%s' ;;
  public-key) [ -z '%s' ] && exec cat '%s'; key='%s' ;;
esac
n=$#
while [ "$n" -gt 0 ]; do
  a=$1; shift; n=$((n - 1))
  [ "$a" = %s ] && a=$key
  set -- "$@" "$a"
done
exec '%s' "$@"
`, pubPath, privPath, privPath, pubPath, privPath, shimRef, real)
	// Parallel subtests fork while this one writes. A child forked while the
	// shim is open for writing holds that descriptor until it execs, and
	// running the shim then fails with "text file busy" (golang/go#22315). Go
	// takes ForkLock to fork, so holding it for reading keeps forks out.
	syscall.ForkLock.RLock()
	err = os.WriteFile(shim, []byte(body), 0o700) //nolint:gosec // test shim
	syscall.ForkLock.RUnlock()
	if err != nil {
		t.Fatalf("write shim: %v", err)
	}
	return cosign.New(append(opts, cosign.WithBinary(shim))...)
}

// opensslDirs are PATH prefixes, one per distinct openssl here: the one on
// PATH and /usr/bin/openssl, which on macOS is LibreSSL.
func opensslDirs(t *testing.T) map[string]string {
	t.Helper()
	dirs := map[string]string{}
	seen := map[string]bool{}
	first, err := exec.LookPath("openssl")
	if err != nil {
		t.Fatalf("openssl: %v", err)
	}
	for _, path := range []string{first, "/usr/bin/openssl"} {
		version, err := exec.Command(path, "version").Output()
		if err != nil || seen[string(version)] {
			continue
		}
		seen[string(version)] = true
		dir := t.TempDir()
		if err := os.Symlink(path, filepath.Join(dir, "openssl")); err != nil {
			t.Fatalf("symlink: %v", err)
		}
		dirs[strings.TrimSpace(string(version))] = dir
	}
	return dirs
}

// loadMainExport reads one export made on main; see testdata/main-exports.
func loadMainExport(t *testing.T, name string) (*Bundle, string) {
	t.Helper()
	dir := t.TempDir()
	src := filepath.Join("testdata", "main-exports", name)
	manifest, err := os.ReadFile(filepath.Join(src, ManifestFilename)) //nolint:gosec // test data
	if err != nil {
		t.Fatalf("read manifest: %v", err)
	}
	files := map[string][]byte{ManifestFilename: manifest}
	for _, m := range fourDocuments() {
		files[m.Filename] = m.JSON
	}
	for file, content := range files {
		if err := os.WriteFile(filepath.Join(dir, file), content, 0o600); err != nil {
			t.Fatalf("write %s: %v", file, err)
		}
	}
	b, err := ReadBundle(dir)
	if err != nil {
		t.Fatalf("read bundle: %v", err)
	}
	pub, err := filepath.Abs(filepath.Join(src, "operator.pub"))
	if err != nil {
		t.Fatalf("abs: %v", err)
	}
	return b, pub
}

// anotherKey writes a new public key of the same type as the one at path.
func anotherKey(t *testing.T, path string) string {
	t.Helper()
	raw, err := os.ReadFile(path) //nolint:gosec // test data
	if err != nil {
		t.Fatalf("read key: %v", err)
	}
	block, _ := pem.Decode(raw)
	parsed, err := x509.ParsePKIXPublicKey(block.Bytes)
	if err != nil {
		t.Fatalf("parse key: %v", err)
	}
	var other crypto.PublicKey
	switch k := parsed.(type) {
	case *ecdsa.PublicKey:
		priv, err := ecdsa.GenerateKey(k.Curve, rand.Reader)
		if err != nil {
			t.Fatalf("ecdsa: %v", err)
		}
		other = priv.Public()
	case *rsa.PublicKey:
		priv, err := rsa.GenerateKey(rand.Reader, k.N.BitLen())
		if err != nil {
			t.Fatalf("rsa: %v", err)
		}
		other = priv.Public()
	case ed25519.PublicKey:
		pub, _, err := ed25519.GenerateKey(rand.Reader)
		if err != nil {
			t.Fatalf("ed25519: %v", err)
		}
		other = pub
	default:
		t.Fatalf("unexpected key %T", parsed)
	}
	der, err := x509.MarshalPKIXPublicKey(other)
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	out := filepath.Join(t.TempDir(), "other.pub")
	if err := os.WriteFile(out, pem.EncodeToMemory(&pem.Block{Type: "PUBLIC KEY", Bytes: der}), 0o600); err != nil {
		t.Fatalf("write key: %v", err)
	}
	return out
}

// #3420: an export that was valid stays valid, by cosign where it tries the
// signature's hash and by the direct check where it does not, and in neither
// case with other content, another signature or another key.
func TestIntegration_MainExportsStillVerify(t *testing.T) {
	inCI := os.Getenv("CI") != ""
	requireRecipeTools(t, inCI)
	requireCosignBinary(t)
	script, err := filepath.Abs(verifyExportScript)
	if err != nil {
		t.Fatalf("abs: %v", err)
	}
	openssls := opensslDirs(t)

	// The value is the hash the direct check must report; "" means cosign.
	cases := map[string]string{
		"p256-sha256": "", "p256-sha384": "sha384", "p256-sha512": "sha512",
		"p384-sha256": "sha256", "p384-sha384": "", "p384-sha512": "sha512",
		"p521-sha256": "sha256", "p521-sha384": "sha384", "p521-sha512": "",
		"rsa3072-sha256": "", "rsa3072-sha384": "sha384", "rsa3072-sha512": "sha512",
		"ed25519": "",
	}
	for name, direct := range cases {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			b, pub := loadMainExport(t, name)
			goVerify := func(b *Bundle, pub string) (string, error) {
				var said string
				client := cosignFor(t, "", pub, cosign.WithDirectCheckNotice(func(h string) { said = h }))
				return said, VerifyBundleWithCosign(context.Background(), b, client)
			}
			run := func(openssl string, b *Bundle, pub string) (string, int) {
				dir := t.TempDir()
				if _, err := b.WriteBundle(dir); err != nil {
					t.Fatalf("write bundle: %v", err)
				}
				cmd := exec.Command("bash", script, dir, pub) //nolint:gosec // test-controlled arguments
				cmd.Env = append(os.Environ(), "PATH="+openssl+string(os.PathListSeparator)+os.Getenv("PATH"))
				out, err := cmd.CombinedOutput()
				return string(out), exitCode(err)
			}

			var said string
			client := cosignFor(t, "", pub, cosign.WithDirectCheckNotice(func(h string) { said = h }))
			if err := VerifyBundleWithCosign(context.Background(), b, client); err != nil {
				t.Errorf("Go: %v", err)
			}
			if said != direct {
				t.Errorf("Go: direct check reported %q, want %q", said, direct)
			}
			checkedBy := "(checked by cosign)"
			if direct != "" {
				checkedBy = "(checked by openssl with " + direct + ","
			}
			for version, dir := range openssls {
				if out, code := run(dir, b, pub); code != 0 || !strings.Contains(out, checkedBy) {
					t.Errorf("%s: exit %d, want 0 and %q:\n%s", version, code, checkedBy, out)
				}
			}

			// Other content, with the manifest's hashes brought in line, so
			// that only the signature can tell.
			changed, _ := loadMainExport(t, name)
			changed.Members[0] = newMember(changed.Members[0].Filename, changed.Members[0].ModelType, []byte(`{"ssp":"edited"}`))
			digest := bundleDigest(changed)
			changed.Signature.Digest = hex.EncodeToString(digest[:])
			// One byte of the signature itself, so it still decodes.
			tampered, _ := loadMainExport(t, name)
			sig, err := base64.StdEncoding.DecodeString(tampered.Signature.Signature)
			if err != nil {
				t.Fatalf("decode signature: %v", err)
			}
			sig[len(sig)-2] ^= 1
			tampered.Signature.Signature = base64.StdEncoding.EncodeToString(sig)

			// Cut short by one character, which is no longer base64.
			truncated, _ := loadMainExport(t, name)
			truncated.Signature.Signature = truncated.Signature.Signature[:len(truncated.Signature.Signature)-1]

			for what, bad := range map[string]struct {
				b   *Bundle
				pub string
			}{
				"changed content":     {changed, pub},
				"changed signature":   {tampered, pub},
				"truncated signature": {truncated, pub},
				"wrong key":           {b, anotherKey(t, pub)},
			} {
				if said, err := goVerify(bad.b, bad.pub); err == nil || said != "" {
					t.Errorf("Go, %s: err = %v, direct %q; want a refusal", what, err, said)
				}
				for version, dir := range openssls {
					if out, code := run(dir, bad.b, bad.pub); code != 1 || !strings.Contains(out, "STOP, do not trust this bundle") {
						t.Errorf("%s, %s: exit %d, want 1 and STOP:\n%s", version, what, code, out)
					}
				}
			}
		})
	}
}
