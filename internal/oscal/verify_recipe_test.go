package oscal

import (
	"context"
	"crypto/ecdsa"
	"crypto/ed25519"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/x509"
	"encoding/hex"
	"encoding/pem"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"strings"
	"testing"
	"time"
)

// verifyExportDoc is the auditor's independent-verification page and
// verifyExportScript the script it shows and links to.
const (
	verifyExportDoc    = "../../docs-site/docs/audit/verify-export.md"
	verifyExportScript = "../../docs-site/docs/audit/verify-export.sh"
)

// stubCosign answers like cosign, for verify-export.sh's three calls. It
// builds a "bundle" of the signature and the signed bytes, and accepts that
// bundle only if both are what was signed and the key is the operator's: by
// reference (STUB_KEY) or as the public key it exports (STUB_PUB). STUB_ERROR
// is what every verification says instead, STUB_ERROR_PUB what the one with
// the exported key says, STUB_ERROR_BUNDLE what `bundle create` says.
const stubCosign = `#!/bin/sh
fail() { echo "Error: $1" >&2; exit 1; }
case $1 in
  public-key)
    [ "$3" = "$STUB_KEY" ] || fail "loading public key: unknown key"
    cat "$STUB_PUB" ;;
  bundle)
    [ -z "$STUB_ERROR_BUNDLE" ] || fail "$STUB_ERROR_BUNDLE"
    cat "$6" >"${11}.signature" && cp "$4" "${11}" ;;
  verify-blob)
    case "$*" in
      *--help) [ -z "$STUB_LEGACY" ]; exit ;;
      *--rekor-threshold=0*) [ -z "$STUB_LEGACY" ] || fail "unknown flag: --rekor-threshold" ;;
      *--insecure-ignore-tlog=true*) [ -n "$STUB_LEGACY" ] || fail "flag not expected here" ;;
    esac
    said=$STUB_ERROR
    exported=false
    if [ -f "$3" ] && cmp -s "$3" "$STUB_PUB"; then
      exported=true
      said=${STUB_ERROR_PUB-$said}
    fi
    [ -z "$said" ] || fail "$said"
    { [ "$exported" = true ] || [ "$3" = "$STUB_KEY" ]; } &&
      [ "$(cat "$5.signature")" = "$STUB_SIGNATURE" ] && cmp -s "$5" "$STUB_BLOB" ||
      fail "failed to verify signature: could not verify message: invalid signature when validating ASN.1 encoded signature"
    echo "Verified OK" >&2 ;;
  *) fail "unknown command $1" ;;
esac
`

// stubPublicKey is a P-256 public key, made for these tests: openssl reads it,
// and no stub signature verifies with it.
func stubPublicKey(t *testing.T) []byte {
	t.Helper()
	k, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatalf("ecdsa key: %v", err)
	}
	der, err := x509.MarshalPKIXPublicKey(k.Public())
	if err != nil {
		t.Fatalf("public key: %v", err)
	}
	return pem.EncodeToMemory(&pem.Block{Type: "PUBLIC KEY", Bytes: der})
}

const stubSignature = "c2lnbmVkK2J5L3RoZQ=="

// recipeTools are the stock tools verify-export.sh runs.
var recipeTools = []string{"bash", "jq", "sha256sum", "openssl"}

// requireRecipeTools skips when a recipe tool is missing, except in CI,
// where a missing tool fails the test: a CI runner that silently skipped
// would leave the published recipe unchecked (#3053).
func requireRecipeTools(t testing.TB, inCI bool) {
	t.Helper()
	for _, tool := range recipeTools {
		if _, err := exec.LookPath(tool); err != nil {
			if inCI {
				t.Fatalf("%s not on PATH in CI: %v", tool, err)
			}
			t.Skipf("%s not on PATH: %v", tool, err)
		}
	}
}

// signedKMSBundle is a bundle as an export writes it, "signed" with the
// stub's signature.
func signedKMSBundle(revision int) *Bundle {
	b := &Bundle{Members: fourDocuments()}
	if revision > 0 {
		b.FreezeRevision, b.RevisionHash = revision, strings.Repeat("ab", 32)
	}
	digest := bundleDigest(b)
	b.Signature = Signature{
		Mode: ModeCosignKMS, Algorithm: "cosign-kms", KeyRef: "awskms:///alias/x",
		Digest: hex.EncodeToString(digest[:]), Signature: stubSignature,
	}
	return b
}

