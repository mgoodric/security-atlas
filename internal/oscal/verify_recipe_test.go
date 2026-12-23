package oscal

import (
	"encoding/hex"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"strings"
	"testing"
)

// verifyExportDoc is the auditor's independent-verification page. Its Step 1
// bash block recomputes the signed bundle digest with stock tools.
const verifyExportDoc = "../../docs-site/docs/audit/verify-export.md"

// recipeBlock returns the bash block of verify-export.md that rebuilds the
// signed digest (the one that echoes "recomputed:").
func recipeBlock(t *testing.T) string {
	t.Helper()
	raw, err := os.ReadFile(verifyExportDoc)
	if err != nil {
		t.Fatalf("read %s: %v", verifyExportDoc, err)
	}
	for _, m := range regexp.MustCompile("(?s)```bash\n(.*?)```").FindAllStringSubmatch(string(raw), -1) {
		if strings.Contains(m[1], `echo "recomputed:`) {
			return m[1]
		}
	}
	t.Fatalf("%s: no bash block echoing recomputed:", verifyExportDoc)
	return ""
}

// recipeTools are the stock tools the verify-export recipe runs.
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

// #1742 review B3: the published stock-tools recipe must recompute exactly
// the digest bundleDigest signs, for a bundle with a freeze revision (every
// export since #1742) and for one without (exported before).
func TestVerifyExportRecipe(t *testing.T) {
	requireRecipeTools(t, os.Getenv("CI") != "")
	script := recipeBlock(t)
	members := []BundleMember{
		newMember("ssp.json", "system-security-plan", []byte(`{"ssp":1}`)),
		newMember("assessment-plan.json", "assessment-plan", []byte(`{"ap":1}`)),
		newMember("assessment-results.json", "assessment-results", []byte(`{"ar":1}`)),
		newMember("poam.json", "plan-of-action-and-milestones", []byte(`{"poam":1}`)),
	}
	cases := map[string]*Bundle{
		"revision 1":         {Members: members, FreezeRevision: 1, RevisionHash: strings.Repeat("ab", 32)},
		"amended revision 3": {Members: members, FreezeRevision: 3, RevisionHash: strings.Repeat("cd", 32), AmendReason: "late FY25 results"},
		"pre-#1742 bundle":   {Members: members},
	}
	for name, b := range cases {
		t.Run(name, func(t *testing.T) {
			digest := bundleDigest(b)
			b.Signature = Signature{Digest: hex.EncodeToString(digest[:])}
			man, err := json.Marshal(b.Manifest())
			if err != nil {
				t.Fatalf("marshal manifest: %v", err)
			}
			dir := t.TempDir()
			if err := os.WriteFile(filepath.Join(dir, "manifest.json"), man, 0o600); err != nil {
				t.Fatalf("write manifest: %v", err)
			}
			cmd := exec.Command("bash", "-euo", "pipefail", "-c", script)
			cmd.Dir = dir
			out, err := cmd.CombinedOutput()
			if err != nil {
				t.Fatalf("recipe: %v\n%s", err, out)
			}
			got := map[string]string{}
			for _, line := range strings.Split(string(out), "\n") {
				if k, v, ok := strings.Cut(line, ":"); ok {
					got[strings.TrimSpace(k)] = strings.TrimSpace(v)
				}
			}
			if got["recomputed"] == "" || got["recomputed"] != got["manifest"] {
				t.Fatalf("recipe recomputed %q, manifest digest %q\n%s", got["recomputed"], got["manifest"], out)
			}
		})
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

// The digest block alone trusts the manifest's own names and hashes, so the
// page's member-check block must refuse an edited file and a dropped member.
func TestVerifyExportRecipeChecksMembers(t *testing.T) {
	requireRecipeTools(t, os.Getenv("CI") != "")
	raw, err := os.ReadFile(verifyExportDoc)
	if err != nil {
		t.Fatalf("read %s: %v", verifyExportDoc, err)
	}
	var script string
	for _, m := range regexp.MustCompile("(?s)```bash\n(.*?)```").FindAllStringSubmatch(string(raw), -1) {
		if strings.Contains(m[1], `echo "members:`) {
			script = m[1]
		}
	}
	if script == "" {
		t.Fatalf("%s: no bash block echoing members:", verifyExportDoc)
	}
	run := func(b *Bundle, edit string, doctor ...func(man map[string]any)) (string, error) {
		b.Signature = Signature{Algorithm: "ed25519", Signature: "00"}
		dir := t.TempDir()
		if _, err := b.WriteBundle(dir); err != nil {
			t.Fatalf("write bundle: %v", err)
		}
		if edit != "" {
			if err := os.WriteFile(filepath.Join(dir, edit), []byte(`{"edited":true}`), 0o600); err != nil {
				t.Fatalf("edit: %v", err)
			}
		}
		for _, f := range doctor {
			path := filepath.Join(dir, ManifestFilename)
			raw, err := os.ReadFile(path)
			if err != nil {
				t.Fatalf("read manifest: %v", err)
			}
			var man map[string]any
			if err := json.Unmarshal(raw, &man); err != nil {
				t.Fatalf("parse manifest: %v", err)
			}
			f(man)
			if raw, err = json.Marshal(man); err != nil {
				t.Fatalf("marshal manifest: %v", err)
			}
			if err := os.WriteFile(path, raw, 0o600); err != nil {
				t.Fatalf("write manifest: %v", err)
			}
		}
		cmd := exec.Command("bash", "-c", script)
		cmd.Dir = dir
		out, err := cmd.CombinedOutput()
		return string(out), err
	}

	m := fourDocuments()
	if out, err := run(&Bundle{Members: m}, ""); err != nil || !strings.Contains(out, "members: OK") || strings.Count(out, ".json: OK") != 4 {
		t.Errorf("intact bundle: err=%v\n%s", err, out)
	}
	if out, err := run(&Bundle{Members: m}, "ssp.json"); err == nil {
		t.Errorf("an edited member passed:\n%s", out)
	}
	// sha256sum skips a line it cannot parse, so a doctored hash must not
	// let its edited file go unchecked. Neither edit moves the digest.
	ssp := func(man map[string]any) map[string]any {
		return man["members"].([]any)[0].(map[string]any)
	}
	for name, doctor := range map[string]func(map[string]any){
		"carriage return on the hash": func(man map[string]any) {
			ssp(man)["sha256"] = m[0].SHA256 + "\r"
		},
		"freeze line inside the hash": func(man map[string]any) {
			ssp(man)["sha256"] = m[0].SHA256 + "\nfreeze_revision:1:abcd"
			delete(man, "freeze_revision")
			delete(man, "revision_hash")
		},
	} {
		b := &Bundle{Members: m, FreezeRevision: 1, RevisionHash: "abcd"}
		if out, err := run(b, "ssp.json", doctor); err == nil || strings.Contains(out, "members: OK") {
			t.Errorf("%s: an edited member passed:\n%s", name, out)
		}
	}
	poam := m[3]
	poam.Filename = "assessment-results.json:" + m[2].SHA256 + "\npoam.json"
	if out, err := run(&Bundle{Members: []BundleMember{m[0], m[1], poam}}, ""); err == nil || !strings.Contains(out, "members: STOP") {
		t.Errorf("a dropped member was not flagged:\n%s", out)
	}
}

// Step 2 checks a signature over a digest, so a digest that differs from the
// recorded one must fail Step 1, and Step 2 must use the recomputed one.
func TestVerifyExportRecipeChecksDigest(t *testing.T) {
	requireRecipeTools(t, os.Getenv("CI") != "")
	b := &Bundle{Members: fourDocuments()}
	digest := bundleDigest(b)
	real := hex.EncodeToString(digest[:])
	other := strings.Repeat("0", len(real))
	for name, recorded := range map[string]string{
		"plain mismatch": other,
		// A terminal shows only what follows the carriage return.
		"original hidden before a carriage return": other + "\rmanifest:   " + real,
	} {
		b.Signature = Signature{Digest: recorded}
		man, err := json.Marshal(b.Manifest())
		if err != nil {
			t.Fatalf("marshal manifest: %v", err)
		}
		dir := t.TempDir()
		if err := os.WriteFile(filepath.Join(dir, ManifestFilename), man, 0o600); err != nil {
			t.Fatalf("write manifest: %v", err)
		}
		cmd := exec.Command("bash", "-c", recipeBlock(t))
		cmd.Dir = dir
		if out, err := cmd.CombinedOutput(); err == nil || strings.Contains(string(out), "digest: OK") {
			t.Errorf("%s: passed:\n%s", name, out)
		}
	}

	raw, err := os.ReadFile(verifyExportDoc)
	if err != nil {
		t.Fatalf("read %s: %v", verifyExportDoc, err)
	}
	var cosign int
	for _, m := range regexp.MustCompile("(?s)```bash\n(.*?)```").FindAllStringSubmatch(string(raw), -1) {
		if !strings.Contains(m[1], "cosign verify-blob") || !strings.Contains(m[1], "bundle.digest") {
			continue
		}
		cosign++
		if strings.Contains(m[1], ".signature.digest") {
			t.Errorf("the cosign block verifies the recorded digest:\n%s", m[1])
		}
	}
	if cosign == 0 {
		t.Fatal("no cosign verify-blob block found")
	}
}
