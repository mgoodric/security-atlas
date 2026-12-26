package board

import (
	"slices"
	"strings"
	"testing"
)

func heldSection() NarrativeSection {
	return NarrativeSection{
		RecordID: "r1", Key: "control_coverage_summary", Title: "Control coverage summary",
		Text: "1. <script>alert(1)</script>\n2. second", Approver: "a1",
		ModelName: "llama", ModelVersion: "3", ModelProvider: "ollama-local",
	}
}

func TestPackNarrative_RendersEscapedAfterTheSections(t *testing.T) {
	sp := newDraftPack()
	plainMD, err := RenderPackNarrative(sp.Content)
	if err != nil {
		t.Fatal(err)
	}
	plainHTML := buildPackHTML(sp)
	if strings.Contains(plainMD, narrativeHeading) || strings.Contains(plainHTML, narrativeHeading) {
		t.Fatal("a pack without narrative shows the block")
	}

	sp.Content.Narrative = []NarrativeSection{heldSection()}
	md, err := RenderPackNarrative(sp.Content)
	if err != nil {
		t.Fatal(err)
	}
	want := plainMD + "\n## Board narrative\n\n### Control coverage summary\n\n" +
		"_AI-assisted draft (llama 3, ollama-local), approved by a person._\n\n" +
		"1. <script>alert(1)</script>\n2. second\n"
	if md != want {
		t.Fatalf("markdown = %q\nwant %q", md, want)
	}
	doc := buildPackHTML(sp)
	if strings.Contains(doc, "<script>") ||
		!strings.Contains(doc, "white-space: pre-wrap\">1. &lt;script&gt;alert(1)&lt;/script&gt;\n2. second</div>") ||
		!strings.Contains(doc, "AI-assisted draft (llama 3, ollama-local)") {
		t.Fatalf("html block:\n%s", doc)
	}
}

func TestPackNarrative_HeadingLine(t *testing.T) {
	for in, want := range map[string]string{
		"## Control coverage summary\n\n1. a\n": "1. a",
		"## Something else\n1. a":               "## Something else\n1. a",
		"1. a":                                  "1. a",
	} {
		if got := narrativeText("Control coverage summary", in); got != want {
			t.Errorf("narrativeText(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestStaleNarrative(t *testing.T) {
	held := heldSection()
	other := held
	other.Approver = "a2"
	if got := staleNarrative([]NarrativeSection{held}, []NarrativeSection{other}); got != nil {
		t.Errorf("same text approved by another person: stale = %v", got)
	}
	for name, change := range map[string]func(*NarrativeSection){
		"text":  func(n *NarrativeSection) { n.Text = "new" },
		"model": func(n *NarrativeSection) { n.ModelVersion = "4" },
	} {
		c := held
		change(&c)
		if got := staleNarrative([]NarrativeSection{held}, []NarrativeSection{c}); !slices.Equal(got, []string{held.Key}) {
			t.Errorf("%s changed: stale = %v", name, got)
		}
	}
	if got := staleNarrative([]NarrativeSection{held}, nil); !slices.Equal(got, []string{held.Key}) {
		t.Errorf("approval withdrawn: stale = %v", got)
	}
	if got := staleNarrative(nil, []NarrativeSection{held}); got != nil {
		t.Errorf("section approved later: stale = %v", got)
	}
}
