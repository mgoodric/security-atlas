package main

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"strings"

	"github.com/spf13/cobra"
	"gopkg.in/yaml.v3"

	"github.com/mgoodric/security-atlas/internal/control"
)

// pinOutcome is what pinSCFRelease decided for one control.yaml.
type pinOutcome int

const (
	pinChanged       pinOutcome = iota // scf_release line inserted
	pinAlreadyPinned                   // scf_release already declared; untouched
	pinSkipped                         // UUID anchor, anchor_fit: none, no anchor, or unsupported layout
)

// releaseKeyRE matches a top-level scf_release key written plain or quoted.
var releaseKeyRE = regexp.MustCompile(`^["']?scf_release["']?[ \t]*:`)

// anchorLineRE matches a plain, single-line top-level scf_anchor_id entry.
var anchorLineRE = regexp.MustCompile(`^scf_anchor_id[ \t]*:[ \t]*\S`)

// pinSCFRelease returns the control.yaml bytes with `scf_release: <label>`
// inserted directly after the top-level scf_anchor_id line, and the outcome.
// Nothing else is rewritten: the bytes are split on "\n" and re-joined, so
// comments, key order and line endings survive. reason is non-empty for a
// pinSkipped outcome. The result is re-parsed before it is reported as
// changed; a file that does not parse back to the same anchor plus the label
// is skipped, never written.
func pinSCFRelease(src []byte, label string) (out []byte, outcome pinOutcome, reason string, err error) {
	// A plain Unmarshal, not control.ParseDirectory: this command must work on
	// bundles that validate would reject (that is its job), so it reads only
	// the manifest fields it decides on. A file that is not YAML, or repeats a
	// key, is an error and stops the run.
	var m control.Manifest
	if err := yaml.Unmarshal(src, &m); err != nil {
		return nil, 0, "", fmt.Errorf("parse control.yaml: %w", err)
	}
	switch {
	case strings.TrimSpace(m.SCFAnchorID) == "":
		return src, pinSkipped, "no scf_anchor_id", nil
	case strings.TrimSpace(m.SCFRelease) != "":
		return src, pinAlreadyPinned, "", nil
	case !m.MissingSCFRelease():
		return src, pinSkipped, "scf_anchor_id needs no scf_release (a UUID anchor)", nil
	case m.AnchorFit == control.AnchorFitNone:
		return src, pinSkipped, "anchor_fit is none; validate and upload still refuse a code anchor without scf_release, so remove scf_anchor_id or add scf_release by hand", nil
	}

	lines := bytes.Split(src, []byte("\n"))
	idx := -1
	for i, l := range lines {
		// An empty scf_release key (plain or quoted) is present but unset; a
		// second key would make the file unparseable, so leave it to the author.
		if releaseKeyRE.Match(l) {
			return src, pinSkipped, "scf_release is present but empty; set it by hand", nil
		}
		if idx < 0 && anchorLineRE.Match(l) {
			idx = i
		}
	}
	if idx < 0 {
		return src, pinSkipped, "scf_anchor_id is not a plain single-line top-level key (quoted key, flow-style mapping, or value on the next line); edit by hand", nil
	}
	// A block scalar (`|` or `>`) owns every indented line after its header,
	// comment-looking ones included, so an insert after the header would land
	// inside it.
	// anchorLineRE guarantees a ':' then a value after the key name.
	rest := bytes.TrimSpace(lines[idx][len("scf_anchor_id"):])
	if v := bytes.TrimSpace(rest[1:]); len(v) > 0 && (v[0] == '|' || v[0] == '>') {
		return src, pinSkipped, "scf_anchor_id is a block scalar; edit by hand", nil
	}
	// A value continued on indented lines (wrapped flow value) would be split
	// by an insert after the first line. An indented comment or blank line is
	// not a continuation.
	if idx+1 < len(lines) {
		next := lines[idx+1]
		t := bytes.TrimSpace(next)
		if len(next) > 0 && (next[0] == ' ' || next[0] == '\t') && len(t) > 0 && t[0] != '#' {
			return src, pinSkipped, "scf_anchor_id value spans several lines; edit by hand", nil
		}
	}

	val, merr := yaml.Marshal(label)
	if merr != nil {
		return nil, 0, "", merr
	}
	ins := "scf_release: " + strings.TrimRight(string(val), "\n")
	if bytes.HasSuffix(lines[idx], []byte("\r")) {
		ins += "\r"
	}
	res := make([][]byte, 0, len(lines)+1)
	res = append(res, lines[:idx+1]...)
	res = append(res, []byte(ins))
	res = append(res, lines[idx+1:]...)
	joined := bytes.Join(res, []byte("\n"))

	if !parsesPinned(joined, label, m.SCFAnchorID) {
		return src, pinSkipped, "the edited file did not parse back to the same scf_anchor_id plus the new scf_release; edit by hand", nil
	}
	return joined, pinChanged, "", nil
}

