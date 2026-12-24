package questionnaire

import (
	"strings"
	"testing"
)

func TestPDFItems_AnswerProjectionByState(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name      string
		assisted  bool
		approved  bool
		wantShown bool
	}{
		{"hand-written", false, false, true},
		{"ai draft", true, false, false},
		{"approved ai draft", true, true, true},
	} {
		doc := buildHTML(PDFInput{Items: PDFItems([]Question{{
			Code: "Q1", Text: "Invented question?", ScfAnchorID: "a",
			Answer: &Answer{
				AnswerValue: "value-one", Narrative: "narrative-one",
				AIAssisted: tc.assisted, HumanApproved: tc.approved,
			},
		}})})
		for _, s := range []string{"value-one", "narrative-one"} {
			if got := strings.Contains(doc, s); got != tc.wantShown {
				t.Errorf("%s: %q rendered = %v, want %v", tc.name, s, got, tc.wantShown)
			}
		}
		if got := strings.Contains(doc, "Not answered yet"); got == tc.wantShown {
			t.Errorf("%s: placeholder rendered = %v, want %v", tc.name, got, !tc.wantShown)
		}
		if got := strings.Contains(doc, "not included: 1"); got == tc.wantShown {
			t.Errorf("%s: left-out count rendered = %v, want %v", tc.name, got, !tc.wantShown)
		}
		if !strings.Contains(doc, "Invented question?") {
			t.Errorf("%s: question missing", tc.name)
		}
	}
}
