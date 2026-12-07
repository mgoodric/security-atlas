package main

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestPinSCFRelease(t *testing.T) {
	const head = "bundle_schema_version: \"1\"\nbundle_id: b\ntitle: T\n"
	tests := []struct {
		name    string
		src     string
		want    string
		outcome pinOutcome
		reason  string // substring of the skip reason, for pinSkipped
	}{
		{
			name:    "code without release gains the line; comments and order survive",
			src:     "# top comment\n" + head + "scf_anchor_id: IAC-06 # inline\n# keep me\nimplementation_type: manual_attested\n",
			want:    "# top comment\n" + head + "scf_anchor_id: IAC-06 # inline\nscf_release: \"2026.1\"\n# keep me\nimplementation_type: manual_attested\n",
			outcome: pinChanged,
		},
		{
			name:    "anchor on last line without trailing newline",
			src:     head + "scf_anchor_id: IAC-06",
			want:    head + "scf_anchor_id: IAC-06\nscf_release: \"2026.1\"",
			outcome: pinChanged,
		},
		{
			name:    "CRLF preserved",
			src:     "bundle_id: b\r\ntitle: T\r\nscf_anchor_id: IAC-06\r\nimplementation_type: manual_attested\r\n",
			want:    "bundle_id: b\r\ntitle: T\r\nscf_anchor_id: IAC-06\r\nscf_release: \"2026.1\"\r\nimplementation_type: manual_attested\r\n",
			outcome: pinChanged,
		},
		{
			name:    "existing release is never overwritten",
			src:     head + "scf_anchor_id: IAC-06\nscf_release: 2025.4\n",
			want:    head + "scf_anchor_id: IAC-06\nscf_release: 2025.4\n",
			outcome: pinAlreadyPinned,
		},
		{
			name:    "empty scf_release value is left alone, not duplicated",
			src:     head + "scf_anchor_id: IAC-06\nscf_release: \"\"\n",
			want:    head + "scf_anchor_id: IAC-06\nscf_release: \"\"\n",
			outcome: pinSkipped,
			reason:  "present but empty",
		},
		{
			name:    "bare scf_release key is left alone, not duplicated",
			src:     head + "scf_anchor_id: IAC-06\nscf_release:\n",
			want:    head + "scf_anchor_id: IAC-06\nscf_release:\n",
			outcome: pinSkipped,
			reason:  "present but empty",
		},
		{
			name:    "quoted empty scf_release key is left alone, not duplicated",
			src:     head + "scf_anchor_id: IAC-06\n\"scf_release\": \"\"\n",
			want:    head + "scf_anchor_id: IAC-06\n\"scf_release\": \"\"\n",
			outcome: pinSkipped,
			reason:  "present but empty",
		},
		{
			name:    "quoted scf_anchor_id key is skipped, not edited",
			src:     head + "\"scf_anchor_id\": IAC-06\n",
			want:    head + "\"scf_anchor_id\": IAC-06\n",
			outcome: pinSkipped,
			reason:  "not a plain single-line",
		},
		{
			name:    "flow-style document is skipped, not edited",
			src:     "{bundle_id: b, title: T, scf_anchor_id: IAC-06}\n",
			want:    "{bundle_id: b, title: T, scf_anchor_id: IAC-06}\n",
			outcome: pinSkipped,
			reason:  "not a plain single-line",
		},
		{
			name:    "indented comment after the anchor is not a continuation",
			src:     head + "scf_anchor_id: IAC-06\n  # why this code\nimplementation_type: manual_attested\n",
			want:    head + "scf_anchor_id: IAC-06\nscf_release: \"2026.1\"\n  # why this code\nimplementation_type: manual_attested\n",
			outcome: pinChanged,
		},
		{
			name:    "block scalar anchor with a comment-looking body is skipped",
			src:     head + "scf_anchor_id: >-\n  # IAC-06\nimplementation_type: manual_attested\n",
			want:    head + "scf_anchor_id: >-\n  # IAC-06\nimplementation_type: manual_attested\n",
			outcome: pinSkipped,
			reason:  "block scalar",
		},
		{
			name:    "tagged block scalar reaches the re-parse backstop and is skipped",
			src:     head + "scf_anchor_id: !!str >-\n  # IAC-06\nimplementation_type: manual_attested\n",
			want:    head + "scf_anchor_id: !!str >-\n  # IAC-06\nimplementation_type: manual_attested\n",
			outcome: pinSkipped,
			reason:  "did not parse back",
		},
		{
			name:    "anchored block scalar reaches the re-parse backstop and is skipped",
			src:     head + "scf_anchor_id: &a >-\n  # IAC-06\nimplementation_type: manual_attested\n",
			want:    head + "scf_anchor_id: &a >-\n  # IAC-06\nimplementation_type: manual_attested\n",
			outcome: pinSkipped,
			reason:  "did not parse back",
		},
		{
			// \S matches U+00A0 but TrimSpace strips it: the inline value is
			// empty, so the block-scalar check must not index v[0].
			name:    "non-breaking-space inline value with a continuation line does not panic",
			src:     head + "scf_anchor_id: \u00a0\n  IAC-06\nimplementation_type: manual_attested\n",
			want:    head + "scf_anchor_id: \u00a0\n  IAC-06\nimplementation_type: manual_attested\n",
			outcome: pinSkipped,
			reason:  "spans several lines",
		},
		{
			name:    "wrapped anchor value on an indented line is skipped",
			src:     head + "scf_anchor_id: IAC-06\n  continued\n",
			want:    head + "scf_anchor_id: IAC-06\n  continued\n",
			outcome: pinSkipped,
			reason:  "spans several lines",
		},
		{
			name:    "UUID anchor untouched",
			src:     head + "scf_anchor_id: 0b1f6c2e-5d3a-4f8e-9a77-1c2d3e4f5a6b\n",
			want:    head + "scf_anchor_id: 0b1f6c2e-5d3a-4f8e-9a77-1c2d3e4f5a6b\n",
			outcome: pinSkipped,
			reason:  "needs no scf_release",
		},
		{
			name:    "anchor_fit none untouched",
			src:     head + "scf_anchor_id: IAC-06\nanchor_fit: none\nanchor_fit_note: no fit\n",
			want:    head + "scf_anchor_id: IAC-06\nanchor_fit: none\nanchor_fit_note: no fit\n",
			outcome: pinSkipped,
			reason:  "anchor_fit is none",
		},
		{
			name:    "no anchor untouched",
			src:     head,
			want:    head,
			outcome: pinSkipped,
			reason:  "no scf_anchor_id",
		},
		{
			name:    "multi-line anchor value is skipped, not split",
			src:     head + "scf_anchor_id:\n  IAC-06\n",
			want:    head + "scf_anchor_id:\n  IAC-06\n",
			outcome: pinSkipped,
			reason:  "not a plain single-line",
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			got, outcome, reason, err := pinSCFRelease([]byte(tc.src), "2026.1")
			if err != nil {
				t.Fatal(err)
			}
			if outcome != tc.outcome {
				t.Errorf("outcome = %d, want %d", outcome, tc.outcome)
			}
			if tc.outcome == pinSkipped && !strings.Contains(reason, tc.reason) {
				t.Errorf("reason = %q, want it to contain %q", reason, tc.reason)
			}
			if string(got) != tc.want {
				t.Errorf("bytes:\n got %q\nwant %q", got, tc.want)
			}
			if outcome == pinChanged { // idempotent
				again, o2, _, err := pinSCFRelease(got, "2026.1")
				if err != nil || o2 != pinAlreadyPinned || !bytes.Equal(again, got) {
					t.Errorf("second run not a no-op: %v %d", err, o2)
				}
			}
		})
	}
}

