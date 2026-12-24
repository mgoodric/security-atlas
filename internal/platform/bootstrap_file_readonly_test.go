package platform

import (
	"errors"
	"os"
	"path/filepath"
	"syscall"
	"testing"
)

// A read-only file system can answer EROFS to a rename or remove of a file
// that is not there. A real one needs a mount, so the two calls are stubbed.
func TestDeleteTokenFile_ReadOnlyFileSystem(t *testing.T) {
	t.Parallel()
	rename := func(string, string) error { return syscall.EROFS }
	remove := func(string) error { return syscall.EROFS }
	cases := map[string]struct {
		onDisk  string
		wantErr bool
	}{
		"nothing on disk": {},
		"file present":    {onDisk: BootstrapTokenFile, wantErr: true},
		"only the copy":   {onDisk: BootstrapTokenFile + ".consuming", wantErr: true},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			dir := t.TempDir()
			if tc.onDisk != "" {
				if err := os.WriteFile(filepath.Join(dir, tc.onDisk), []byte("sample"), 0o600); err != nil {
					t.Fatal(err)
				}
			}
			err := deleteTokenFile(filepath.Join(dir, BootstrapTokenFile), nil, rename, remove)
			if tc.wantErr != errors.Is(err, syscall.EROFS) || (!tc.wantErr && err != nil) {
				t.Fatalf("err = %v; want EROFS: %t", err, tc.wantErr)
			}
		})
	}
}
