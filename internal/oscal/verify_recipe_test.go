package oscal

import (
	"encoding/hex"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"
)

// verifyExportDoc is the auditor's independent-verification page and
// verifyExportScript the script it shows and links to.
const (
	verifyExportDoc    = "../../docs-site/docs/audit/verify-export.md"
	verifyExportScript = "../../docs-site/docs/audit/verify-export.sh"
)

// stubCosign stands in for cosign with one real signature: it succeeds only
// for the key, signature and digest bytes named in its environment.
const stubCosign = `#!/usr/bin/env bash
[ "$1" = verify-blob ] && [ "$2" = --key ] && [ "$3" = "$STUB_KEY" ] &&
  [ "$4" = --signature ] && [ "$(cat "$5")" = "$STUB_SIGNATURE" ] &&
  [ "$6" = --insecure-ignore-tlog=true ] && cmp -s "$7" "$STUB_BLOB" || exit 1
echo "Verified OK" >&2
`

const stubSignature = "c2lnbmVkK2J5L3RoZQ=="

// recipeTools are the stock tools verify-export.sh runs.
var recipeTools = []string{"bash", "jq", "sha256sum"}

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
	script, err := filepath.Abs(verifyExportScript)
	if err != nil {
		t.Fatalf("abs: %v", err)
	}
	return &scriptRun{
		t:   t,
		dir: dir,
		env: append(os.Environ(),
			"PATH="+bin+string(os.PathListSeparator)+os.Getenv("PATH"),
			"STUB_KEY=operator.pub", "STUB_SIGNATURE="+stubSignature, "STUB_BLOB="+blob),
		args: []string{script, dir, "operator.pub"},
	}
}

func (r *scriptRun) run() (string, error) {
	cmd := exec.Command("bash", r.args...) //nolint:gosec // test-controlled arguments
	cmd.Env = r.env
	out, err := cmd.CombinedOutput()
	return string(out), err
}

func (r *scriptRun) write(name, content string) {
	r.t.Helper()
	if err := os.WriteFile(filepath.Join(r.dir, name), []byte(content), 0o600); err != nil {
		r.t.Fatalf("write %s: %v", name, err)
	}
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
	for name, revision := range map[string]int{"revision 1": 1, "amended": 3, "pre-#1742": 0} {
		t.Run(name, func(t *testing.T) {
			r := newScriptRun(t, signedKMSBundle(revision))
			// The script writes nothing into the bundle.
			if err := os.Chmod(r.dir, 0o500); err != nil { //nolint:gosec // test dir
				t.Fatalf("chmod: %v", err)
			}
			t.Cleanup(func() { _ = os.Chmod(r.dir, 0o700) }) //nolint:gosec // test dir
			out, err := r.run()
			if err != nil || !strings.HasPrefix(out, "OK: ") || strings.Count(out, "\n") != 1 {
				t.Fatalf("err=%v, want a single OK line, got:\n%s", err, out)
			}
		})
	}
}

// Every way an earlier form of these instructions passed an altered or
// incomplete bundle, and the neighbouring ones.
func TestVerifyExportScript_Refuses(t *testing.T) {
	requireRecipeTools(t, os.Getenv("CI") != "")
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

	cases := map[string]func(r *scriptRun){
		"edited document":          func(r *scriptRun) { r.write("ssp.json", editedSSP) },
		"edited document and hash": func(r *scriptRun) { r.editSSP() },
		"edited document, hash and digest": func(r *scriptRun) {
			r.editSSP()
			r.replace(real, forged)
		},
		"missing document named by a newline filename": func(r *scriptRun) {
			if err := os.Remove(filepath.Join(r.dir, "assessment-results.json")); err != nil {
				t.Fatalf("remove: %v", err)
			}
			r.replace(`"poam.json"`, `"assessment-results.json:`+m[2].SHA256+`\npoam.json"`)
		},
		"signature shadowed by Signature": func(r *scriptRun) {
			r.editSSP()
			r.replace(`"signature": {`, `"Signature": {"digest": "`+real+`"},
  "signature": {`)
		},
		"members shadowed by Members": func(r *scriptRun) {
			old, _ := r.editSSP()
			r.replace(`"members": [`, `"Members": [{"filename": "ssp.json", "sha256": "`+old+`"}],
  "members": [`)
		},
		"carriage return on a hash": func(r *scriptRun) {
			old, _ := r.editSSP()
			r.replace(newMember("ssp.json", "", []byte(editedSSP)).SHA256, old+`\r`)
		},
		"freeze line inside a hash": func(r *scriptRun) {
			old, edit := r.editSSP()
			r.replace(edit, old+`\nfreeze_revision:1:`+signed.RevisionHash)
			r.replace(`"freeze_revision": 1,`, "")
			r.replace(`"revision_hash": "`+signed.RevisionHash+`",`, "")
		},
		"wrong digest": func(r *scriptRun) { r.replace(real, strings.Repeat("0", 64)) },
		"digest hidden by a carriage return": func(r *scriptRun) {
			r.editSSP()
			r.replace(real, real+`\rmanifest:   `+forged)
		},
		"empty digest": func(r *scriptRun) {
			r.editSSP()
			r.replace(real, "")
		},
		"shipped read-only work files": func(r *scriptRun) {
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
		},
		"relabelled revision":  func(r *scriptRun) { r.replace(`"freeze_revision": 1,`, `"freeze_revision": 2,`) },
		"revision as a string": func(r *scriptRun) { r.replace(`"freeze_revision": 1,`, `"freeze_revision": "1",`) },
		"revision without its hash": func(r *scriptRun) {
			r.replace(`"revision_hash": "`+signed.RevisionHash+`",`, "")
		},
		"empty signature": func(r *scriptRun) { r.replace(stubSignature, "") },
		"two JSON documents": func(r *scriptRun) {
			raw, _ := os.ReadFile(filepath.Join(r.dir, ManifestFilename))
			r.write(ManifestFilename, string(raw)+"\n{}")
		},
		"symlinked document": func(r *scriptRun) {
			path := filepath.Join(r.dir, "ssp.json")
			if err := os.Rename(path, path+".orig"); err != nil {
				t.Fatalf("rename: %v", err)
			}
			if err := os.Symlink(path+".orig", path); err != nil {
				t.Fatalf("symlink: %v", err)
			}
		},
		"embedded mode":      func(r *scriptRun) { r.replace(`"cosign-kms"`, `"embedded-ed25519"`) },
		"cosign refuses":     func(r *scriptRun) { r.env = append(r.env, "STUB_SIGNATURE=other") },
		"a different key":    func(r *scriptRun) { r.args[2] = "other.pub" },
		"empty key":          func(r *scriptRun) { r.args[2] = "" },
		"no key argument":    func(r *scriptRun) { r.args = r.args[:2] },
		"no bundle there":    func(r *scriptRun) { r.args[1] = filepath.Join(r.dir, "nowhere") },
		"cosign not on PATH": func(r *scriptRun) { r.env = append(r.env, "PATH=/usr/bin:/bin:/sbin") },
	}
	for name, attack := range cases {
		t.Run(name, func(t *testing.T) {
			r := newScriptRun(t, signed)
			r.t = t
			attack(r)
			out, err := r.run()
			if err == nil {
				t.Errorf("exit status 0:\n%s", out)
			}
			if strings.HasPrefix(out, "OK") || strings.Contains(out, "\nOK") {
				t.Errorf("printed OK:\n%s", out)
			}
			if !strings.Contains(out, "STOP, do not trust this bundle") {
				t.Errorf("did not say STOP:\n%s", out)
			}
		})
	}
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