// parsesPinned reports whether edited parses with the same scf_anchor_id and
// scf_release == label: the check that backs every "changed" outcome.
func parsesPinned(edited []byte, label, anchor string) bool {
	var check control.Manifest
	return yaml.Unmarshal(edited, &check) == nil && check.SCFRelease == label && check.SCFAnchorID == anchor
}

// writeFileAtomic writes data to path via a temp file in the same directory
// and a rename, keeping the file's current mode and following a symlink, so an interrupted write never
// leaves a half-written control.yaml.
func writeFileAtomic(path string, data []byte) error {
	// Resolve a symlinked control.yaml first, so the rename replaces the
	// target and the link stays a link.
	path, err := filepath.EvalSymlinks(path)
	if err != nil {
		return err
	}
	info, err := os.Stat(path)
	if err != nil {
		return err
	}
	tmp, err := os.CreateTemp(filepath.Dir(path), ".control.yaml.*")
	if err != nil {
		return err
	}
	name := tmp.Name()
	fail := func(err error) error {
		_ = tmp.Close()
		_ = os.Remove(name)
		return err
	}
	if _, err := tmp.Write(data); err != nil {
		return fail(err)
	}
	if err := tmp.Chmod(info.Mode().Perm()); err != nil {
		return fail(err)
	}
	if err := tmp.Close(); err != nil {
		return fail(err)
	}
	if err := os.Rename(name, path); err != nil {
		_ = os.Remove(name)
		return err
	}
	return nil
}

// pinSCFReleaseDir applies pinSCFRelease to every bundle under path and
// reports one line per changed or skipped bundle plus a summary. With dryRun
// nothing is written.
func pinSCFReleaseDir(out io.Writer, path, label string, dryRun bool) error {
	paths, _, broken, err := bundlePathsAndSkipped(path)
	printBroken(out, broken)
	if err != nil {
		return err
	}
	var changed, pinned, skipped int
	for _, p := range paths {
		if info, serr := os.Stat(p); serr != nil || !info.IsDir() {
			return fmt.Errorf("%s: pin-scf-release takes a bundle directory or a folder of them, not a tarball", p)
		}
		file := filepath.Join(p, "control.yaml")
		src, err := os.ReadFile(file) //nolint:gosec // operator-supplied bundle path
		if err != nil {
			return fmt.Errorf("%s: %w", p, err)
		}
		res, outcome, reason, err := pinSCFRelease(src, label)
		if err != nil {
			return fmt.Errorf("%s: %w", p, err)
		}
		switch outcome {
		case pinChanged:
			changed++
			verb := "pinned"
			if dryRun {
				verb = "would pin"
			} else {
				if werr := writeFileAtomic(file, res); werr != nil {
					return fmt.Errorf("%s: %w", p, werr)
				}
			}
			_, _ = fmt.Fprintf(out, "%s: %s scf_release: %s\n", p, verb, label)
		case pinAlreadyPinned:
			pinned++
		default:
			skipped++
			_, _ = fmt.Fprintf(out, "%s: skipped: %s\n", p, reason)
		}
	}
	verb := "changed"
	if dryRun {
		verb = "would change"
	}
	_, _ = fmt.Fprintf(out, "%s %d, already pinned %d, skipped %d\n", verb, changed, pinned, skipped)
	return nil
}

func newControlsPinSCFReleaseCmd() *cobra.Command {
	var label string
	var dryRun bool
	cmd := &cobra.Command{
		Use:   "pin-scf-release <dir>",
		Short: "add scf_release to control.yaml bundles that name an SCF code without one (local, no network)",
		Long: "For each bundle under <dir> (a bundle directory, or a folder of them as `controls validate` accepts) " +
			"whose scf_anchor_id is an SCF code and which declares no scf_release, insert `scf_release: <label>` " +
			"directly after the scf_anchor_id line. Nothing else in the file changes. An existing scf_release is " +
			"never overwritten; a bundle whose scf_anchor_id is a UUID, or whose anchor_fit is none, is not touched. " +
			"--dry-run lists the bundles it would change and writes nothing. A second run changes nothing. " +
			"Prints `changed N, already pinned N, skipped N`.\n\n" +
			"WARNING: pinning a non-stock control supersedes it. Only description, external_refs and anchor_fit_note " +
			"change a control in place, so the next `controls upload` of a pinned bundle mints a new control id at " +
			"version+1, and rows keyed on the old id (owners, evidence, evaluations, exceptions, risk links, " +
			"walkthroughs) stay on the superseded row. This command edits files only and uploads nothing.",
		Args: cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			if strings.TrimSpace(label) == "" {
				return errors.New("--scf-release is required and must not be empty")
			}
			if strings.ContainsAny(label, "\r\n") {
				return errors.New("--scf-release must be a single line")
			}
			return pinSCFReleaseDir(cmd.OutOrStdout(), args[0], strings.TrimSpace(label), dryRun)
		},
	}
	cmd.Flags().StringVar(&label, "scf-release", "", "SCF release label the codes are from (required), e.g. 2026.1")
	cmd.Flags().BoolVar(&dryRun, "dry-run", false, "list the bundles that would change; write nothing")
	return cmd
}
