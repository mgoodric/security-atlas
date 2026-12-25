package cosign

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"
	"text/template"
	"time"

	"gopkg.in/yaml.v3"
)

const (
	repoSlug = "mgoodric/security-atlas"
	sanBase  = "https://github.com/" + repoSlug + "/.github/workflows/"
)

// identityFlag finds the quoted pattern given to `cosign verify[-blob]` or
// `gh attestation verify`.
var identityFlag = regexp.MustCompile(`--(cert-identity-regex|certificate-identity-regexp)[ =]+(?:"((?:[^"\\\n]|\\.)*)"|'([^'\n]*)')`)

// Files whose commands run after `TAG=` is set; their patterns name that tag.
var exactTagFiles = map[string]bool{
	".goreleaser.yaml": true, "docs/releases.md": true, "docs/RELEASE_READINESS.md": true,
	"docs-site/docs/release-verification.md": true, "docs/ci/NIGHTLY.md": true,
}

const tagREDefinition = `TAG_RE=$(printf '%s' "$TAG" | sed 's/\./\\./g')`

func TestTagPatternEscapesDots(t *testing.T) {
	out, err := exec.Command("sh", "-c", "TAG=v2.1.0\n"+tagREDefinition+"\nprintf '%s' \"$TAG_RE\"").Output()
	if err != nil || string(out) != `v2\.1\.0` {
		t.Errorf("TAG_RE = %q, %v", out, err)
	}
	for path := range exactTagFiles {
		text := repoFile(t, path)
		use := strings.Index(text, "${TAG_RE}")
		def := strings.Index(text, tagREDefinition)
		if use < 0 || def < 0 || def > use {
			t.Errorf("%s: no exact-tag pattern preceded by %s", path, tagREDefinition)
		}
	}
}

// The image example names a release whose images were signed.
func TestImageExampleNamesASignedRelease(t *testing.T) {
	doc := repoFile(t, "docs/releases.md")
	_, section, _ := strings.Cut(doc, "### Verify a published image")
	if !strings.Contains(section, "TAG=v2.1.0") {
		t.Error("docs/releases.md: the image example does not use v2.1.0")
	}
	for _, path := range []string{"docs/releases.md", "docs-site/docs/release-verification.md", "docs/RELEASE_READINESS.md"} {
		if !strings.Contains(strings.Join(strings.Fields(repoFile(t, path)), " "), "signed from v2.1.0 on") {
			t.Errorf("%s: does not say which release images are signed from", path)
		}
	}
}