func writePinBundle(t *testing.T, root, name, anchorLines string) string {
	t.Helper()
	dir := filepath.Join(root, name)
	if err := os.MkdirAll(dir, 0o750); err != nil {
		t.Fatal(err)
	}
	y := "bundle_schema_version: \"1\"\nbundle_id: " + name + "\ntitle: " + name + "\n" + anchorLines + "implementation_type: manual_attested\n"
	if err := os.WriteFile(filepath.Join(dir, "control.yaml"), []byte(y), 0o600); err != nil {
		t.Fatal(err)
	}
	return dir
}

func runPinControls(t *testing.T, sub string, args ...string) (string, error) {
	t.Helper()
	cmd := newRootCmd()
	var out bytes.Buffer
	cmd.SetArgs(append([]string{"controls", sub}, args...))
	cmd.SilenceUsage, cmd.SilenceErrors = true, true
	cmd.SetOut(&out)
	cmd.SetErr(&bytes.Buffer{})
	err := cmd.Execute()
	return out.String(), err
}

func pinSnapshot(t *testing.T, root string) map[string]string {
	t.Helper()
	m := map[string]string{}
	_ = filepath.Walk(root, func(p string, info os.FileInfo, err error) error {
		if err == nil && !info.IsDir() {
			b, _ := os.ReadFile(p) //nolint:gosec // test temp dir
			m[p] = string(b)
		}
		return nil
	})
	return m
}

