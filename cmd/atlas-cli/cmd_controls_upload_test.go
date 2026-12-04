package main

import (
	"bytes"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/mgoodric/security-atlas/internal/control"
)

// writeNamedBundle writes <root>/<name>/control.yaml with a manual bundle.
func writeNamedBundle(t *testing.T, root, name string) string {
	t.Helper()
	dir := filepath.Join(root, name)
	if err := os.MkdirAll(dir, 0o750); err != nil {
		t.Fatal(err)
	}
	y := "bundle_schema_version: \"1\"\nbundle_id: " + name + "\ntitle: " + name + "\nanchor_fit: none\nanchor_fit_note: no SCF control fits\nimplementation_type: manual_attested\n"
	if err := os.WriteFile(filepath.Join(dir, "control.yaml"), []byte(y), 0o600); err != nil {
		t.Fatal(err)
	}
	return dir
}

// #3129: a folder of two bundles uploads both and prints the summary.
func TestControlsUpload_FolderUploadsEachBundle(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	a := writeNamedBundle(t, root, "bundle-a")
	b := writeNamedBundle(t, root, "bundle-b")
	// A plain subdirectory without a control.yaml is skipped; a hidden one
	// (.git) is not counted.
	for _, d := range []string{"notes", ".git"} {
		if err := os.MkdirAll(filepath.Join(root, d), 0o750); err != nil {
			t.Fatal(err)
		}
	}
	var got []string
	var out bytes.Buffer
	err := runControlsUpload(&out, root, func(p string) error { got = append(got, p); return nil })
	if err != nil {
		t.Fatalf("upload: %v", err)
	}
	if len(got) != 2 || got[0] != a || got[1] != b {
		t.Errorf("uploaded %v, want [%s %s]", got, a, b)
	}
	if want := a + ": uploaded\n" + b + ": uploaded\nuploaded 2, skipped 1, failed 0\n"; out.String() != want {
		t.Errorf("summary = %q, want %q", out.String(), want)
	}
}

// One bad bundle is reported and fails the run; the good one still uploads.
func TestControlsUpload_FolderReportsBadBundleAndExitsNonZero(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	good := writeNamedBundle(t, root, "bundle-a-good")
	bad := writeNamedBundle(t, root, "bundle-b-bad")
	if err := os.WriteFile(filepath.Join(bad, "control.yaml"), []byte("not: [valid"), 0o600); err != nil {
		t.Fatal(err)
	}
	var got []string
	var out bytes.Buffer
	err := runControlsUpload(&out, root, func(p string) error { got = append(got, p); return nil })
	if err == nil {
		t.Fatal("want a non-nil error when a bundle fails")
	}
	if !strings.Contains(err.Error(), bad) {
		t.Errorf("error does not name the bad bundle: %v", err)
	}
	if len(got) != 1 || got[0] != good {
		t.Errorf("uploaded %v, want only %s", got, good)
	}
	// The bad bundle fails local validation: its line carries the path and a
	// reason on one line, and the good bundle's line precedes it.
	lines := strings.Split(strings.TrimRight(out.String(), "\n"), "\n")
	if len(lines) != 3 || lines[0] != good+": uploaded" ||
		!strings.HasPrefix(lines[1], bad+": failed: ") || lines[2] != "uploaded 1, skipped 0, failed 1" {
		t.Errorf("output = %q", out.String())
	}
}

// A server-side failure on one bundle does not stop the rest.
func TestControlsUpload_FolderContinuesPastUploadError(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	writeNamedBundle(t, root, "bundle-a")
	b := writeNamedBundle(t, root, "bundle-b")
	var got []string
	var out bytes.Buffer
	err := runControlsUpload(&out, root, func(p string) error {
		got = append(got, p)
		if p == b {
			return errors.New("HTTP 500")
		}
		return nil
	})
	if err == nil || len(got) != 2 {
		t.Fatalf("err=%v got=%v, want error and both attempted", err, got)
	}
	a := filepath.Join(root, "bundle-a")
	if want := a + ": uploaded\n" + b + ": failed: HTTP 500\nuploaded 1, skipped 0, failed 1\n"; out.String() != want {
		t.Errorf("summary = %q, want %q", out.String(), want)
	}
}

// A single-bundle path behaves as before: the error comes back unwrapped and
// no summary is printed.
func TestControlsUpload_SingleBundleUnchanged(t *testing.T) {
	t.Parallel()
	dir := writeNamedBundle(t, t.TempDir(), "bundle-solo")
	var out bytes.Buffer
	called := 0
	if err := runControlsUpload(&out, dir, func(string) error { called++; return nil }); err != nil {
		t.Fatal(err)
	}
	if called != 1 || out.Len() != 0 {
		t.Errorf("called=%d out=%q, want 1 call and no output", called, out.String())
	}
	sentinel := errors.New("HTTP 500")
	err := runControlsUpload(&out, dir, func(string) error { return sentinel })
	if err != sentinel {
		t.Errorf("err = %v, want the upload error returned as is", err)
	}
	if out.Len() != 0 {
		t.Errorf("single bundle printed %q", out.String())
	}
}