// Every published or CI-run signer pattern accepts one workflow of this
// repository on a release tag (or, where stated, main) and nothing else. cosign (pkg/cosign, through
// sigstore-go's SANMatcher) and gh attestation compile the pattern with Go's
// regexp and call MatchString, which is unanchored; so does this test.
func TestSignerIdentityPatterns(t *testing.T) {
	out, err := exec.Command("git", "-C", "../../..", "grep", "-lE", "-e", "--cert(ificate)?-identity-regex", "--",
		".", ":!docs/audit-log", ":!docs/issues", ":!CHANGELOG.md", ":!changelog.d",
		":!*_test.go", ":!*_test.sh").Output()
	if err != nil {
		t.Fatalf("git grep: %v", err)
	}
	expand := strings.NewReplacer("${REPO}", repoSlug, "${GITHUB_REPOSITORY}", repoSlug)
	unquote := strings.NewReplacer(`\\`, `\`, `\$`, `$`)
	found := 0
	for _, path := range strings.Fields(string(out)) {
		for _, m := range identityFlag.FindAllStringSubmatch(repoFile(t, path), -1) {
			flag, pattern := m[1], m[3]
			if m[2] != "" {
				pattern = unquote.Replace(m[2])
			}
			pattern = expand.Replace(pattern)
			found++
			exact := strings.Contains(pattern, "${TAG_RE}")
			pattern = strings.ReplaceAll(pattern, "${TAG_RE}", `v2\.1\.0`)

			re, err := regexp.Compile(pattern)
			if err != nil {
				t.Errorf("%s: %q: %v", path, pattern, err)
				continue
			}
			workflow, other := "release.yml", "container-publish.yml"
			if strings.Contains(pattern, "container-publish") {
				workflow, other = other, workflow
			}
			good := []string{"@refs/tags/v2.1.0", "@refs/tags/v3.0.0-rc.1"}
			bad := []string{"@refs/heads/main", "@refs/heads/v3.0.0", "@refs/heads/refs/tags/v3.0.0", "@refs/tags/3.0.0", "@refs/tags/vnext", "@refs/pull/1/merge"}
			if exact {
				good = []string{"@refs/tags/v2.1.0"}
				bad = append(bad, "@refs/tags/v2.1.1", "@refs/tags/v2x1x0", "@refs/tags/v2.1.00", "@refs/tags/v3.0.0-rc.1")
			}
			main := strings.HasSuffix(pattern, "@refs/heads/main$")
			scratch := path == ".github/workflows/cosign-scratch.yml"
			switch {
			case scratch:
				if !main {
					t.Errorf("%s: the scratch run signs on main: %q", path, pattern)
				}
				workflow, other = "cosign-scratch.yml", "release.yml"
			case main:
				// Edge images carry provenance from main and no cosign signature.
				if flag != "cert-identity-regex" || workflow != "container-publish.yml" {
					t.Errorf("%s: only image provenance may trust main: %q", path, pattern)
				}
			case exactTagFiles[path] && !exact && workflow == "container-publish.yml":
				t.Errorf("%s: image pattern does not name the tag: %q", path, pattern)
			}
			if main {
				good, bad = []string{"@refs/heads/main"}, []string{"@refs/heads/main-2", "@refs/heads/v3", "@refs/tags/v2.1.0"}
			}
			var rejected []string
			for _, ref := range bad {
				rejected = append(rejected, sanBase+workflow+ref)
			}
			san := sanBase + workflow + good[0]
			rejected = append(rejected,
				sanBase+other+good[0],
				"https://evil.example/?"+san,
				strings.Replace(san, "github.com", "githubXcom", 1),
				strings.Replace(san, "/.github/", "/xgithub/", 1),
				strings.Replace(san, repoSlug, "someone/security-atlas", 1),
				strings.Replace(san, ".yml@", "Xyml@", 1))
			for _, ref := range good {
				if !re.MatchString(sanBase + workflow + ref) {
					t.Errorf("%s: %q rejects %s", path, pattern, sanBase+workflow+ref)
				}
			}
			for _, id := range rejected {
				if re.MatchString(id) {
					t.Errorf("%s: %q accepts %s", path, pattern, id)
				}
			}
		}
	}
	if found < 20 {
		t.Errorf("found %d signer patterns, want at least 20: the search has stopped seeing them", found)
	}
}

// runStep runs a step's script as Actions does when no shell is set
// (`bash -e`, no pipefail), with stubs first on PATH.
func runStep(t *testing.T, file, job, name string, stubs map[string]string, env ...string) (int, string, string) {
	t.Helper()
	var script string
	for _, s := range readWorkflow(t, file).Jobs[job].Steps {
		if s.Name == name {
			script = s.Run
		}
	}
	if script == "" {
		t.Fatalf("%s job %s has no step %q", file, job, name)
	}
	dir := t.TempDir()
	for tool, body := range stubs {
		if err := os.WriteFile(filepath.Join(dir, tool), []byte("#!/bin/sh\n"+body+"\n"), 0o700); err != nil {
			t.Fatal(err)
		}
	}
	cmd := exec.Command("bash", "-e", "-c", script)
	cmd.Dir = dir
	root, err := filepath.Abs("../../..")
	if err != nil {
		t.Fatal(err)
	}
	cmd.Env = append(os.Environ(), "PATH="+dir+string(os.PathListSeparator)+os.Getenv("PATH"),
		"GITHUB_OUTPUT="+filepath.Join(dir, "output"), "GITHUB_WORKSPACE="+root)
	cmd.Env = append(cmd.Env, env...)
	out, _ := cmd.CombinedOutput()
	output, _ := os.ReadFile(filepath.Join(dir, "output"))
	return cmd.ProcessState.ExitCode(), string(out), string(output)
}

func TestScannerStepsFailWhenTheScannerDoes(t *testing.T) {
	for _, c := range []struct{ job, step, tool string }{
		{"govulncheck", "Run govulncheck (text + sarif)", "govulncheck"},
		{"npm-audit", "Run npm audit on web workspace", "npm"},
	} {
		for _, want := range []int{0, 1, 3} {
			stub := map[string]string{c.tool: "echo report; exit " + string(rune('0'+want))}
			// Not the shipped list: an entry there expiring is the scan jobs' failure.
			if got, out, _ := runStep(t, "ci.yml", c.job, c.step, stub, "SCAN_ALLOWLIST=/dev/null"); got != want {
				t.Errorf("%s: scanner exit %d, step exit %d\n%s", c.job, want, got, out)
			}
		}
	}
}

// Nothing is built for a ref the signing steps do not cover, other than the
// unsigned edge channel.
func TestContainerPublishRefusesRefsItWouldNotSign(t *testing.T) {
	const stop = "Refuse a ref that publishes nothing"
	for _, c := range []struct {
		event, ref string
		ok         bool
	}{
		{"workflow_dispatch", "refs/tags/v3.0.0", true},
		{"workflow_dispatch", "refs/tags/v3.0.0-rc.1", true},
		{"workflow_dispatch", "refs/tags/3.0.0", false},
		{"workflow_dispatch", "refs/tags/V3.0.0", false},
		{"workflow_dispatch", "refs/tags/vnext", false},
		{"workflow_dispatch", "refs/tags/release-3", false},
		{"push", "refs/heads/main", true},
		{"workflow_dispatch", "refs/heads/main", false},
		{"workflow_dispatch", "refs/heads/topic", false},
	} {
		got, out, _ := runStep(t, "container-publish.yml", "full-run", stop, nil,
			"GITHUB_REF="+c.ref, "GITHUB_EVENT_NAME="+c.event)
		if (got == 0) != c.ok {
			t.Errorf("%s %s: exit %d, want success %v\n%s", c.event, c.ref, got, c.ok, out)
		}
	}
	first := slices.IndexFunc(readWorkflow(t, "container-publish.yml").Jobs["full-run"].Steps,
		func(s workflowStep) bool { return s.Name == stop })
	if first < 0 || readWorkflow(t, "container-publish.yml").Jobs["full-run"].Steps[first].If != "" {
		t.Error("the refusal is missing or conditional")
	}

	steps := readWorkflow(t, "container-publish.yml").Jobs["merge"].Steps
	signing := map[string]bool{"Install cosign": true, "Sign release image digest": true, "Self-verify release image signature": true}
	for _, s := range steps {
		if signing[s.Name] {
			delete(signing, s.Name)
			if s.If != "${{ startsWith(github.ref, 'refs/tags/v') }}" {
				t.Errorf("%q: if %q does not cover every release tag", s.Name, s.If)
			}
		}
	}
	if len(signing) != 0 {
		t.Errorf("merge job lacks %v", signing)
	}
}

// The rule for `latest`, X and X.Y is the workflow's own: its lookup step runs
// here against a stubbed release list, and its metadata rules must obey it.
func TestMovingImageTags(t *testing.T) {
	const decide = "Decide which moving tags move"
	release := func(tags ...string) string {
		var rows []string
		for _, tag := range tags {
			rows = append(rows, `{"tag_name":"`+tag+`","draft":false,"prerelease":false}`)
		}
		return "[" + strings.Join(rows, ",") + "]"
	}
	published := release("v2.1.0", "v2.9.0", "v2.10.0")
	// Which of `latest`, X and X.Y the tag moves.
	type moves struct{ latest, major, minor bool }
	all, none := moves{true, true, true}, moves{}
	line, patch := moves{false, true, true}, moves{false, false, true}
	for _, c := range []struct {
		name, tag, releases string
		exit                int
		want                moves
	}{
		{"newest", "v3.0.0", published, 0, all},
		{"the release itself is listed", "v2.10.0", published, 0, all},
		{"no release yet", "v3.0.0", "[]", 0, all},
		{"suffixed", "v3.0.0-rc.1", published, 0, none},
		{"build metadata", "v3.0.0+build.1", published, 0, none},
		{"older patch of a newest minor line", "v2.1.1", published, 0, patch},
		{"numeric order", "v2.9.1", published, 0, patch},
		{"superseded patch", "v2.1.1", release("v2.1.2", "v3.0.0"), 0, none},
		{"older major line", "v2.11.0", release("v2.10.0", "v3.0.0"), 0, line},
		{"older minor of an older major", "v2.1.1", release("v2.1.0", "v2.2.0", "v3.0.0"), 0, patch},
		{"higher on page two", "v2.1.1", release("v2.1.0") + release("v3.0.0"), 0, line},
		{"higher in line on page two", "v2.1.1", release("v2.1.0") + release("v2.1.2"), 0, none},
		{"higher is flagged prerelease", "v2.1.1", `[{"tag_name":"v3.0.0","draft":false,"prerelease":true}]`, 0, line},
		{"higher is a draft", "v2.1.1", `[{"tag_name":"v3.0.0","draft":true}]`, 0, all},
		{"higher is suffixed", "v3.0.0", release("v3.1.0-rc.1"), 0, all},
		{"lookup fails", "v3.0.0", "[]", 1, none},
		{"lookup returns no list", "v3.0.0", `{"message":"Not Found"}`, 0, none},
		{"lookup returns garbage", "v3.0.0", "<html>", 0, none},
	} {
		stub := map[string]string{"gh": "printf '%s' \"$RELEASES\"; exit " + string(rune('0'+c.exit))}
		got, out, output := runStep(t, "container-publish.yml", "merge", decide, stub,
			"TAG="+c.tag, "REPO="+repoSlug, "RELEASES="+c.releases)
		if got != 0 {
			t.Errorf("%s: the step must not fail the publish: exit %d\n%s", c.name, got, out)
		}
		want := fmt.Sprintf("latest=%t\nmajor=%t\nminor=%t\n", c.want.latest, c.want.major, c.want.minor)
		if output != want {
			t.Errorf("%s (%s): output %q, want %q\n%s", c.name, c.tag, output, want, out)
		}
	}

	steps := readWorkflow(t, "container-publish.yml").Jobs["merge"].Steps
	at := func(name string) int {
		return slices.IndexFunc(steps, func(s workflowStep) bool { return s.Name == name })
	}
	d, m := at(decide), at("Extract metadata")
	if d < 0 || m < 0 || d > m {
		t.Fatalf("decide step %d must precede metadata step %d", d, m)
	}
	if steps[d].ID != "moving" || steps[d].If != "${{ startsWith(github.ref, 'refs/tags/v') }}" ||
		steps[d].Env["TAG"] != "${{ github.ref_name }}" || steps[d].Env["REPO"] != "${{ github.repository }}" ||
		steps[d].Env["GH_TOKEN"] != "${{ secrets.GITHUB_TOKEN }}" {
		t.Errorf("decide step wiring: id %q if %q env %v", steps[d].ID, steps[d].If, steps[d].Env)
	}
	// metadata-action's default flavor adds `latest` on its own for any tag
	// ref and any unsuffixed semver rule.
	if flavor, _ := steps[m].With["flavor"].(string); strings.TrimSpace(flavor) != "latest=false" {
		t.Errorf("flavor %q, want latest=false", flavor)
	}
	rules, _ := steps[m].With["tags"].(string)
	gates := map[string]string{
		"type=raw,value=latest":                   "latest",
		"type=semver,pattern={{major}}":           "major",
		"type=semver,pattern={{major}}.{{minor}}": "minor",
	}
	for _, rule := range strings.Split(strings.TrimSpace(rules), "\n") {
		base, enable, _ := strings.Cut(rule, ",enable=")
		if output, moving := gates[base]; moving {
			delete(gates, base)
			if enable != "${{ steps.moving.outputs."+output+" == 'true' }}" {
				t.Errorf("rule %q: not gated on %s", rule, output)
			}
		} else if strings.Contains(enable, "steps.moving") {
			t.Errorf("rule %q: not a moving tag", rule)
		}
	}
	if len(gates) != 0 {
		t.Errorf("no rule for %v", gates)
	}
}

func TestContainerPublishVersionIsData(t *testing.T) {
	const name = "Resolve VERSION (release tag or 'edge')"
	for _, s := range readWorkflow(t, "container-publish.yml").Jobs["build"].Steps {
		if s.Name == name && strings.Contains(s.Run, "${{") {
			t.Error("the script has an expression expanded into it")
		}
	}
	const odd = `x"$(echo expanded)"`
	for _, c := range []struct{ ref, refName, want string }{
		{"refs/tags/v3.0.0", "v3.0.0", "v3.0.0"},
		{"refs/tags/v3.0.0", odd, odd},
		{"refs/heads/main", "main", "edge"},
	} {
		got, out, output := runStep(t, "container-publish.yml", "build", name, nil,
			"GITHUB_REF="+c.ref, "REF_NAME="+c.refName)
		if got != 0 || output != "value="+c.want+"\n" {
			t.Errorf("%+v: exit %d output %q\n%s", c, got, output, out)
		}
	}
	for _, s := range readWorkflow(t, "container-publish.yml").Jobs["build"].Steps {
		if s.Name == name && s.Env["REF_NAME"] != "${{ github.ref_name }}" {
			t.Errorf("env %v", s.Env)
		}
	}
	if with := readWorkflow(t, "container-publish.yml").On["workflow_dispatch"]; with != nil {
		t.Errorf("workflow_dispatch takes %v, want no inputs", with)
	}
}

// A finding passes only while every ID in it is listed with a date not past.
func TestScanAllowlist(t *testing.T) {
	today := time.Now().UTC().Format(time.DateOnly)
	list := func(t *testing.T, lines ...string) string {
		path := filepath.Join(t.TempDir(), "allow.txt")
		if err := os.WriteFile(path, []byte("# comment\n\n"+strings.Join(lines, "\n")+"\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		return "SCAN_ALLOWLIST=" + path
	}
	finding := func(id, function string) string {
		return `{"finding":{"osv":"` + id + `","trace":[{"module":"m","package":"m/p"` + function + `}]}}` + "\n"
	}
	goJSON := func(ids ...string) string {
		s := `{"config":{"protocol_version":"v1.0.0"}}` + "\n" + finding("GO-2000-0009", "")
		for _, id := range ids {
			s += finding(id, `,"function":"F"`)
		}
		return s
	}
	npmJSON := func(advisories ...string) string {
		var via []string
		for _, a := range advisories {
			id, severity, _ := strings.Cut(a, ":")
			via = append(via, `{"severity":"`+severity+`","url":"https://github.com/advisories/`+id+`"}`)
		}
		return `{"auditReportVersion":2,"vulnerabilities":{"a":{"severity":"high","via":[` + strings.Join(via, ",") +
			`]},"b":{"severity":"high","via":["a"]}}}`
	}
	const (
		goOK   = "GO-2000-0001 2999-01-01 no fix released"
		npmOK  = "GHSA-aaaa-bbbb-cccc 2999-01-01 build-time only"
		goOld  = "GO-2000-0001 2000-01-01 r"
		npmOld = "GHSA-aaaa-bbbb-cccc 2000-01-01 r"
		govuln = "govulncheck"
		npm    = "npm"
	)
	for _, c := range []struct {
		name, tool, report string
		lines              []string
		exit, jsonExit     int
		ok                 bool
	}{
		{"go clean", govuln, goJSON(), nil, 0, 0, true},
		{"go listed", govuln, goJSON("GO-2000-0001"), []string{goOK}, 3, 0, true},
		{"go ends today", govuln, goJSON("GO-2000-0001"), []string{"GO-2000-0001 " + today + " r"}, 3, 0, true},
		{"go unlisted", govuln, goJSON("GO-2000-0002"), []string{goOK}, 3, 0, false},
		{"go one of two listed", govuln, goJSON("GO-2000-0001", "GO-2000-0002"), []string{goOK}, 3, 0, false},
		{"go expired", govuln, goJSON("GO-2000-0001"), []string{"GO-2000-0001 2000-01-01 r"}, 3, 0, false},
		{"clean scan, expired entry", govuln, goJSON(), []string{"GO-2000-0001 2000-01-01 r"}, 0, 0, false},
		{"go clean, expired npm entry", govuln, goJSON(), []string{npmOld}, 0, 0, true},
		{"go listed, expired npm entry", govuln, goJSON("GO-2000-0001"), []string{npmOld, goOK}, 3, 0, true},
		{"id of neither scanner", govuln, goJSON(), []string{"CVE-2000-0001 2999-01-01 r"}, 0, 0, false},
		{"no reason", govuln, goJSON(), []string{"GO-2000-0001 2999-01-01"}, 0, 0, false},
		{"no date", govuln, goJSON(), []string{"GO-2000-0001 no fix"}, 0, 0, false},
		{"impossible date", govuln, goJSON(), []string{"GO-2000-0001 2999-13-45 r"}, 0, 0, false},
		{"go tool error", govuln, goJSON("GO-2000-0001"), []string{goOK}, 1, 0, false},
		{"go report fails", govuln, goJSON("GO-2000-0001"), []string{goOK}, 3, 1, false},
		{"go report without the finding", govuln, goJSON(), []string{goOK}, 3, 0, false},
		{"go report unreadable", govuln, "boom", []string{goOK}, 3, 0, false},
		{"npm clean", npm, npmJSON(), nil, 0, 0, true},
		{"npm clean, expired go entry", npm, npmJSON(), []string{goOld}, 0, 0, true},
		{"npm listed, expired go entry", npm, npmJSON("GHSA-aaaa-bbbb-cccc:high"), []string{goOld, npmOK}, 1, 1, true},
		{"npm clean, expired npm entry", npm, npmJSON(), []string{npmOld}, 0, 0, false},
		{"npm listed", npm, npmJSON("GHSA-aaaa-bbbb-cccc:high", "GHSA-dddd-eeee-ffff:moderate"), []string{npmOK}, 1, 1, true},
		{"npm unlisted", npm, npmJSON("GHSA-aaaa-bbbb-cccc:high", "GHSA-dddd-eeee-ffff:critical"), []string{npmOK}, 1, 1, false},
		{"npm expired", npm, npmJSON("GHSA-aaaa-bbbb-cccc:high"), []string{"GHSA-aaaa-bbbb-cccc 2000-01-01 r"}, 1, 1, false},
		{"npm could not run", npm, `{"error":{"code":"ENOTFOUND"}}`, []string{npmOK}, 1, 1, false},
		{"npm no advisory", npm, npmJSON(), []string{npmOK}, 1, 1, false},
	} {
		job, step := "govulncheck", "Run govulncheck (text + sarif)"
		if c.tool == npm {
			job, step = "npm-audit", "Run npm audit on web workspace"
		}
		// govulncheck's sarif pass exits 0 even with findings.
		stub := map[string]string{c.tool: `case "$*" in *sarif*) exit 0;; *json*) printf '%s' "$REPORT"; exit "$JSON_EXIT";; *) echo report; exit "$SCAN_EXIT";; esac`}
		got, out, _ := runStep(t, "ci.yml", job, step, stub, list(t, c.lines...), "REPORT="+c.report,
			"SCAN_EXIT="+strconv.Itoa(c.exit), "JSON_EXIT="+strconv.Itoa(c.jsonExit))
		if (got == 0) != c.ok {
			t.Errorf("%s: exit %d, want success %v\n%s", c.name, got, c.ok, out)
		}
	}
}

// A govulncheck panic exits 2. The step fails on it in any of its three passes
// and does not report it as a finding.
func TestGovulncheckStepTellsACrashFromAFinding(t *testing.T) {
	const (
		crash   = "crashed or could not run"
		finding = "found vulnerabilities"
		report  = `REPORT={"config":{}}{"finding":{"osv":"GO-2000-0001","trace":[{"function":"F"}]}}`
	)
	stub := map[string]string{"govulncheck": `case "$*" in
