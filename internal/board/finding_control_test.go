package board

import (
	"strings"
	"testing"
)

// #3344: a finding is named by the own ID stamped on it, with the record UUID
// beside it, else by the UUID alone.
func TestFindingControl(t *testing.T) {
	t.Parallel()
	if got := findingControl(Finding{ControlID: "u"}); got != "u" {
		t.Errorf("no own ID: %q", got)
	}
	if got := findingControl(Finding{ControlID: "u", OrgControlID: "ACME-21"}); got != "ACME-21 (record u)" {
		t.Errorf("own ID: %q", got)
	}
}

// #3510: a pack stored before findings carried names renders as it did: ids in
// the PDF source and no list of findings in the Markdown.
func TestFindingNames_EarlierPacksRenderUnchanged(t *testing.T) {
	t.Parallel()
	sp := newDraftPack()
	sec := sp.Content.Sections[SectionOpenFindings]
	sec.Data.Findings = []Finding{{ControlID: "ctrl-1", OrgControlID: "ACME-21", ScopeCellID: "cell-1"}}
	sp.Content.Sections[SectionOpenFindings] = sec
	if got := buildPackHTML(sp); !strings.Contains(got, "<td>ACME-21 (record ctrl-1)</td><td>cell-1</td>") {
		t.Errorf("pdf source:\n%s", got)
	}
	md, err := RenderPackNarrative(sp.Content)
	if err != nil {
		t.Fatalf("render: %v", err)
	}
	if strings.Contains(md, "ctrl-1") || strings.Contains(md, "ACME-21") {
		t.Errorf("markdown lists an unnamed finding:\n%s", md)
	}
}