type scriptRun struct {
	t    *testing.T
	dir  string // the bundle
	env  []string
	args []string
	wd   string // working directory; empty means the test's own
}

// newScriptRun writes signed to disk and arranges a stub cosign that accepts
// only what was signed.
func newScriptRun(t *testing.T, signed *Bundle) *scriptRun {
	t.Helper()
	dir, bin := t.TempDir(), t.TempDir()
	if _, err := signed.WriteBundle(dir); err != nil {
		t.Fatalf("write bundle: %v", err)
	}
	digest := bundleDigest(signed)
	blob := filepath.Join(bin, "blob")
	if err := os.WriteFile(blob, digest[:], 0o600); err != nil {
		t.Fatalf("write blob: %v", err)
	}
	if err := os.WriteFile(filepath.Join(bin, "cosign"), []byte(stubCosign), 0o700); err != nil { //nolint:gosec // test stub
		t.Fatalf("write stub: %v", err)
	}
	pub := filepath.Join(bin, "operator-exported.pub")
	if err := os.WriteFile(pub, stubPublicKey(t), 0o600); err != nil {
		t.Fatalf("write public key: %v", err)
	}
	script, err := filepath.Abs(verifyExportScript)
	if err != nil {
		t.Fatalf("abs: %v", err)
	}
	return &scriptRun{
		t:   t,
		dir: dir,
		env: append(os.Environ(),
			"PATH="+bin+string(os.PathListSeparator)+os.Getenv("PATH"),
			"STUB_KEY=operator.pub", "STUB_SIGNATURE="+stubSignature, "STUB_BLOB="+blob, "STUB_PUB="+pub),
		args: []string{script, dir, "operator.pub"},
	}
}

// run times out so that a script reading a FIFO fails instead of hanging.
func (r *scriptRun) run() (string, error) {
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, "bash", r.args...) //nolint:gosec // test-controlled arguments
	cmd.Env, cmd.Dir, cmd.WaitDelay = r.env, r.wd, time.Second
	out, err := cmd.CombinedOutput()
	return string(out), err
}

func (r *scriptRun) write(name, content string) {
	r.t.Helper()
	if err := os.WriteFile(filepath.Join(r.dir, name), []byte(content), 0o600); err != nil {
		r.t.Fatalf("write %s: %v", name, err)
	}
}

// remove deletes a file of the bundle.
func (r *scriptRun) remove(name string) string {
	r.t.Helper()
	path := filepath.Join(r.dir, name)
	if err := os.Remove(path); err != nil {
		r.t.Fatalf("remove %s: %v", name, err)
	}
	return path
}

// replace rewrites the first occurrence of old in the manifest.
func (r *scriptRun) replace(old, repl string) {
	r.t.Helper()
	raw, err := os.ReadFile(filepath.Join(r.dir, ManifestFilename))
	if err != nil {
		r.t.Fatalf("read manifest: %v", err)
	}
	if !strings.Contains(string(raw), old) {
		r.t.Fatalf("manifest has no %q:\n%s", old, raw)
	}
	r.write(ManifestFilename, strings.Replace(string(raw), old, repl, 1))
}

// stubJQ puts a jq ahead of the real one that runs first, then defers to it.
func (r *scriptRun) stubJQ(first string) {
	r.t.Helper()
	jq, err := exec.LookPath("jq")
	if err != nil {
		r.t.Fatalf("jq: %v", err)
	}
	bin := r.t.TempDir()
	body := "#!/usr/bin/env bash\n" + first + "\nexec '" + jq + "' \"$@\"\n"
	if err := os.WriteFile(filepath.Join(bin, "jq"), []byte(body), 0o700); err != nil { //nolint:gosec // test stub
		r.t.Fatalf("write stub jq: %v", err)
	}
	// The last PATH wins, so this one extends the earlier.
	for _, kv := range slices.Backward(r.env) {
		if path, ok := strings.CutPrefix(kv, "PATH="); ok {
			r.env = append(r.env, "PATH="+bin+string(os.PathListSeparator)+path)
			return
		}
	}
}

const editedSSP = `{"ssp":"edited"}`

