package reporoot_test

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/mgoodric/security-atlas/internal/reporoot"
)

func TestDirIsTheModuleRootOnDisk(t *testing.T) {
	root := reporoot.Dir(t)
	if !filepath.IsAbs(root) {
		t.Fatalf("root %q is not absolute", root)
	}
	for _, rel := range []string{"go.mod", "internal/reporoot/reporoot.go"} {
		if _, err := os.Stat(filepath.Join(root, rel)); err != nil {
			t.Errorf("root %q: %v", root, err)
		}
	}
}

func TestFindFailsOutsideAModule(t *testing.T) {
	t.Chdir(t.TempDir())
	if root, err := reporoot.Find(); err == nil {
		t.Fatalf("Find() = %q, want an error", root)
	}
}