func pinMapsEqual(a, b map[string]string) bool {
	if len(a) != len(b) {
		return false
	}
	for k, v := range a {
		if b[k] != v {
			return false
		}
	}
	return true
}

func TestControlsPinSCFRelease_DirDryRunRoundTripAndIdempotence(t *testing.T) {
	root := t.TempDir()
	writePinBundle(t, root, "a-needs", "scf_anchor_id: IAC-06\n")
	writePinBundle(t, root, "b-pinned", "scf_anchor_id: IAC-06\nscf_release: 2025.4\n")
	writePinBundle(t, root, "c-uuid", "scf_anchor_id: 0b1f6c2e-5d3a-4f8e-9a77-1c2d3e4f5a6b\n")

	if _, err := runPinControls(t, "validate", root); err == nil {
		t.Fatal("validate should reject a code anchor without scf_release")
	}

	before := pinSnapshot(t, root)
	out, err := runPinControls(t, "pin-scf-release", root, "--scf-release", "2026.1", "--dry-run")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out, "would change 1, already pinned 1, skipped 1") {
		t.Errorf("dry-run summary:\n%s", out)
	}
	if got := pinSnapshot(t, root); !pinMapsEqual(before, got) {
		t.Error("--dry-run wrote files")
	}

	out, err = runPinControls(t, "pin-scf-release", root, "--scf-release", "2026.1")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out, "changed 1, already pinned 1, skipped 1") {
		t.Errorf("summary:\n%s", out)
	}
	after := pinSnapshot(t, root)
	for p, b := range before {
		if strings.Contains(p, "a-needs") {
			if !strings.Contains(after[p], "scf_anchor_id: IAC-06\nscf_release: \"2026.1\"\n") {
				t.Errorf("a-needs not pinned:\n%s", after[p])
			}
		} else if after[p] != b {
			t.Errorf("%s changed", p)
		}
	}

	if _, err := runPinControls(t, "validate", root); err != nil {
		t.Fatalf("validate after pin: %v", err)
	}

	if _, err := runPinControls(t, "pin-scf-release", root, "--scf-release", "2026.1"); err != nil {
		t.Fatal(err)
	}
	if got := pinSnapshot(t, root); !pinMapsEqual(after, got) {
		t.Error("second run changed files")
	}
}

// A code anchor with anchor_fit: none is skipped (per #3160) but validate and
// upload still refuse it; the skip line must say what to do about that.
func TestControlsPinSCFRelease_AnchorFitNoneSkipSaysWhatToDo(t *testing.T) {
	root := t.TempDir()
	writePinBundle(t, root, "d-none", "scf_anchor_id: IAC-06\nanchor_fit: none\nanchor_fit_note: no fit\n")
	out, err := runPinControls(t, "pin-scf-release", root, "--scf-release", "2026.1")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out, "skipped: anchor_fit is none") || !strings.Contains(out, "still refuse") {
		t.Errorf("skip line lacks guidance:\n%s", out)
	}
	// Pins the documented limit (#3160): MissingSCFRelease ignores
	// anchor_fit, so validate still refuses this bundle after the pin.
	if _, err := runPinControls(t, "validate", root); err == nil {
		t.Error("validate accepted a code anchor with anchor_fit none and no scf_release; update the docs and this test")
	}
}

func TestControlsPinSCFRelease_DryRunNamesTheBundle(t *testing.T) {
	root := t.TempDir()
	dir := writePinBundle(t, root, "a", "scf_anchor_id: IAC-06\n")
	out, err := runPinControls(t, "pin-scf-release", dir, "--scf-release", "2026.1", "--dry-run")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out, "a: would pin scf_release: 2026.1") {
		t.Errorf("dry-run output:\n%s", out)
	}
}