// editSSP alters a signed document and records its new hash.
func (r *scriptRun) editSSP() (old, edited string) {
	r.t.Helper()
	old = fourDocuments()[0].SHA256
	edited = newMember("ssp.json", "", []byte(editedSSP)).SHA256
	r.write("ssp.json", editedSSP)
	r.replace(old, edited)
	return old, edited
}

func digestOf(members []BundleMember, revision int) string {
	b := signedKMSBundle(revision)
	b.Members = members
	d := bundleDigest(b)
	return hex.EncodeToString(d[:])
}

func TestVerifyExportScript_Honest(t *testing.T) {
	requireRecipeTools(t, os.Getenv("CI") != "")
	hash := strings.Repeat("ab", 32)
	const before = "with no freeze revision (an export from before freeze revisions)"
	frozen := func(revision string) string {
		return "with freeze_revision " + revision + " (revision_hash " + hash + "),"
	}
	cases := map[string]struct {
		revision int
		arrange  func(r *scriptRun)
		want     string
	}{
		"revision 1": {revision: 1, want: frozen("1")},
		"amended":    {revision: 3, want: frozen("3")},
		"pre-#1742":  {revision: 0, want: before},
		// A key service may try another hash than the key type does.
		"the reference refuses, its public key verifies": {revision: 1, want: frozen("1"), arrange: func(r *scriptRun) {
			r.env = append(r.env, "STUB_ERROR=failed vault verification",
				"STUB_ERROR_PUB=")
		}},
		"a cosign with no --rekor-threshold": {revision: 1, want: frozen("1"), arrange: func(r *scriptRun) {
			r.env = append(r.env, "STUB_LEGACY=1")
		}},
		// jq reads the last of a repeated key, so that is the value in the
		// digest and the one printed, whatever another reader shows.
		"decoy key ahead of the signed one": {revision: 1, want: frozen("1"), arrange: func(r *scriptRun) {
			r.replace(`"freeze_revision": 1,`, `"freeze_revision": 9, "freeze_revision": 1,`)
		}},
		"relative path": {revision: 1, want: frozen("1"), arrange: func(r *scriptRun) {
			r.wd, r.args[1] = filepath.Dir(r.dir), filepath.Base(r.dir)
		}},
		"path with spaces": {revision: 1, want: frozen("1"), arrange: func(r *scriptRun) {
			spaced := filepath.Join(t.TempDir(), "audit bundle  2026")
			if err := os.Rename(r.dir, spaced); err != nil {
				t.Fatalf("rename: %v", err)
			}
			r.dir, r.args[1] = spaced, spaced
		}},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			r := newScriptRun(t, signedKMSBundle(tc.revision))
			if tc.arrange != nil {
				tc.arrange(r)
			}
			// The script writes nothing into the bundle.
			if err := os.Chmod(r.dir, 0o500); err != nil { //nolint:gosec // test dir
				t.Fatalf("chmod: %v", err)
			}
			t.Cleanup(func() { _ = os.Chmod(r.dir, 0o700) }) //nolint:gosec // test dir
			out, err := r.run()
			if err != nil || !strings.HasPrefix(out, "OK: ") || strings.Count(out, "\n") != 1 {
				t.Fatalf("err=%v, want a single OK line, got:\n%s", err, out)
			}
			if !strings.Contains(out, tc.want) {
				t.Errorf("OK line lacks %q:\n%s", tc.want, out)
			}
		})
	}
}

// A missing tool is reported as such, not as a bad bundle.
func TestVerifyExportScript_MissingTool(t *testing.T) {
	requireRecipeTools(t, os.Getenv("CI") != "")
	r := newScriptRun(t, signedKMSBundle(1))
	bash, err := exec.LookPath("bash")
	if err != nil {
		t.Fatalf("bash: %v", err)
	}
	for _, tool := range []string{"jq", "sha256sum", "cosign"} {
		t.Run(tool, func(t *testing.T) {
			// A PATH holding every tool but this one.
			bin := t.TempDir()
			for _, other := range []string{"jq", "sha256sum", "cosign"} {
				if other == tool {
					continue
				}
				if err := os.WriteFile(filepath.Join(bin, other), []byte("#!/bin/sh\nexit 1\n"), 0o700); err != nil { //nolint:gosec // test stub
					t.Fatalf("write %s: %v", other, err)
				}
			}
			cmd := exec.Command(bash, r.args...) //nolint:gosec // test-controlled arguments
			cmd.Env = append(os.Environ(), "PATH="+bin)
			out, err := cmd.CombinedOutput()
			if code := exitCode(err); code != 2 {
				t.Errorf("exit status %d, want 2", code)
			}
			if want := tool + " is not installed\n" + uncheckedLine + "\n"; string(out) != want {
				t.Errorf("got %q, want %q", out, want)
			}
		})
	}
}

