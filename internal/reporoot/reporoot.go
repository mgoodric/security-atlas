// Package reporoot locates the module root for tests that read files from the
// checkout.
//
// It starts from the working directory, which `go test` sets to the directory
// of the package under test. runtime.Caller cannot be used for this: under
// -trimpath it reports a module path, not a path on disk.
package reporoot

import (
	"errors"
	"os"
	"path/filepath"
	"testing"
)

// Find returns the nearest directory at or above the working directory that
// holds go.mod.
func Find() (string, error) {
	dir, err := os.Getwd()
	if err != nil {
		return "", err
	}
	for {
		if _, err := os.Stat(filepath.Join(dir, "go.mod")); err == nil {
			return dir, nil
		}
		parent := filepath.Dir(dir)
		if parent == dir {
			return "", errors.New("reporoot: no go.mod at or above the working directory")
		}
		dir = parent
	}
}

// Dir is Find for tests: it fails t when there is no module root.
func Dir(t testing.TB) string {
	t.Helper()
	dir, err := Find()
	if err != nil {
		t.Fatal(err)
	}
	return dir
}