// #3155: a symlinked bundle directory is a bundle; a broken symlink is
// reported with its path and counted as skipped.
func TestControlsFolder_FollowsSymlinkedBundleAndReportsBrokenLink(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	realDir := writeNamedBundle(t, root, "bundle-a")
	elsewhere := t.TempDir()
	target := writeNamedBundle(t, elsewhere, "bundle-b")
	link := filepath.Join(root, "bundle-b-link")
	if err := os.Symlink(target, link); err != nil {
		t.Skipf("symlinks unavailable: %v", err)
	}
	dead := filepath.Join(root, "dead-link")
	if err := os.Symlink(filepath.Join(elsewhere, "missing"), dead); err != nil {
		t.Fatal(err)
	}

	var got []string
	var out bytes.Buffer
	if err := runControlsUpload(&out, root, func(p string) error { got = append(got, p); return nil }); err != nil {
		t.Fatalf("upload: %v", err)
	}
	if len(got) != 2 || got[0] != realDir || got[1] != link {
		t.Errorf("uploaded %v, want [%s %s]", got, realDir, link)
	}
	want := dead + ": skipped: broken symlink\n" + realDir + ": uploaded\n" + link + ": uploaded\nuploaded 2, skipped 1, failed 0\n"
	if out.String() != want {
		t.Errorf("output = %q, want %q", out.String(), want)
	}

	paths, skipped, broken, err := bundlePathsAndSkipped(root)
	if err != nil || len(paths) != 2 || skipped != 1 || len(broken) != 1 || broken[0] != dead {
		t.Errorf("bundlePathsAndSkipped = %v, %d, %v, %v", paths, skipped, broken, err)
	}
}

// A folder holding only a symlinked bundle is accepted (the bootstrap guard case).
func TestControlsFolder_OnlySymlinkedBundle(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	target := writeNamedBundle(t, t.TempDir(), "bundle-b")
	link := filepath.Join(root, "b")
	if err := os.Symlink(target, link); err != nil {
		t.Skipf("symlinks unavailable: %v", err)
	}
	paths, _, _, err := bundlePathsAndSkipped(root)
	if err != nil || len(paths) != 1 || paths[0] != link {
		t.Errorf("paths = %v, err = %v", paths, err)
	}
}

// #3155: the upload tarball of a symlinked bundle directory holds the bundle,
// and the server-side parser accepts it. A hidden broken link is not counted.
func TestBuildTarballForUpload_SymlinkedBundleDir(t *testing.T) {
	t.Parallel()
	target := writeNamedBundle(t, t.TempDir(), "bundle-b")
	link := filepath.Join(t.TempDir(), "link")
	if err := os.Symlink(target, link); err != nil {
		t.Skipf("symlinks unavailable: %v", err)
	}
	b, err := buildTarballForUpload(link)
	if err != nil {
		t.Fatalf("build: %v", err)
	}
	bundle, err := control.ParseTarball(bytes.NewReader(b))
	if err != nil {
		t.Fatalf("ParseTarball: %v", err)
	}
	if bundle.Manifest.BundleID != "bundle-b" {
		t.Errorf("bundle id = %q, want bundle-b", bundle.Manifest.BundleID)
	}
}

func TestBundlePathsAndSkipped_HiddenBrokenLinkNotCounted(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	writeNamedBundle(t, root, "bundle-a")
	if err := os.Symlink(filepath.Join(root, "missing"), filepath.Join(root, ".hidden-dead")); err != nil {
		t.Skipf("symlinks unavailable: %v", err)
	}
	_, skipped, broken, err := bundlePathsAndSkipped(root)
	if err != nil || skipped != 0 || len(broken) != 0 {
		t.Errorf("skipped=%d broken=%v err=%v, want none", skipped, broken, err)
	}
}

// #3155: validate folder mode follows a symlinked bundle and names a broken link.
func TestControlsValidate_FolderFollowsSymlinkAndNamesBrokenLink(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	writeNamedBundle(t, root, "bundle-a")
	elsewhere := t.TempDir()
	target := writeNamedBundle(t, elsewhere, "bundle-b")
	if err := os.Symlink(target, filepath.Join(root, "bundle-b-link")); err != nil {
		t.Skipf("symlinks unavailable: %v", err)
	}
	dead := filepath.Join(root, "dead-link")
	if err := os.Symlink(filepath.Join(elsewhere, "missing"), dead); err != nil {
		t.Fatal(err)
	}
	out := runValidate(t, root)
	if !strings.Contains(out, dead+": skipped: broken symlink\n") {
		t.Errorf("broken link not named:\n%s", out)
	}
	if n := strings.Count(out, "OK bundle_id="); n != 2 {
		t.Errorf("validated %d bundles, want 2:\n%s", n, out)
	}
	if !strings.Contains(out, "bundle_id=bundle-b ") {
		t.Errorf("symlinked bundle not validated:\n%s", out)
	}
}