// openssl is needed only after cosign refused, and its absence is no verdict:
// the signature may be a good one made with another hash. An ed25519 key has
// one way to sign, so for it the refusal stands without openssl.
func TestVerifyExportScript_WithoutOpenSSL(t *testing.T) {
	requireRecipeTools(t, os.Getenv("CI") != "")
	bin := t.TempDir()
	for _, tool := range []string{"bash", "sh", "jq", "sha256sum", "mktemp", "tr", "cut", "wc", "cat", "cp", "mv", "rm", "cmp"} {
		path, err := exec.LookPath(tool)
		if err != nil {
			t.Fatalf("%s: %v", tool, err)
		}
		if err := os.Symlink(path, filepath.Join(bin, tool)); err != nil {
			t.Fatalf("symlink: %v", err)
		}
	}
	edPub, _, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatalf("ed25519 key: %v", err)
	}
	der, err := x509.MarshalPKIXPublicKey(edPub)
	if err != nil {
		t.Fatalf("public key: %v", err)
	}
	for name, tc := range map[string]struct {
		ed25519, good bool
		code          int
		says          string
	}{
		"cosign verifies":        {good: true, code: 0, says: "(checked by cosign)"},
		"cosign refuses":         {code: 2, says: "needs openssl, which is not installed"},
		"cosign refuses ed25519": {ed25519: true, code: 1, says: "STOP, do not trust this bundle"},
	} {
		t.Run(name, func(t *testing.T) {
			r := newScriptRun(t, signedKMSBundle(1))
			var stubDir string
			for _, kv := range slices.Backward(r.env) {
				if path, ok := strings.CutPrefix(kv, "PATH="); ok {
					stubDir, _, _ = strings.Cut(path, string(os.PathListSeparator))
					break
				}
			}
			r.env = append(r.env, "PATH="+stubDir+string(os.PathListSeparator)+bin)
			if !tc.good {
				r.env = append(r.env, "STUB_SIGNATURE=other")
			}
			if tc.ed25519 {
				pub := filepath.Join(t.TempDir(), "operator.pub")
				if err := os.WriteFile(pub, pem.EncodeToMemory(&pem.Block{Type: "PUBLIC KEY", Bytes: der}), 0o600); err != nil {
					t.Fatalf("write public key: %v", err)
				}
				r.args[2] = pub
			}
			out, err := r.run()
			if code := exitCode(err); code != tc.code || !strings.Contains(out, tc.says) {
				t.Errorf("exit %d, want %d and %q:\n%s", code, tc.code, tc.says, out)
			}
		})
	}
}

