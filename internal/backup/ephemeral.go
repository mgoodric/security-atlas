package backup

import (
	"bufio"
	"io"
	"os"
	"path/filepath"
	"strings"
)

// EphemeralStorageWarning is logged, and recorded on the backup_runs row,
// when a local backup is written where removing the container removes it.
const EphemeralStorageWarning = "warning: the backup is on storage that is removed with the container; " +
	"mount a persistent volume at the backup directory, or use the s3 target"

// ephemeralTarget is a Target that can tell its artifacts will not outlive
// the container. An empty string means no warning.
type ephemeralTarget interface{ EphemeralWarning() string }

// EphemeralWarning implements ephemeralTarget from the Linux mount table.
// Where there is none (macOS, a locked-down /proc) it does not warn.
func (t *LocalTarget) EphemeralWarning() string {
	f, err := os.Open("/proc/self/mountinfo")
	if err != nil {
		return ""
	}
	defer func() { _ = f.Close() }()
	dir, err := filepath.Abs(t.dir)
	if err != nil {
		return ""
	}
	if resolved, err := filepath.EvalSymlinks(dir); err == nil {
		dir = resolved
	}
	if ephemeralMount(f, dir) {
		return EphemeralStorageWarning
	}
	return ""
}

// ephemeralMount reports whether the mount holding dir, read from a
// mountinfo(5) table, is a container's writable layer (overlay), a tmpfs, or
// a Kubernetes emptyDir.
func ephemeralMount(mountinfo io.Reader, dir string) bool {
	best, ephemeral := -1, false
	sc := bufio.NewScanner(mountinfo)
	sc.Buffer(make([]byte, 64*1024), 1024*1024)
	for sc.Scan() {
		before, after, ok := strings.Cut(sc.Text(), " - ")
		fields, tail := strings.Fields(before), strings.Fields(after)
		if !ok || len(fields) < 5 || len(tail) < 1 {
			continue
		}
		root, point, fstype := fields[3], unescapeMount(fields[4]), tail[0]
		if point != "/" && dir != point && !strings.HasPrefix(dir, point+"/") {
			continue
		}
		// ">=": a later mount on the same point hides the earlier one.
		if len(point) >= best {
			best = len(point)
			ephemeral = strings.Contains(fstype, "overlay") || fstype == "tmpfs" ||
				strings.Contains(root, "kubernetes.io~empty-dir")
		}
	}
	return ephemeral
}

// unescapeMount undoes the octal escapes mountinfo uses in paths.
func unescapeMount(s string) string {
	return strings.NewReplacer(`\040`, " ", `\011`, "\t", `\012`, "\n", `\134`, `\`).Replace(s)
}
