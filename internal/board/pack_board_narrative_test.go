package board

import (
	"slices"
	"strings"
	"testing"

	"github.com/google/uuid"
)

func heldSection() NarrativeSection {
	return NarrativeSection{
		RecordID: "r1", Key: "control_coverage_summary", Title: "Control coverage summary",
		Text: "1. <script>alert(1)</script> [1]\n2. second", Approver: "a1",
		Sources: []string{"MFA <enforced>"}, SourceHash: "h", FiguresAsOf: "2026-03-02", PromptVersion: "p1",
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
		"_Figures as of 2026-03-02. They can differ from the pack's own._\n\n" +
		"1. <script>alert(1)</script> [1]\n2. second\n\nSources:\n\n- [1] MFA <enforced>\n"
	if md != want {
		t.Fatalf("markdown = %q\nwant %q", md, want)
	}
	doc := buildPackHTML(sp)
	if strings.Contains(doc, "<script>") ||
		!strings.Contains(doc, "white-space: pre-wrap\">1. &lt;script&gt;alert(1)&lt;/script&gt; [1]\n2. second</div>") ||
		!strings.Contains(doc, "[1] MFA &lt;enforced&gt;") || !strings.Contains(doc, "Figures as of 2026-03-02") ||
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
	other.FiguresAsOf = "2026-04-01"
	if got := staleNarrative([]NarrativeSection{held}, []NarrativeSection{other}); got != nil {
		t.Errorf("same text approved by another person: stale = %v", got)
	}
	for name, change := range map[string]func(*NarrativeSection){
		"text":   func(n *NarrativeSection) { n.SourceHash = "new" },
		"prompt": func(n *NarrativeSection) { n.PromptVersion = "p2" },
		"model":  func(n *NarrativeSection) { n.ModelVersion = "4" },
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

func TestPackNarrative_NumbersCitations(t *testing.T) {
	a, gone := "3f2c9a10-1b2d-4c3e-8f90-0123456789ab", "99999999-1B2D-4C3E-8F90-0123456789AB"
	got, sources, err := numberCitations(
		"MFA holds ("+a+") and ["+gone+"]; see "+a+".",
		func(id uuid.UUID) (string, bool, error) {
			return "Enforce\nMFA", id.String() == a, nil
		})
	if err != nil {
		t.Fatal(err)
	}
	if want := "MFA holds ([1]) and [2]; see [1]."; got != want {
		t.Errorf("text = %q, want %q", got, want)
	}
	if want := []string{"Enforce MFA", sourceUnavailable}; !slices.Equal(sources, want) {
		t.Errorf("sources = %v, want %v", sources, want)
	}
}

// A form feed counts as \s in the pattern but is not in the usual trim sets.
func TestPackNarrative_NumbersAnIDWithAFormFeed(t *testing.T) {
	id := "3f2c9a10-1b2d-4c3e-8f90-0123456789ab"
	got, sources, err := numberCitations("a [\f"+id+"\f] b",
		func(uuid.UUID) (string, bool, error) { return "MFA", true, nil })
	if err != nil || got != "a [1] b" || len(sources) != 1 {
		t.Fatalf("got %q, %v, %v", got, sources, err)
	}
}