// Every way an earlier form of these instructions passed an altered or
// incomplete bundle, and the neighbouring ones.
func TestVerifyExportScript_Refuses(t *testing.T) {
	requireRecipeTools(t, os.Getenv("CI") != "")
	// cosign fails with this answer, whatever it was given.
	refusal := func(msg string) func(*scriptRun) {
		return func(r *scriptRun) { r.env = append(r.env, "STUB_ERROR="+msg) }
	}
	const noMatch, gcp = "cosign did not verify the signature", "failed to verify for fixed version: "
	signed := signedKMSBundle(1)
	real := signed.Signature.Digest
	m := fourDocuments()
	edited := append([]BundleMember{newMember("ssp.json", "", []byte(editedSSP))}, m[1:]...)
	forged := digestOf(edited, 1)
	// The signed lines, as a bundle could ship them.
	var lines []string
	for _, x := range m {
		lines = append(lines, x.Filename+":"+x.SHA256)
	}
	lines = append(lines, "freeze_revision:1:"+signed.RevisionHash)
	slices.Sort(lines)
	originalLines := strings.Join(lines, "\n") + "\n"

	const (
		mismatch = "ssp.json does not match the hash in manifest.json"
		differ   = "differ from what was signed"
		notFour  = "manifest.json does not list exactly four documents"
		noSSP    = "ssp.json is missing or is not a regular file"
	)
	cases := map[string]struct {
		reason string
		attack func(r *scriptRun)
	}{
		"edited document":          {mismatch, func(r *scriptRun) { r.write("ssp.json", editedSSP) }},
		"edited document and hash": {differ, func(r *scriptRun) { r.editSSP() }},
		"edited document, hash and digest": {"cosign did not verify the signature", func(r *scriptRun) {
			r.editSSP()
			r.replace(real, forged)
		}},
		"missing document named by a newline filename": {"assessment-results.json is missing", func(r *scriptRun) {
			if err := os.Remove(filepath.Join(r.dir, "assessment-results.json")); err != nil {
				t.Fatalf("remove: %v", err)
			}
			r.replace(`"poam.json"`, `"assessment-results.json:`+m[2].SHA256+`\npoam.json"`)
		}},
		"signature shadowed by Signature": {differ, func(r *scriptRun) {
			r.editSSP()
			r.replace(`"signature": {`, `"Signature": {"digest": "`+real+`"},
  "signature": {`)
		}},
		"members shadowed by Members": {differ, func(r *scriptRun) {
			old, _ := r.editSSP()
			r.replace(`"members": [`, `"Members": [{"filename": "ssp.json", "sha256": "`+old+`"}],
  "members": [`)
		}},
		"carriage return on a hash": {mismatch, func(r *scriptRun) {
			old, _ := r.editSSP()
			r.replace(newMember("ssp.json", "", []byte(editedSSP)).SHA256, old+`\r`)
		}},
		"freeze line inside a hash": {mismatch, func(r *scriptRun) {
			old, edit := r.editSSP()
			r.replace(edit, old+`\nfreeze_revision:1:`+signed.RevisionHash)
			r.replace(`"freeze_revision": 1,`, "")
			r.replace(`"revision_hash": "`+signed.RevisionHash+`",`, "")
		}},
		"wrong digest": {differ, func(r *scriptRun) { r.replace(real, strings.Repeat("0", 64)) }},
		"digest hidden by a carriage return": {differ, func(r *scriptRun) {
			r.editSSP()
			r.replace(real, real+`\rmanifest:   `+forged)
		}},
		"empty digest": {differ, func(r *scriptRun) {
			r.editSSP()
			r.replace(real, "")
		}},
		"shipped read-only work files": {differ, func(r *scriptRun) {
			r.editSSP()
			digest, _ := hex.DecodeString(real)
			for name, content := range map[string]string{
				"lines.txt": originalLines, "lines": originalLines,
				"bundle.digest": string(digest), "digest": string(digest),
				"bundle.sig": stubSignature, "signature": stubSignature,
			} {
				r.write(name, content)
				if err := os.Chmod(filepath.Join(r.dir, name), 0o400); err != nil {
					t.Fatalf("chmod: %v", err)
				}
			}
		}},
		"relabelled revision":  {differ, func(r *scriptRun) { r.replace(`"freeze_revision": 1,`, `"freeze_revision": 2,`) }},
		"revision as a string": {"freeze_revision is not a positive whole number", func(r *scriptRun) { r.replace(`"freeze_revision": 1,`, `"freeze_revision": "1",`) }},
		"revision without its hash": {"must come together", func(r *scriptRun) {
			r.replace(`"revision_hash": "`+signed.RevisionHash+`",`, "")
		}},
		"empty signature": {"the signature is missing or is not base64", func(r *scriptRun) { r.replace(stubSignature, "") }},
		"two JSON documents": {"manifest.json is not one JSON object", func(r *scriptRun) {
			raw, _ := os.ReadFile(filepath.Join(r.dir, ManifestFilename))
			r.write(ManifestFilename, string(raw)+"\n{}")
		}},
		"symlinked document": {noSSP, func(r *scriptRun) {
			path := filepath.Join(r.dir, "ssp.json")
			if err := os.Rename(path, path+".orig"); err != nil {
				t.Fatalf("rename: %v", err)
			}
			if err := os.Symlink(path+".orig", path); err != nil {
				t.Fatalf("symlink: %v", err)
			}
		}},
		"Azure or Vault key refuses": {noMatch, refusal("failed vault verification")},
		"ECDSA, IEEE P1363":          {noMatch, refusal("invalid signature when validating IEEE_P1363 encoded signature")},
		"ECDSA, not a signature":     {noMatch, refusal("ecdsa: Invalid IEEE_P1363 encoded bytes")},
		"RSA key refuses":            {noMatch, refusal("crypto/rsa: verification error")},
		"ed25519 key refuses":        {noMatch, refusal("failed to verify signature")},
		"pinned GCP key, ECDSA":      {noMatch, refusal(gcp + "invalid signature when validating ASN.1 encoded signature")},
		"pinned GCP key, RSA":        {noMatch, refusal(gcp + "crypto/rsa: verification error")},
		"cosign refuses":             {"cosign did not verify the signature", func(r *scriptRun) { r.env = append(r.env, "STUB_SIGNATURE=other") }},
		"a different key": {"cosign did not verify the signature", func(r *scriptRun) {
			other := filepath.Join(t.TempDir(), "other.pub")
			if err := os.WriteFile(other, stubPublicKey(t), 0o600); err != nil {
				r.t.Fatalf("write public key: %v", err)
			}
			r.args[2] = other
		}},
		"a fifth document": {notFour, func(r *scriptRun) {
			r.write("extra.json", "{}")
			r.replace(`"members": [`, `"members": [{"filename": "extra.json", "sha256": "`+
				newMember("extra.json", "", []byte("{}")).SHA256+`"},`)
		}},
		"a document listed twice": {notFour, func(r *scriptRun) {
			r.replace(`"members": [`, `"members": [{"filename": "ssp.json", "sha256": "`+m[0].SHA256+`"},`)
		}},
		"signed revision behind a later key": {differ, func(r *scriptRun) {
			r.replace(`"freeze_revision": 1,`, `"freeze_revision": 1, "freeze_revision": 9,`)
		}},
		"directory in place of a document": {noSSP, func(r *scriptRun) {
			if err := os.Mkdir(r.remove("ssp.json"), 0o700); err != nil {
				r.t.Fatalf("mkdir: %v", err)
			}
		}},
		"FIFO in place of a document": {noSSP, func(r *scriptRun) {
			if out, err := exec.Command("mkfifo", r.remove("ssp.json")).CombinedOutput(); err != nil { //nolint:gosec // test path
				r.t.Fatalf("mkfifo: %v\n%s", err, out)
			}
		}},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			r := newScriptRun(t, signed)
			r.t = t
			tc.attack(r)
			out, err := r.run()
			if code := exitCode(err); code != 1 {
				t.Errorf("exit status %d, want 1:\n%s", code, out)
			}
			if strings.Contains(out, uncheckedLine) {
				t.Errorf("said it could not check:\n%s", out)
			}
			if strings.HasPrefix(out, "OK") || strings.Contains(out, "\nOK") {
				t.Errorf("printed OK:\n%s", out)
			}
			if !strings.Contains(out, tc.reason) {
				t.Errorf("did not give the reason %q:\n%s", tc.reason, out)
			}
			if !strings.Contains(out, "STOP, do not trust this bundle") {
				t.Errorf("did not say STOP:\n%s", out)
			}
		})
	}
}

