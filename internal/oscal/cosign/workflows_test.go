package cosign

import (
	"fmt"
	"maps"
	"regexp"
	"slices"
	"strings"
	"testing"

	"gopkg.in/yaml.v3"
)

type workflowStep struct {
	ID              string         `yaml:"id"`
	Name            string         `yaml:"name"`
	Run             string         `yaml:"run"`
	Uses            string         `yaml:"uses"`
	With            map[string]any `yaml:"with"`
	Env             map[string]any `yaml:"env"`
	If              string         `yaml:"if"`
	ContinueOnError bool           `yaml:"continue-on-error"`
}

type workflowJob struct {
	If              string            `yaml:"if"`
	ContinueOnError bool              `yaml:"continue-on-error"`
	Env             map[string]any    `yaml:"env"`
	Permissions     map[string]string `yaml:"permissions"`
	Steps           []workflowStep    `yaml:"steps"`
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
	rights := map[string]map[string]string{
		"blob":   {"id-token": "write"},
		"attest": {"id-token": "write", "attestations": "write"},
		"image":  {"id-token": "write", "packages": "write"},
	}
	if len(w.Jobs) != len(rights) {
		t.Errorf("%d jobs, want %d", len(w.Jobs), len(rights))
	}
	for name, want := range rights {
		if got := w.Jobs[name].Permissions; !maps.Equal(got, want) {
			t.Errorf("job %s: permissions %v, want %v", name, got, want)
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

// A green scratch run has to mean every step ran and passed. A step that
// really needs an `if` gets listed here by name, with the reason.
func TestScratchStepsCannotSkipOrSwallowAFailure(t *testing.T) {
	for name, job := range readWorkflow(t, "cosign-scratch.yml").Jobs {
		if job.ContinueOnError {
			t.Errorf("job %s continues on error", name)
		}
		for _, s := range job.Steps {
			if s.If != "" {
				t.Errorf("job %s step %q has if %q", name, s.Name, s.If)
			}
			if s.ContinueOnError {
				t.Errorf("job %s step %q continues on error", name, s.Name)
			}
			if strings.Contains(script(s), "||") {
				t.Errorf("job %s step %q uses `||`, which can swallow a failure", name, s.Name)
			}
		}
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

func findStep(t *testing.T, file, job, name string) workflowStep {
	t.Helper()
	for _, s := range readWorkflow(t, file).Jobs[job].Steps {
		if s.Name == name {
			return s
		}
	}
	t.Fatalf("%s job %s has no step %q", file, job, name)
	return workflowStep{}
}

// script is a step's shell without comments, continuation lines joined.
func script(s workflowStep) string {
	return continuation.ReplaceAllString(shellComment.ReplaceAllString(s.Run, ""), "")
}

// #3398: the scratch image job pushes and tags with the release's own lines.
// Only the image name, how the per-arch sources are built and which tags are
// applied may differ.
func TestScratchPushesAndTagsAsTheReleaseDoes(t *testing.T) {
	const scratch, release = "cosign-scratch.yml", "container-publish.yml"
	imageName := strings.NewReplacer("${{ matrix.image.target }}", "@IMAGE@", "${IMAGE}", "@IMAGE@")
	lines := func(file, job, step string) []string {
		var out []string
		for _, line := range strings.Split(imageName.Replace(script(findStep(t, file, job, step))), "\n") {
			if line = strings.TrimSpace(line); line != "" {
				out = append(out, line)
			}
		}
		return out
	}
	compare := func(what string, got, want []string) {
		if !strings.Contains(strings.Join(want, "\n"), "imagetools create") {
			t.Fatalf("%s: no `imagetools create` in the release lines, so nothing was compared", what)
		}
		if !slices.Equal(got, want) {
			t.Errorf("%s differs.\nscratch:\n%s\nrelease:\n%s", what, strings.Join(got, "\n"), strings.Join(want, "\n"))
		}
	}

	// The push: everything from the dry run on. Above it each side only
	// names the image and collects its sources.
	push := func(file, job, step string) []string {
		all := lines(file, job, step)
		i := slices.IndexFunc(all, func(l string) bool { return strings.HasPrefix(l, "index=$(") })
		if i < 0 {
			t.Fatalf("%s %q has no `index=$(` line", file, step)
		}
		return all[i:]
	}
	compare("push of the index by digest",
		push(scratch, "image", "Push a throwaway multi-arch index by digest"),
		push(release, "merge", "Push multi-arch index by digest"))

	// The tagging: the whole step, but for the line that fills `tags`.
	fillsTags := regexp.MustCompile(`^(mapfile -t tags |tags=\()`)
	tag := func(file, job string) []string {
		all := lines(file, job, "Tag the signed index")
		n := len(all)
		all = slices.DeleteFunc(all, fillsTags.MatchString)
		if len(all) != n-1 {
			t.Errorf("%s: %d lines fill `tags`, want 1", file, n-len(all))
		}
		return all
	}
	compare("tagging", tag(scratch, "image"), tag(release, "merge"))

	// The per-arch push is an action input in the release.
	outputs := func(s string) string {
		_, rest, _ := strings.Cut(s, "type=image,name=")
		_, opts, _ := strings.Cut(rest, ",")
		opts, _, _ = strings.Cut(opts, `"`)
		return strings.TrimSpace(opts)
	}
	built, _ := findStep(t, release, "build", "Build + push by digest").With["outputs"].(string)
	run := script(findStep(t, scratch, "image", "Push a throwaway multi-arch index by digest"))
	if outputs(built) == "" || outputs(run) != outputs(built) {
		t.Errorf("per-arch push: scratch output options %q, release %q", outputs(run), outputs(built))
	}
}

// #3398: the scratch attestation uses the release's action, pin, inputs and
// verify command. The workflow named in the identity is the one difference.
func TestScratchAttestsAsTheReleaseDoes(t *testing.T) {
	const name = "Attest build provenance (SLSA) for release artifacts"
	got := findStep(t, "cosign-scratch.yml", "attest", name)
	want := findStep(t, "release.yml", "goreleaser", name)
	if got.Uses != want.Uses || !strings.HasPrefix(want.Uses, "actions/attest") {
		t.Errorf("scratch attests with %q, release with %q", got.Uses, want.Uses)
	}
	// The file attested differs; every other input, name and value, may not.
	inputs := func(s workflowStep) map[string]string {
		out := map[string]string{}
		for k, v := range s.With {
			out[k] = fmt.Sprint(v)
		}
		if out["subject-path"] == "" {
			t.Fatalf("attest step %q has no subject-path", s.Name)
		}
		delete(out, "subject-path")
		return out
	}
	if g, w := inputs(got), inputs(want); !maps.Equal(g, w) {
		t.Errorf("scratch attest inputs %v, release %v", g, w)
	}

	verify := regexp.MustCompile(`(?m)gh attestation verify .*$`)
	command := func(file, job string) (string, any) {
		s := findStep(t, file, job, "Self-verify SLSA provenance (round-trip)")
		found := verify.FindString(script(s))
		if found == "" {
			t.Fatalf("%s: no `gh attestation verify`", file)
		}
		return strings.Join(strings.Fields(found), " "), s.Env["GH_TOKEN"]
	}
	gotCmd, gotToken := command("cosign-scratch.yml", "attest")
	wantCmd, wantToken := command("release.yml", "goreleaser")
	wantCmd = strings.Replace(wantCmd, `release\.yml@refs/tags/v[0-9].*$"`, `cosign-scratch\.yml@refs/heads/main$"`, 1)
	if gotCmd != wantCmd || gotToken != wantToken {
		t.Errorf("verify differs.\nscratch: %s\nrelease: %s", gotCmd, wantCmd)
	}
}

// The scratch run proves a pin only while it is the release's pin.
func TestScratchPinsMatchTheReleaseWorkflows(t *testing.T) {
	pins := func(files ...string) map[string]string {
		out := map[string]string{}
		for _, file := range files {
			for _, job := range readWorkflow(t, file).Jobs {
				for _, s := range job.Steps {
					action, ref, ok := strings.Cut(s.Uses, "@")
					if !ok {
						continue
					}
					if v, has := s.With["cosign-release"].(string); has {
						ref += " " + v
					}
					if prev, seen := out[action]; seen && prev != ref {
						t.Errorf("%s is pinned both %q and %q across %v", action, prev, ref, files)
					}
					out[action] = ref
				}
			}
		}
		return out
	}
	release := pins("release.yml", "container-publish.yml")
	for action, ref := range pins("cosign-scratch.yml") {
		if release[action] != ref {
			t.Errorf("scratch pins %s at %q, the release workflows at %q", action, ref, release[action])
		}
	}
}

// CI installs cosign on the integration legs that own a package whose tests run
// it, and requires it on every leg, so a test that moves elsewhere fails instead
// of skipping (#3371, #3496).
func TestCIJobsWithCosignRequireIt(t *testing.T) {
	var legs []string
	for _, line := range strings.Split(repoFile(t, "scripts/integration-shards.txt"), "\n") {
		f := strings.Fields(line)
		if len(f) == 2 && (f[1] == "./internal/oscal" || f[1] == "./internal/oscal/cosign/...") {
			legs = append(legs, "matrix.leg == '"+f[0]+"'")
		}
	}
	if len(legs) != 2 {
		t.Fatalf("found %d of the 2 packages whose tests run cosign", len(legs))
	}
	slices.Sort(legs)
	want := strings.Join(slices.Compact(legs), " || ")

	jobs := readWorkflow(t, "ci.yml").Jobs
	for _, name := range []string{"tests-integration-shard", "tests-integration-main-canary"} {
		job := jobs[name]
		if job.Env["ATLAS_REQUIRE_COSIGN"] != "1" {
			t.Errorf("ci.yml job %s runs without ATLAS_REQUIRE_COSIGN=1", name)
		}
		i := slices.IndexFunc(job.Steps, func(s workflowStep) bool { return s.Uses == "./.github/actions/ci-cosign" })
		if i < 0 {
			t.Errorf("ci.yml job %s does not install cosign", name)
		} else if got := job.Steps[i].If; got != want {
			t.Errorf("ci.yml job %s installs cosign if %q, want %q", name, got, want)
		}
	}
	for name, job := range jobs {
		for _, s := range job.Steps {
			if strings.HasPrefix(s.Uses, "sigstore/cosign-installer@") {
				t.Errorf("ci.yml job %s uses cosign-installer, which downloads with no cache", name)
			}
		}
	}
}
