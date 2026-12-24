//go:build integration

package cosign

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"crypto/sha256"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

// #3419: run scripts/install.sh with VERIFY=cosign, offline, against the
// pinned cosign. A release is signed keyless, which no test can do, so the
// fixture is signed with a local key and a cosign shim swaps the two identity
// flags for that key. The shim logs the argv the installer really passed. A
// signer with another identity than release.yml's can therefore only be tried
// against a real release; "wrong signer" below is another key.

const (
	installBundle    = "security-atlas_9.9.9_checksums.txt.sigstore.json"
	installChecksums = "security-atlas_9.9.9_checksums.txt"
	installArchive   = "security-atlas_9.9.9_linux_amd64.tar.gz"
)

const curlShim = `#!/bin/sh
url= out=
while [ $# -gt 0 ]; do
    case $1 in
        -o) out=$2; shift ;;
        http*) url=$1 ;;
    esac
    shift
done
name=${url##*/}
[ "$url" = "https://github.com/mgoodric/security-atlas/releases/download/v9.9.9/$name" ] &&
    cp "$FIXTURES/$name" "$out" 2>/dev/null || { echo "curl: (22) 404 ${url}" >&2; exit 22; }
`

const cosignShim = `#!/bin/sh
printf '%s\n' "$@" >>"$COSIGN_LOG"
n=$#
while [ "$n" -gt 0 ]; do
    a=$1; shift; n=$((n - 1))
    case $a in
        --certificate-identity-regexp|--certificate-oidc-issuer) shift; n=$((n - 1)) ;;
        *) set -- "$@" "$a" ;;
    esac
done
exec "$REAL_COSIGN" "$@" --key "$COSIGN_PUB" --rekor-threshold=0
`

// writeRelease writes an archive holding a stand-in CLI, and the checksums
// file that matches it.
func writeRelease(t *testing.T, dir, cliBody string) {
	t.Helper()
	var buf bytes.Buffer
	gz := gzip.NewWriter(&buf)
	tw := tar.NewWriter(gz)
	err := errors.Join(
		tw.WriteHeader(&tar.Header{Name: "security-atlas-cli", Mode: 0o755, Size: int64(len(cliBody))}),
		func() error { _, err := tw.Write([]byte(cliBody)); return err }(),
		tw.Close(),
		gz.Close(),
		os.WriteFile(filepath.Join(dir, installArchive), buf.Bytes(), 0o600),
		os.WriteFile(filepath.Join(dir, installChecksums),
			fmt.Appendf(nil, "%x  %s\n", sha256.Sum256(buf.Bytes()), installArchive), 0o600),
	)
	if err != nil {
		t.Fatalf("write release fixture: %v", err)
	}
}

// signRelease signs the checksums file in fixtures with key, into the bundle
// the installer downloads.
func signRelease(t *testing.T, key, fixtures string) {
	t.Helper()
	signingConfig := filepath.Join(t.TempDir(), "signing-config.json")
	for _, args := range [][]string{
		{"signing-config", "create", "--out", signingConfig},
		{"sign-blob", "--key", key, "--yes", "--signing-config", signingConfig,
			"--bundle", filepath.Join(fixtures, installBundle), filepath.Join(fixtures, installChecksums)},
	} {
		cmd := exec.Command(DefaultBinary, args...)
		cmd.Env = append(os.Environ(), "COSIGN_PASSWORD=")
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("cosign %s: %v\n%s", args[0], err, out)
		}
	}
}