const uncheckedLine = "could not check this bundle; do not rely on it until a run ends in OK"

// exitCode is the status a run of the script ended with, or -1.
func exitCode(err error) int {
	var exit *exec.ExitError
	switch {
	case err == nil:
		return 0
	case errors.As(err, &exit):
		return exit.ExitCode()
	}
	return -1
}

// #3317: when the check itself cannot be made, the script says so with its own
// exit status, and never that the bundle is bad or good.
func TestVerifyExportScript_CouldNotCheck(t *testing.T) {
	requireRecipeTools(t, os.Getenv("CI") != "")
	// cosign's own words for each, abbreviated.
	cosignSays := func(msg string) func(*scriptRun) {
		return func(r *scriptRun) { r.env = append(r.env, "STUB_ERROR="+msg) }
	}
	cases := map[string]struct {
		reason  string
		arrange func(r *scriptRun)
	}{
		"mistyped key path": {"no such file or directory",
			cosignSays("loading public key: open opertor.pub: no such file or directory")},
		// A path that quotes a mismatch message is not one.
		"mismatch words in the key path": {"no such file or directory",
			cosignSays("loading public key: open crypto/rsa: verification error: no such file or directory")},
		"unreachable KMS": {"connection refused",
			cosignSays("getting public key: dial tcp 127.0.0.1:1: connect: connection refused")},
		"pinned GCP key, another failure": {"connection refused",
			cosignSays("failed to verify for fixed version: dial tcp 127.0.0.1:1: connect: connection refused")},
		// A refusal is not the answer while the other try has none.
		"refused, then no answer": {"connection refused", func(r *scriptRun) {
			r.env = append(r.env, "STUB_ERROR=failed vault verification",
				"STUB_ERROR_PUB=dial tcp 127.0.0.1:1: connect: connection refused")
		}},
		"bundle create fails": {"connection refused", func(r *scriptRun) {
			r.env = append(r.env, "STUB_ERROR_BUNDLE=loading public key: dial tcp 127.0.0.1:1: connect: connection refused")
		}},
		"no public key to be had": {"unknown key", func(r *scriptRun) { r.args[2] = "hashivault://other" }},
		"unsupported cosign": {"unknown flag",
			cosignSays("unknown flag: --rekor-threshold")},
		"embedded mode":   {"not a cosign-kms bundle", func(r *scriptRun) { r.replace(`"cosign-kms"`, `"embedded-ed25519"`) }},
		"empty key":       {"no public key given", func(r *scriptRun) { r.args[2] = "" }},
		"no key argument": {"usage: bash verify-export.sh", func(r *scriptRun) { r.args = r.args[:2] }},
		"mistyped bundle path": {"does not exist or is not a directory",
			func(r *scriptRun) { r.args[1] = filepath.Join(r.dir, "nowhere") }},
		"not the bundle directory": {"no manifest.json in the bundle directory",
			func(r *scriptRun) { r.args[1] = r.t.TempDir() }},
		"jq without regular expressions": {"lacks regular expressions", func(r *scriptRun) {
			r.stubJQ(`case "$*" in *test\(*) exit 5 ;; esac`)
		}},
		"jq crashes": {"jq failed with status 139", func(r *scriptRun) {
			r.stubJQ(`case "$*" in *members*) exit 139 ;; esac`)
		}},
		"unreadable document": {"", func(r *scriptRun) {
			if os.Getuid() == 0 {
				r.t.Skip("root reads any file")
			}
			if err := os.Chmod(filepath.Join(r.dir, "ssp.json"), 0); err != nil {
				r.t.Fatalf("chmod: %v", err)
			}
		}},
	}
	signed := signedKMSBundle(1)
	// A good bundle whose OK line cannot be written: stdout is closed.
	t.Run("OK line not written", func(t *testing.T) {
		r := newScriptRun(t, signed)
		r.args = append([]string{"-c", `exec bash "$@" >&-`, "bash"}, r.args...)
		out, err := r.run()
		if code := exitCode(err); code != 2 {
			t.Errorf("exit status %d, want 2:\n%s", code, out)
		}
		if !strings.HasSuffix(out, uncheckedLine+"\n") {
			t.Errorf("want the could-not-check line:\n%s", out)
		}
	})
	// With stderr closed no message can be written, and the status stands.
	for name, tc := range map[string]struct {
		arrange func(r *scriptRun)
		want    int
	}{
		"stderr closed, could not check": {func(r *scriptRun) { r.args[2] = "" }, 2},
		"stderr closed, bad bundle":      {func(r *scriptRun) { r.write("ssp.json", editedSSP) }, 1},
		"stderr closed, cosign refuses":  {func(r *scriptRun) { r.env = append(r.env, "STUB_SIGNATURE=other") }, 1},
	} {
		t.Run(name, func(t *testing.T) {
			r := newScriptRun(t, signed)
			r.t = t
			tc.arrange(r)
			r.args = append([]string{"-c", `exec bash "$@" 2>&-`, "bash"}, r.args...)
			out, err := r.run()
			if code := exitCode(err); code != tc.want {
				t.Errorf("exit status %d, want %d:\n%s", code, tc.want, out)
			}
		})
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			r := newScriptRun(t, signed)
			r.t = t
			tc.arrange(r)
			out, err := r.run()
			if code := exitCode(err); code != 2 {
				t.Errorf("exit status %d, want 2:\n%s", code, out)
			}
			if !strings.Contains(out, tc.reason) || !strings.HasSuffix(out, uncheckedLine+"\n") {
				t.Errorf("want reason %q and the could-not-check line:\n%s", tc.reason, out)
			}
			if strings.HasPrefix(out, "OK") || strings.Contains(out, "\nOK:") || strings.Contains(out, "do not trust") {
				t.Errorf("gave a verdict:\n%s", out)
			}
		})
	}
}

