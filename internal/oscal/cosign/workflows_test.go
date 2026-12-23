package cosign

import (
	"slices"
	"strings"
	"testing"

	"gopkg.in/yaml.v3"
)

type workflowStep struct {
	Name            string `yaml:"name"`
	Run             string `yaml:"run"`
	Uses            string `yaml:"uses"`
	If              string `yaml:"if"`
	ContinueOnError bool   `yaml:"continue-on-error"`
}

type workflowJob struct {
	If    string         `yaml:"if"`
	Env   map[string]any `yaml:"env"`
	Steps []workflowStep `yaml:"steps"`
}

type workflow struct {
	On          map[string]any         `yaml:"on"`
	Permissions map[string]string      `yaml:"permissions"`
	Jobs        map[string]workflowJob `yaml:"jobs"`
}

func readWorkflow(t *testing.T, name string) workflow {
	t.Helper()
	var w workflow
	if err := yaml.Unmarshal([]byte(repoFile(t, ".github/workflows/"+name)), &w); err != nil {
		t.Fatalf("parse %s: %v", name, err)
	}
	return w
}

// #3371: no channel tag may point at an image before its signature verified.
func TestContainerPublishTagsOnlyAfterSigning(t *testing.T) {
	steps := readWorkflow(t, "container-publish.yml").Jobs["merge"].Steps
	index := func(name string) int {
		i := slices.IndexFunc(steps, func(s workflowStep) bool { return s.Name == name })
		if i < 0 {
			t.Fatalf("merge job has no step %q", name)
		}
		return i
	}

	tag := index("Tag the signed index")
	if tag != len(steps)-1 {
		t.Errorf("tagging is step %d of %d, want last", tag+1, len(steps))
	}
	for _, name := range []string{"Sign release image digest", "Self-verify release image signature", "Attest provenance"} {
		if i := index(name); i >= tag {
			t.Errorf("%q runs after the tags move", name)
		}
	}
	for i, s := range steps {
		if s.ContinueOnError {
			t.Errorf("%q continues on error, so a failure would still reach the tags", s.Name)
		}
		if i < tag && strings.Contains(s.Run, ".tags") && strings.Contains(s.Run, "docker ") {
			t.Errorf("%q gives docker the channel tags before signing is done", s.Name)
		}
	}
	// The default `if: success()` is what stops the tags after a failure.
	if steps[tag].If != "" {
		t.Errorf("tag step has if %q, which can override the default success()", steps[tag].If)
	}
}

func TestScratchWorkflowIsHandStartedAndSeparate(t *testing.T) {
	w := readWorkflow(t, "cosign-scratch.yml")
	if _, ok := w.On["workflow_dispatch"]; !ok || len(w.On) != 1 {
		t.Errorf("triggers %v, want workflow_dispatch alone: each run writes to the public Rekor log", w.On)
	}
	if w.Permissions == nil || len(w.Permissions) != 0 {
		t.Errorf("top-level permissions %v, want {}", w.Permissions)
	}
	for name, job := range w.Jobs {
		if job.If != "github.ref == 'refs/heads/main'" {
			t.Errorf("job %s: if %q, want main only", name, job.If)
		}
	}
	text := shellComment.ReplaceAllString(repoFile(t, ".github/workflows/cosign-scratch.yml"), "")
	images := 0
	for _, line := range strings.Split(text, "\n") {
		if !strings.Contains(line, "ghcr.io/") {
			continue
		}
		images++
		if !strings.HasSuffix(strings.TrimSpace(line), "ghcr.io/mgoodric/security-atlas-cosign-scratch") {
			t.Errorf("names an image other than the scratch package: %s", line)
		}
	}
	if images == 0 || strings.Contains(text, "latest\"") || strings.Contains(text, ":latest") {
		t.Errorf("want the scratch package and no latest tag (images seen: %d)", images)
	}
}

// The scratch run proves something only while it runs the commands a release
// runs: same flags, same issuer.
func TestScratchRunsTheReleaseCosignCommands(t *testing.T) {
	flags := func(path, cmd string) []string {
		for _, m := range shellCommands(repoFile(t, path)) {
			if m[1] != cmd {
				continue
			}
			found := longFlag.FindAllString(m[0], -1)
			if strings.Contains(m[0], "--certificate-oidc-issuer") &&
				!strings.Contains(m[0], "--certificate-oidc-issuer https://token.actions.githubusercontent.com") {
				t.Errorf("%s %s: unexpected issuer: %s", path, cmd, m[0])
			}
			slices.Sort(found)
			return found
		}
		t.Fatalf("%s has no `cosign %s`", path, cmd)
		return nil
	}

	var signBlob []string
	for _, arg := range goreleaserSign(t)[1:] {
		if strings.HasPrefix(arg, "--") {
			name, _, _ := strings.Cut(arg, "=")
			signBlob = append(signBlob, name)
		}
	}
	slices.Sort(signBlob)

	const scratch = ".github/workflows/cosign-scratch.yml"
	for cmd, want := range map[string][]string{
		"sign-blob":   signBlob,
		"verify-blob": flags(".github/workflows/release.yml", "verify-blob"),
		"sign":        flags(".github/workflows/container-publish.yml", "sign"),
		"verify":      flags(".github/workflows/container-publish.yml", "verify"),
	} {
		if got := flags(scratch, cmd); !slices.Equal(got, want) {
			t.Errorf("scratch `cosign %s` flags %v, release uses %v", cmd, got, want)
		}
	}
}

// Every CI job that installs cosign also requires it, so its tests cannot
// start skipping if the install stops working.
func TestCIJobsWithCosignRequireIt(t *testing.T) {
	jobs := 0
	for name, job := range readWorkflow(t, "ci.yml").Jobs {
		installs := slices.ContainsFunc(job.Steps, func(s workflowStep) bool {
			return strings.HasPrefix(s.Uses, "sigstore/cosign-installer@")
		})
		if !installs {
			continue
		}
		jobs++
		if job.Env["ATLAS_REQUIRE_COSIGN"] != "1" {
			t.Errorf("ci.yml job %s installs cosign without ATLAS_REQUIRE_COSIGN=1", name)
		}
	}
	if jobs == 0 {
		t.Error("no ci.yml job installs cosign, so its real-binary tests run nowhere")
	}
}
