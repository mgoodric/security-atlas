package main

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// crosswalkWith builds a valid crosswalk whose scf_release region is the
// given raw text (zero or more lines), so each case varies only that part.
func crosswalkWith(release string) string {
	return "schema_version: \"1.0\"\n" +
		"framework_slug: demo\n" +
		"framework_name: Demo\n" +
		"framework_issuer: Demo\n" +
		"framework_version: \"1\"\n" +
		"source_attribution: community_draft\n" +
		release +
		"requirements:\n" +
		"  - code: A.1\n" +
		"    title: One\n" +
		"mappings:\n" +
		"  - requirement_code: A.1\n" +
		"    scf_anchor: IAC-01\n" +
		"    relationship_type: equal\n" +
		"    strength: 0.5\n"
}

func runCrosswalkRelease(t *testing.T, name, body string) (string, error) {
	t.Helper()
	path := filepath.Join(t.TempDir(), name)
	if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	cmd := newCatalogCrosswalkReleaseCmd()
	var out bytes.Buffer
	cmd.SetOut(&out)
	cmd.SetErr(&bytes.Buffer{})
	cmd.SetArgs([]string{path})
	err := cmd.Execute()
	return out.String(), err
}

// The gate pins the sample only on a clean exit that prints exactly the
// release. Every ambiguous or rejected shape must exit non-zero with nothing
// on stdout (the must-skip cases from the three #3126 reviews), and the
// unambiguous ones must print it.
func TestCrosswalkRelease(t *testing.T) {
	const rel = "test-2026.3"
	pin := []struct{ name, release string }{
		{"plain", "scf_release: test-2026.3\n"},
		{"double quoted", "scf_release: \"test-2026.3\"\n"},
		{"single quoted", "scf_release: 'test-2026.3'\n"},
		{"comment", "scf_release: test-2026.3 # sample\n"},
		{"tab then comment", "scf_release: test-2026.3\t# tab comment\n"},
		{"quoted with trailing spaces", "scf_release: \"test-2026.3\"   \n"},
		{"followed by an unindented key", "scf_release: test-2026.3\nversion: 1\n"},
		{"followed by a blank line", "scf_release: test-2026.3\n\n"},
		{"header comment above", "# header\nscf_release: test-2026.3\n"},
	}
	for _, tc := range pin {
		t.Run("pin/"+tc.name, func(t *testing.T) {
			out, err := runCrosswalkRelease(t, "cw.yaml", crosswalkWith(tc.release))
			if err != nil {
				t.Fatalf("err = %v; want a clean read", err)
			}
			if got := strings.TrimSpace(out); got != rel || out != rel+"\n" {
				t.Errorf("stdout = %q; want %q", out, rel+"\n")
			}
		})
	}
	// The same file with CRLF line endings throughout.
	t.Run("pin/CRLF file", func(t *testing.T) {
		body := strings.ReplaceAll(crosswalkWith("scf_release: \"test-2026.3\" # c\n"), "\n", "\r\n")
		out, err := runCrosswalkRelease(t, "cw.yaml", body)
		if err != nil || out != rel+"\n" {
			t.Fatalf("out = %q err = %v; want %q and no error", out, err, rel+"\n")
		}
	})

	skip := []struct{ name, release string }{
		{"trailing word", "scf_release: test-2026.3 extra\n"},
		{"quoted then trailing word", "scf_release: \"test-2026.3\" extra\n"},
		{"tab then word", "scf_release: test-2026.3\textra\n"},
		{"hash with no space", "scf_release: test-2026.3#x\n"},
		{"mismatched quotes", "scf_release: \"test-2026.3'\n"},
		{"unterminated double quote", "scf_release: \"test-2026.3\n"},
		{"unterminated single quote", "scf_release: 'test-2026.3\n"},
		{"one-sided closing quote", "scf_release: test-2026.3\"\n"},
		{"continued onto an indented line", "scf_release: test-2026.3\n  continued\n"},
		{"continued after a blank line", "scf_release: test-2026.3\n\n  continued\n"},
		{"no space after the colon", "scf_release:test-2026.3\n"},
		{"duplicate keys, same value", "scf_release: test-2026.3\nscf_release: test-2026.3\n"},
		{"duplicate keys, different value", "scf_release: test-2026.3\nother: 1\nscf_release: 2025.4\n"},
		{"carriage return inside the value", "scf_release: test-2026.3\rx\n"},
		{"escape in a double-quoted value", "scf_release: \"test-2026.3\\n\"\n"},
		{"doubled single quote", "scf_release: 'test-2026.3''x'\n"},
		{"lookalike release", "scf_release: \"test-2026x3\"\n"},
		{"empty value", "scf_release:\n"},
		{"no scf_release at all", ""},
	}
	for _, tc := range skip {
		t.Run("skip/"+tc.name, func(t *testing.T) {
			out, err := runCrosswalkRelease(t, "cw.yaml", crosswalkWith(tc.release))
			if out == rel+"\n" {
				t.Fatalf("printed the sample release for %q; the gate would pin", tc.release)
			}
			if err != nil && out != "" {
				t.Errorf("an error must leave stdout empty; got %q", out)
			}
		})
	}

	// Cases from the third review: the key hidden in or spelled around other
	// YAML. `prefix` goes before the whole document, `release` in the usual
	// place. Each must skip, except where the real parser reads one clean
	// document.
	type shaped struct{ name, prefix, release string }
	hidden := []shaped{
		{"key text inside a multi-line quoted scalar", "", "notes: \"first line\n  scf_release: test-2026.3\"\n"},
		{"key text inside a multi-line plain scalar", "", "notes: first line\n  scf_release: test-2026.3\n"},
		{"key text inside a block scalar", "", "notes: |\n  scf_release: test-2026.3\n"},
		{"key nested in a multi-line flow collection", "", "extra: {a: 1,\n  scf_release: test-2026.3}\n"},
		{"key in a flow sequence mapping", "", "extra: [{scf_release: test-2026.3}]\n"},
		{"root block scalar after ---", "--- |\n", "scf_release: test-2026.3\n"},
		{"duplicate, double-quoted key", "", "scf_release: test-2026.3\n\"scf_release\": 2025.4\n"},
		{"duplicate, single-quoted key", "", "scf_release: test-2026.3\n'scf_release': 2025.4\n"},
		{"duplicate, space before the colon", "", "scf_release: test-2026.3\nscf_release : 2025.4\n"},
		{"duplicate, explicit key", "", "scf_release: test-2026.3\n? scf_release\n: 2025.4\n"},
		{"second document after ---", "", "scf_release: test-2026.3\n---\nscf_release: 2025.4\n"},
	}
	for _, tc := range hidden {
		t.Run("skip/"+tc.name, func(t *testing.T) {
			out, err := runCrosswalkRelease(t, "cw.yaml", tc.prefix+crosswalkWith(tc.release))
			if out == rel+"\n" {
				t.Fatalf("printed the sample release; the gate would pin")
			}
			if err != nil && out != "" {
				t.Errorf("an error must leave stdout empty; got %q", out)
			}
		})
	}
	// A leading --- is one ordinary document, which the parser reads; it
	// pins, the same as without the marker.
	t.Run("pin/document start marker", func(t *testing.T) {
		out, err := runCrosswalkRelease(t, "cw.yaml", "---\n"+crosswalkWith("scf_release: test-2026.3\n"))
		if err != nil || out != rel+"\n" {
			t.Fatalf("out = %q err = %v; want %q and no error", out, err, rel+"\n")
		}
	})

	t.Run("skip/a file that fails the loader's validation", func(t *testing.T) {
		out, err := runCrosswalkRelease(t, "cw.yaml", "scf_release: test-2026.3\n")
		if err == nil || out != "" {
			t.Fatalf("out = %q err = %v; want an error and no output", out, err)
		}
	})
	t.Run("skip/not a file", func(t *testing.T) {
		cmd := newCatalogCrosswalkReleaseCmd()
		cmd.SetOut(&bytes.Buffer{})
		cmd.SetErr(&bytes.Buffer{})
		cmd.SetArgs([]string{filepath.Join(t.TempDir(), "missing.yaml")})
		if err := cmd.Execute(); err == nil {
			t.Fatal("want an error for a missing file")
		}
	})
}