// #3355: every workflow installs one cosign, and every version the guide and
// its script name is that one. The exception is the guide's passage about
// bundles signed with an older cosign, between its two markers.
func TestVerifyExportPageNamesCIsCosign(t *testing.T) {
	workflows, err := filepath.Glob("../../.github/workflows/*.yml")
	if err != nil {
		t.Fatalf("list workflows: %v", err)
	}
	release := regexp.MustCompile(`cosign-release: "(v[0-9.]+)"`)
	pins := map[string]bool{}
	for _, path := range workflows {
		for _, m := range release.FindAllStringSubmatch(readText(t, path), -1) {
			pins[m[1]] = true
		}
	}
	if len(pins) != 1 {
		t.Fatalf("workflows pin %v, want one cosign-release", pins)
	}
	var pin string
	for p := range pins {
		pin = p
	}

	doc := readText(t, verifyExportDoc)
	before, rest, found := strings.Cut(doc, "<!-- older-cosign:start -->")
	_, after, closed := strings.Cut(rest, "<!-- older-cosign:end -->")
	if !found || !closed {
		t.Fatalf("%s lacks the older-cosign markers", verifyExportDoc)
	}
	// sigstore is a library of cosign's, with versions of its own.
	version := regexp.MustCompile(`(sigstore )?\bv[0-9]+\.[0-9]+\.[0-9]+`)
	for name, text := range map[string]string{
		verifyExportDoc:    before + after,
		verifyExportScript: readText(t, verifyExportScript),
	} {
		if !strings.Contains(text, "cosign "+pin) {
			t.Errorf("%s does not name cosign %s", name, pin)
		}
		for _, v := range version.FindAllString(text, -1) {
			if !strings.HasPrefix(v, "sigstore ") && v != pin {
				t.Errorf("%s names %s, CI pins %s", name, v, pin)
			}
		}
	}
}

