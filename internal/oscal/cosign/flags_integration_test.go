//go:build integration

package cosign

import (
	"os/exec"
	"strings"
	"testing"
)

// #3371: ask the installed (CI-pinned) cosign about every flag the repo
// passes. A pin bump that drops one fails here, naming the replacement, and so
// does one that newly deprecates one. `--help` hides deprecated flags, but
// parsing one still prints a notice, and an unknown flag is an error.
func TestIntegration_PinnedCosignTakesEveryFlag(t *testing.T) {
	requireCosign(t)

	// The control: without it, a cosign that ignored unknown flags under
	// --help would pass every row.
	if out, err := exec.Command(DefaultBinary, "sign-blob", "--no-such-flag=1", "--help").CombinedOutput(); err == nil {
		t.Fatalf("cosign accepted a made-up flag, so this test proves nothing:\n%s", out)
	}

	for _, f := range cosignFlags {
		t.Run(f.cmd+"/"+f.name, func(t *testing.T) {
			t.Parallel()
			out, err := exec.Command(DefaultBinary, f.cmd, f.name+"="+f.value, "--help").CombinedOutput()
			if err != nil {
				replacement := f.replacement
				if replacement == "" {
					replacement = "none recorded"
				}
				t.Fatalf("the pinned cosign no longer takes `%s %s`. Replacement: %s\n%s",
					f.cmd, f.name, replacement, out)
			}
			deprecated := strings.Contains(string(out), "Flag "+f.name+" has been deprecated")
			if deprecated != (f.replacement != "") {
				t.Errorf("`%s %s`: deprecated by the pinned cosign = %v, but cosignFlags says %v; "+
					"update the table and the plan in docs/audit-log/3371-cosign-scratch-run-decisions.md\n%s",
					f.cmd, f.name, deprecated, f.replacement != "", out)
			}
		})
	}
}
