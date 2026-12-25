package cosign

import (
	"crypto/sha256"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
)

const ciInstaller = "scripts/install-ci-cosign.sh"

// CI tests with the cosign that release signing uses (#3496).
func TestCIInstallsTheReleaseCosign(t *testing.T) {
	want := ""
	for _, s := range readWorkflow(t, "release.yml").Jobs["goreleaser"].Steps {
		if v, ok := s.With["cosign-release"].(string); ok {
			want = v
		}
	}
	if want == "" || !strings.Contains(repoFile(t, ciInstaller), "\nVERSION="+want+"\n") {
		t.Errorf("%s does not pin release.yml's cosign %q", ciInstaller, want)
	}
}

// The CI installer, with its pinned checksum swapped for that of a stand-in
// binary and curl and sleep stubbed.
func TestCIInstallCosign(t *testing.T) {
	const good, bad = "the pinned binary\n", "another binary\n"
	pin := regexp.MustCompile(`(?m)^SHA256=[0-9a-f]{64}$`)
	source := repoFile(t, ciInstaller)
	if !pin.MatchString(source) {
		t.Fatalf("%s has no SHA256= line", ciInstaller)
	}
	script := pin.ReplaceAllString(source, fmt.Sprintf("SHA256=%x", sha256.Sum256([]byte(good))))

	// curl answers with the next line of $PLAN: an exit status, or "good" or
	// "bad" for the file it writes.
	const curl = `#!/bin/sh
echo x >>"$CALLS"
step=$(sed -n "$(grep -c x "$CALLS")p" "$PLAN")
while [ "$1" != -o ]; do shift; done
case $step in
good) printf 'the pinned binary\n' >"$2" ;;
bad) printf 'another binary\n' >"$2" ;;
*) printf 'partial' >"$2"; exit "${step:-22}" ;;
esac
`
	for _, c := range []struct {
		name, cached, runner string
		plan                 []string
		from                 string // "" means the script must fail
		curls                int
	}{
		{name: "cache hit", cached: good, from: "cache"},
		{name: "altered cache is downloaded again", cached: bad, plan: []string{"good"}, from: "download", curls: 1},
		{name: "runner has the pinned binary", runner: good, from: "runner"},
		{name: "runner has another binary", runner: bad, plan: []string{"good"}, from: "download", curls: 1},
		{name: "server errors, then the file", plan: []string{"22", "22", "22", "good"}, from: "download", curls: 4},
		{name: "server stays down", plan: []string{"22", "22", "22", "22", "22"}, curls: 5},
		{name: "download never matches", cached: bad, runner: bad, plan: []string{"bad", "bad", "bad", "bad", "bad"}, curls: 5},
	} {
		t.Run(c.name, func(t *testing.T) {
			dir := t.TempDir()
			write := func(name, body string) string {
				path := filepath.Join(dir, name)
				if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(path, []byte(body), 0o700); err != nil { //nolint:gosec // test stubs
					t.Fatal(err)
				}
				return path
			}
			write("bin/curl", curl)
			write("bin/sleep", "#!/bin/sh\necho \"$1\" >>\"$SLEEPS\"\n")
			if c.runner != "" {
				write("bin/cosign", c.runner)
			}
			if c.cached != "" {
				write("home/.cache/atlas-cosign/cosign", c.cached)
			}
			cmd := exec.Command("bash", write("install.sh", script))
			// Only the system directories, so no cosign of this machine's counts.
			cmd.Env = []string{
				"PATH=" + filepath.Join(dir, "bin") + ":/usr/bin:/bin:/sbin",
				"HOME=" + filepath.Join(dir, "home"),
				"GITHUB_PATH=" + filepath.Join(dir, "path"),
				"CALLS=" + write("calls", ""),
				"SLEEPS=" + write("sleeps", ""),
				"PLAN=" + write("plan", strings.Join(c.plan, "\n")+"\n"),
			}
			out, err := cmd.CombinedOutput()
			read := func(name string) string {
				b, _ := os.ReadFile(filepath.Join(dir, name))
				return string(b)
			}
			if got := strings.Count(read("calls"), "x"); got != c.curls {
				t.Errorf("curl ran %d times, want %d\n%s", got, c.curls, out)
			}
			installed := read("home/.cache/atlas-cosign/cosign")
			if c.from == "" {
				if err == nil || installed != "" || read("path") != "" {
					t.Errorf("err %v, installed %q, PATH %q; want a failure that installs nothing\n%s", err, installed, read("path"), out)
				}
				if got := read("sleeps"); got != "10\n30\n60\n120\n" {
					t.Errorf("waits %q, want 10, 30, 60, 120", got)
				}
				return
			}
			if err != nil || installed != good {
				t.Fatalf("err %v, installed %q\n%s", err, installed, out)
			}
			if want := filepath.Join(dir, "home/.cache/atlas-cosign") + "\n"; read("path") != want {
				t.Errorf("GITHUB_PATH %q, want %q", read("path"), want)
			}
			if !strings.Contains(string(out), "from the "+c.from+",") {
				t.Errorf("want source %s\n%s", c.from, out)
			}
		})
	}
}