func readText(t *testing.T, path string) string {
	t.Helper()
	raw, err := os.ReadFile(path) //nolint:gosec // test-controlled path
	if err != nil {
		t.Fatalf("read %s: %v", path, err)
	}
	return string(raw)
}

// The page shows the script by including it, so there is one copy.
func TestVerifyExportPageIncludesScript(t *testing.T) {
	raw, err := os.ReadFile(verifyExportDoc)
	if err != nil {
		t.Fatalf("read %s: %v", verifyExportDoc, err)
	}
	for _, want := range []string{`--8<-- "audit/verify-export.sh"`, "](verify-export.sh)"} {
		if !strings.Contains(string(raw), want) {
			t.Errorf("%s does not contain %q", verifyExportDoc, want)
		}
	}
}

// recordTB captures whether requireRecipeTools skipped or failed.
type recordTB struct {
	testing.TB
	failed, skipped bool
}

func (r *recordTB) Helper() {}

func (r *recordTB) Fatalf(string, ...any) {
	r.failed = true
	runtime.Goexit()
}

func (r *recordTB) Skipf(string, ...any) {
	r.skipped = true
	runtime.Goexit()
}

// #3053 N-G: with a recipe tool missing, the check fails in CI and skips
// elsewhere.
func TestRequireRecipeTools_FailsInCIWhenToolMissing(t *testing.T) {
	t.Setenv("PATH", t.TempDir())
	for _, tc := range []struct {
		inCI               bool
		wantFail, wantSkip bool
	}{{true, true, false}, {false, false, true}} {
		r := &recordTB{TB: t}
		done := make(chan struct{})
		go func() {
			defer close(done)
			requireRecipeTools(r, tc.inCI)
		}()
		<-done
		if r.failed != tc.wantFail || r.skipped != tc.wantSkip {
			t.Errorf("inCI=%v: failed=%v skipped=%v, want failed=%v skipped=%v",
				tc.inCI, r.failed, r.skipped, tc.wantFail, tc.wantSkip)
		}
	}
}