func TestIntegration_InstallScriptCosignVerify(t *testing.T) {
	requireCosign(t)
	realCosign, err := exec.LookPath(DefaultBinary)
	if err != nil {
		t.Fatal(err)
	}
	priv, pub := genLocalKeyPair(t)
	script, err := filepath.Abs("../../../scripts/install.sh")
	if err != nil {
		t.Fatal(err)
	}

	cases := []struct {
		name string
		// tamper changes the signed fixture before the installer runs.
		tamper     func(t *testing.T, fixtures string)
		noCosign   bool
		installed  bool
		wantCosign bool
		wantStderr string
	}{
		{name: "good bundle", installed: true, wantCosign: true},
		{
			// The checksums file still matches its archive, so only the
			// signature can catch the swap.
			name:       "wrong file",
			tamper:     func(t *testing.T, fixtures string) { writeRelease(t, fixtures, "#!/bin/sh\necho evil\n") },
			wantCosign: true,
			wantStderr: "cosign verification failed",
		},
		{
			name: "wrong signer",
			tamper: func(t *testing.T, fixtures string) {
				otherPriv, _ := genLocalKeyPair(t)
				signRelease(t, otherPriv, fixtures)
			},
			wantCosign: true,
			wantStderr: "cosign verification failed; nothing was installed (this check needs cosign v3)",
		},
		{
			name:       "no cosign",
			noCosign:   true,
			wantStderr: "cosign is not on PATH",
		},
		{
			name: "missing bundle",
			tamper: func(t *testing.T, fixtures string) {
				if err := os.Remove(filepath.Join(fixtures, installBundle)); err != nil {
					t.Fatal(err)
				}
			},
			wantStderr: "could not download the signature bundle",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			fixtures, bin, prefix, work := t.TempDir(), t.TempDir(), t.TempDir(), t.TempDir()
			writeRelease(t, fixtures, "#!/bin/sh\necho good\n")

			signRelease(t, priv, fixtures)
			if tc.tamper != nil {
				tc.tamper(t, fixtures)
			}
			for name, body := range map[string]string{"curl": curlShim, "cosign": cosignShim} {
				if err := os.WriteFile(filepath.Join(bin, name), []byte(body), 0o700); err != nil {
					t.Fatal(err)
				}
			}

			path := bin + string(os.PathListSeparator) + os.Getenv("PATH")
			if tc.noCosign {
				// The system directories only, where CI puts no cosign.
				if err := os.Remove(filepath.Join(bin, "cosign")); err != nil {
					t.Fatal(err)
				}
				path = bin + string(os.PathListSeparator) + "/usr/bin" + string(os.PathListSeparator) + "/bin"
				for _, dir := range []string{"/usr/bin", "/bin"} {
					if _, err := os.Stat(filepath.Join(dir, DefaultBinary)); err == nil {
						t.Fatalf("cosign is in %s, so this case cannot hide it", dir)
					}
				}
			}

			log := filepath.Join(work, "cosign.args")
			cmd := exec.Command("sh", script)
			// HOME is empty and the proxies are dead, so cosign has no
			// cached or fetched trust root to fall back on.
			cmd.Env = append(os.Environ(),
				"PATH="+path,
				"HOME="+work,
				"HTTP_PROXY=http://127.0.0.1:1", "HTTPS_PROXY=http://127.0.0.1:1",
				"OS=linux", "ARCH=amd64", "VERSION=v9.9.9", "VERIFY=cosign", "DRY_RUN=",
				"PREFIX="+prefix,
				"FIXTURES="+fixtures, "REAL_COSIGN="+realCosign, "COSIGN_PUB="+pub, "COSIGN_LOG="+log,
			)
			out, err := cmd.CombinedOutput()

			if (err == nil) != tc.installed {
				t.Fatalf("install.sh error = %v, want success = %v\n%s", err, tc.installed, out)
			}
			if !strings.Contains(string(out), tc.wantStderr) {
				t.Errorf("output does not say %q:\n%s", tc.wantStderr, out)
			}
			entries, err := os.ReadDir(prefix)
			if err != nil {
				t.Fatal(err)
			}
			if got := len(entries) > 0; got != tc.installed {
				t.Errorf("PREFIX holds %v, want installed = %v\n%s", entries, tc.installed, out)
			}

			logged, err := os.ReadFile(log)
			if !tc.wantCosign {
				if err == nil {
					t.Errorf("cosign ran without a bundle: %s", logged)
				}
				return
			}
			if err != nil {
				t.Fatalf("cosign was never called: %v\n%s", err, out)
			}
			argv := strings.Split(strings.TrimSpace(string(logged)), "\n")
			for _, want := range [][]string{
				{"--certificate-identity-regexp", `^https://github\.com/mgoodric/security-atlas/\.github/workflows/release\.yml@refs/tags/v[0-9].*$`},
				{"--certificate-oidc-issuer", "https://token.actions.githubusercontent.com"},
			} {
				if i := slices.Index(argv, want[0]); i < 0 || i+1 >= len(argv) || argv[i+1] != want[1] {
					t.Errorf("cosign argv lacks %s %s: %q", want[0], want[1], argv)
				}
			}
			i := slices.Index(argv, "--bundle")
			if i < 0 || i+1 >= len(argv) || filepath.Base(argv[i+1]) != installBundle {
				t.Errorf("cosign argv lacks --bundle %s: %q", installBundle, argv)
			}
		})
	}
}
