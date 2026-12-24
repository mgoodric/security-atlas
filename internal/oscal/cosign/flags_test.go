package cosign

import (
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"

	"gopkg.in/yaml.v3"
)

// cosignFlag is one flag this repo passes to cosign. A non-empty
// replacement says the pinned cosign deprecates it, and what takes its place
// (#3371; the plan is docs/audit-log/3371-cosign-scratch-run-decisions.md).
type cosignFlag struct {
	cmd, name, value, replacement string
}

// cosignFlags is every flag passed by this package, the auditor script,
// install.sh and the release workflows. TestCosignFlagInventory keeps it
// complete; the integration test asks the installed cosign about each one.
var cosignFlags = []cosignFlag{
	{"sign-blob", "--key", "k", ""},
	{"sign-blob", "--yes", "true", ""},
	{"sign-blob", "--bundle", "b", ""},
	{"sign-blob", "--identity-token", "t", ""},
	{"sign-blob", "--use-signing-config", "false", "--signing-config <file from `cosign signing-config create`>"},
	{"sign-blob", "--tlog-upload", "false", "--signing-config <file>: list no transparency log for none, or the Rekor to upload to"},
	{"sign-blob", "--new-bundle-format", "false", "--bundle <file>, reading the detached signature from .messageSignature.signature"},
	{"sign-blob", "--output-signature", "f", "--bundle <file>, .messageSignature.signature"},
	{"sign-blob", "--output-certificate", "f", "--bundle <file>, .verificationMaterial.certificate"},
	{"sign-blob", "--fulcio-url", "u", "--signing-config <file> naming the Fulcio"},
	{"sign-blob", "--rekor-url", "u", "--signing-config <file> naming the Rekor"},

	{"verify-blob", "--key", "k", ""},
	{"verify-blob", "--bundle", "b", ""},
	{"verify-blob", "--certificate-identity", "i", ""},
	{"verify-blob", "--certificate-identity-regexp", "i", ""},
	{"verify-blob", "--certificate-oidc-issuer", "i", ""},
	{"verify-blob", "--signature", "s", "--bundle <file> (`cosign bundle create` wraps a detached signature)"},
	{"verify-blob", "--signature-digest-algorithm", "sha256", "--bundle <file>, which records the hash; a detached signature still needs each hash tried"},
	{"verify-blob", "--insecure-ignore-tlog", "true", "--rekor-threshold=0"},
	{"verify-blob", "--certificate", "c", "--bundle <file> with --trusted-root <file>"},
	{"verify-blob", "--rekor-url", "u", "--bundle <file> with --trusted-root <file>"},

	{"sign", "--yes", "true", ""},
	{"verify", "--certificate-identity-regexp", "i", ""},
	{"verify", "--certificate-oidc-issuer", "i", ""},
}

var (
	cosignCommand = regexp.MustCompile(`\bcosign (sign-blob|verify-blob|sign|verify) [^\n]*`)
	longFlag      = regexp.MustCompile(`--[a-z][a-z0-9-]*`)
	shellComment  = regexp.MustCompile(`(?m)^\s*#.*$`)
	continuation  = regexp.MustCompile(`\\\n\s*`)
)

func repoFile(t *testing.T, path string) string {
	t.Helper()
	b, err := os.ReadFile(filepath.Join("../../..", path))
	if err != nil {
		t.Fatalf("read %s: %v", path, err)
	}
	return string(b)
}

// shellCommands returns the cosign invocations in a script or a workflow,
// continuation lines joined and comment lines dropped.
func shellCommands(text string) [][]string {
	text = shellComment.ReplaceAllString(text, "")
	return cosignCommand.FindAllStringSubmatch(continuation.ReplaceAllString(text, ""), -1)
}

// goreleaserSign is the argv release signing really runs.
func goreleaserSign(t *testing.T) []string {
	t.Helper()
	var config struct {
		Signs []struct {
			Cmd  string   `yaml:"cmd"`
			Args []string `yaml:"args"`
		} `yaml:"signs"`
	}
	if err := yaml.Unmarshal([]byte(repoFile(t, ".goreleaser.yaml")), &config); err != nil {
		t.Fatalf("parse .goreleaser.yaml: %v", err)
	}
	if len(config.Signs) != 1 || config.Signs[0].Cmd != "cosign" || len(config.Signs[0].Args) == 0 {
		t.Fatalf(".goreleaser.yaml signs: %+v, want one cosign entry", config.Signs)
	}
	return config.Signs[0].Args
}

func known(cmd, name string) bool {
	return slices.ContainsFunc(cosignFlags, func(f cosignFlag) bool {
		return f.name == name && (cmd == "" || f.cmd == cmd)
	})
}

func TestCosignFlagInventory(t *testing.T) {
	check := func(where, cmd string, flags []string) {
		t.Helper()
		for _, name := range flags {
			if !known(cmd, name) {
				t.Errorf("%s passes %s %s, which cosignFlags does not list", where, cmd, name)
			}
		}
	}

	// The wrapper's argv literals. Their subcommand is not on the same line.
	quoted := regexp.MustCompile(`"(--[a-z][a-z0-9-]*)[="]`)
	for _, path := range []string{"internal/oscal/cosign/signblob.go", "internal/oscal/cosign/signblob_keyless.go"} {
		matches := quoted.FindAllStringSubmatch(repoFile(t, path), -1)
		if len(matches) == 0 {
			t.Errorf("%s: found no flags, so nothing was checked", path)
		}
		for _, m := range matches {
			check(path, "", []string{m[1]})
		}
	}

	for _, path := range []string{
		"docs-site/docs/audit/verify-export.sh",
		"scripts/install.sh",
		".github/workflows/release.yml",
		".github/workflows/container-publish.yml",
		".github/workflows/cosign-scratch.yml",
	} {
		commands := shellCommands(repoFile(t, path))
		if len(commands) == 0 {
			t.Errorf("%s: found no cosign command, so nothing was checked", path)
		}
		for _, m := range commands {
			check(path, m[1], longFlag.FindAllString(m[0], -1))
		}
	}

	args := goreleaserSign(t)
	for _, arg := range args[1:] {
		if strings.HasPrefix(arg, "--") {
			name, _, _ := strings.Cut(arg, "=")
			check(".goreleaser.yaml", args[0], []string{name})
		}
	}
}