func TestControlsPinSCFRelease_SingleBundleDirAndMode(t *testing.T) {
	root := t.TempDir()
	dir := writePinBundle(t, root, "a", "scf_anchor_id: IAC-06\n")
	file := filepath.Join(dir, "control.yaml")
	if err := os.Chmod(file, 0o640); err != nil {
		t.Fatal(err)
	}
	out, err := runPinControls(t, "pin-scf-release", dir, "--scf-release", "2026.1")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out, "changed 1, already pinned 0, skipped 0") {
		t.Errorf("summary:\n%s", out)
	}
	info, err := os.Stat(file)
	if err != nil {
		t.Fatal(err)
	}
	if info.Mode().Perm() != 0o640 {
		t.Errorf("mode = %v, want 0640", info.Mode().Perm())
	}
	entries, _ := os.ReadDir(dir)
	if len(entries) != 1 {
		t.Errorf("temp file left behind: %v", entries)
	}
}

func TestControlsPinSCFRelease_TarballArgErrors(t *testing.T) {
	f := filepath.Join(t.TempDir(), "b.tar.gz")
	if err := os.WriteFile(f, []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := runPinControls(t, "pin-scf-release", f, "--scf-release", "2026.1"); err == nil {
		t.Error("a .tar.gz argument should error")
	}
}

func TestControlsPinSCFRelease_MultiLineLabelFails(t *testing.T) {
	root := t.TempDir()
	dir := writePinBundle(t, root, "a", "scf_anchor_id: IAC-06\n")
	for _, label := range []string{"2026.1\nscf_anchor_id: X", "2026.1\r"} {
		if _, err := runPinControls(t, "pin-scf-release", dir, "--scf-release", label); err == nil {
			t.Errorf("label %q: want error", label)
		}
	}
	b, _ := os.ReadFile(filepath.Join(dir, "control.yaml")) //nolint:gosec // test temp dir
	if strings.Contains(string(b), "scf_release") {
		t.Errorf("file edited despite bad label:\n%s", b)
	}
}

func TestControlsPinSCFRelease_EmptyLabelFails(t *testing.T) {
	root := t.TempDir()
	writePinBundle(t, root, "a", "scf_anchor_id: IAC-06\n")
	for _, args := range [][]string{{root}, {root, "--scf-release", ""}, {root, "--scf-release", "  "}} {
		if _, err := runPinControls(t, "pin-scf-release", args...); err == nil {
			t.Errorf("args %v: want error", args)
		}
	}
}

// The re-parse is the backstop behind the line-level checks: an edit that
// lands inside a block scalar must not count as pinned.
func TestParsesPinned(t *testing.T) {
	good := "scf_anchor_id: IAC-06\nscf_release: \"2026.1\"\n"
	if !parsesPinned([]byte(good), "2026.1", "IAC-06") {
		t.Error("a correct edit should pass")
	}
	// release inserted inside a block scalar, as a naive insert would do.
	inside := "scf_anchor_id: >-\n  IAC-06\n  scf_release: \"2026.1\"\n"
	if parsesPinned([]byte(inside), "2026.1", "IAC-06") {
		t.Error("an edit inside a block scalar must fail the re-parse")
	}
	if parsesPinned([]byte("scf_anchor_id: IAC-06\nscf_release: x\nscf_release: y\n"), "x", "IAC-06") {
		t.Error("a duplicate key must fail the re-parse")
	}
}

func TestControlsPinSCFRelease_SymlinkedControlYamlStaysALink(t *testing.T) {
	root := t.TempDir()
	dir := writePinBundle(t, root, "a", "scf_anchor_id: IAC-06\n")
	file := filepath.Join(dir, "control.yaml")
	real := filepath.Join(root, "real-control.yaml")
	if err := os.Rename(file, real); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(real, file); err != nil {
		t.Fatal(err)
	}
	if _, err := runPinControls(t, "pin-scf-release", dir, "--scf-release", "2026.1"); err != nil {
		t.Fatal(err)
	}
	if fi, err := os.Lstat(file); err != nil || fi.Mode()&os.ModeSymlink == 0 {
		t.Fatalf("control.yaml is no longer a symlink: %v %v", fi, err)
	}
	b, err := os.ReadFile(real) //nolint:gosec // test temp dir
	if err != nil || !strings.Contains(string(b), "scf_release: \"2026.1\"") {
		t.Errorf("link target not pinned: %v\n%s", err, b)
	}
}