*sarif*) exit "$SARIF_EXIT";;
*json*) printf '%s' "$REPORT"; exit "$JSON_EXIT";;
*) echo report; exit "$TEXT_EXIT";;
esac`}
	accepted := filepath.Join(t.TempDir(), "allow.txt")
	if err := os.WriteFile(accepted, []byte("GO-2000-0001 2999-01-01 no fix released\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	for _, c := range []struct {
		name              string
		text, sarif, json int
		accepted          bool
		exit              int
		says, silentOn    string
	}{
		{"text crashes", 2, 0, 0, false, 2, crash, finding},
		{"sarif crashes on a clean scan", 0, 2, 0, false, 2, crash, finding},
		{"json crashes on a finding", 3, 0, 2, false, 2, crash, finding},
		{"finding", 3, 0, 0, false, 3, finding, crash},
		{"finding and sarif crashes", 3, 2, 0, false, 3, finding, crash},
		// #3481: accepting every finding must not hide a failed SARIF pass.
		{"accepted finding and sarif crashes", 3, 2, 0, true, 2, crash, finding},
	} {
		list := "/dev/null"
		if c.accepted {
			list = accepted
		}
		got, out, _ := runStep(t, "ci.yml", "govulncheck", "Run govulncheck (text + sarif)", stub,
			"SCAN_ALLOWLIST="+list, report, "TEXT_EXIT="+strconv.Itoa(c.text),
			"SARIF_EXIT="+strconv.Itoa(c.sarif), "JSON_EXIT="+strconv.Itoa(c.json))
		if got != c.exit || !strings.Contains(out, c.says) || strings.Contains(out, c.silentOn) {
			t.Errorf("%s: exit %d, want %d, saying %q and not %q\n%s", c.name, got, c.exit, c.says, c.silentOn, out)
		}
	}
}

// The hand check ties every file to the commit it resolved for the tag. gh
// skips --source-digest when the value is empty, so an unset one must stop.
func TestHandCheckTiesFilesToTheTagCommit(t *testing.T) {
	_, section, _ := strings.Cut(repoFile(t, "docs/ci/NIGHTLY.md"), "### Marking a release latest by hand")
	for _, want := range []string{
		`SHA=$(gh api "repos/$REPO/commits/refs/tags/$TAG" --jq .sha)`,
		`GITHUB_SHA="$SHA"`,
		`: "${SHA:?}"`,
		`--source-ref "refs/tags/$TAG" --source-digest "$SHA"`,
		`--source-digest "${SHA:?}"`,
	} {
		if !strings.Contains(section, want) {
			t.Errorf("docs/ci/NIGHTLY.md: the hand check lacks %s", want)
		}
	}
}

// After resolving the digest, every image check names it, not the movable tag.
func TestImageChecksNameTheDigest(t *testing.T) {
	_, section, _ := strings.Cut(repoFile(t, "docs/RELEASE_READINESS.md"), "### 12.1 Containers")
	section, _, _ = strings.Cut(section, "### 12.2")
	for _, want := range []string{
		`gh attestation verify "oci://${IMAGE}@${DIGEST}"`,
		`cosign verify "${IMAGE}@${DIGEST}"`,
		`imagetools inspect "${IMAGE}@${DIGEST}"`,
	} {
		if !strings.Contains(section, want) {
			t.Errorf("docs/RELEASE_READINESS.md 12.1 lacks %s", want)
		}
	}

	for path, text := range map[string]string{
		".goreleaser.yaml":                       releaseHeader(t),
		"docs/releases.md":                       repoFile(t, "docs/releases.md"),
		"docs-site/docs/release-verification.md": repoFile(t, "docs-site/docs/release-verification.md"),
	} {
		resolve := strings.Index(text, `DIGEST=$(docker buildx imagetools inspect "${IMAGE}:${TAG}"`)
		verify := strings.Index(text, `cosign verify "${IMAGE}@${DIGEST}"`)
		if resolve < 0 || verify < resolve {
			t.Errorf("%s: the image signature check does not follow a digest lookup", path)
		}
		if !strings.Contains(text, `--format '{{json .Manifest.Digest}}'`) {
			t.Errorf("%s: the digest lookup lacks its format", path)
		}
		if strings.Contains(text, `cosign verify "${IMAGE}:${TAG}"`) {
			t.Errorf("%s: verifies the image by tag", path)
		}
	}
}

// releaseHeader renders the release notes header as GoReleaser's template
// engine (text/template) would.
func releaseHeader(t *testing.T) string {
	t.Helper()
	var config struct {
		Release struct {
			Header string `yaml:"header"`
		} `yaml:"release"`
	}
	if err := yaml.Unmarshal([]byte(repoFile(t, ".goreleaser.yaml")), &config); err != nil {
		t.Fatal(err)
	}
	tmpl, err := template.New("header").Option("missingkey=error").Parse(config.Release.Header)
	if err != nil {
		t.Fatal(err)
	}
	var out strings.Builder
	if err := tmpl.Execute(&out, map[string]string{"Version": "9.8.7", "ProjectName": "sample"}); err != nil {
		t.Fatal(err)
	}
	return out.String()
}
