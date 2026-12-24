// The text a person approves passes the citation and numeric checks generation
// ran, whatever the client did before sending it.
package boardnarrative

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"

	"github.com/mgoodric/security-atlas/internal/db/dbx"
)

// ApprovalCheck judges the locked row an approval would cover.
type ApprovalCheck func(ctx context.Context, row dbx.BoardNarrativeSection, res CitationResolver) error

// UnapprovableError refuses an approval and names what does not resolve.
type UnapprovableError struct{ Problems []string }

func (e *UnapprovableError) Error() string {
	return "this text cannot be approved: " + strings.Join(e.Problems, "; ")
}

// checkFinalText returns an *UnapprovableError when text may not be approved
// for rec. Numbers are re-checked only when text differs from the draft: the
// draft's own were verified at generation, and the live figures may have
// moved since.
func checkFinalText(ctx context.Context, res CitationResolver, rec dbx.BoardNarrativeSection, text string, rollup Rollup, rollupErr error) error {
	if strings.TrimSpace(text) == "" {
		return &UnapprovableError{Problems: []string{"final_text is empty"}}
	}

	var stored []Citation
	if err := json.Unmarshal(rec.Citations, &stored); err != nil {
		return fmt.Errorf("boardnarrative: read draft citations: %w", err)
	}
	allowed := make(map[string]CitationKind, len(stored))
	for _, c := range stored {
		allowed[c.ID] = c.Kind
	}
	var problems []string
	if text != rec.RawDraft {
		if rollupErr != nil {
			return rollupErr
		}
		for id, kind := range rollup.allowedExcerptIDs() {
			allowed[id] = kind
		}
		// The numeric check places percentages by numbered item, so the
		// template has to hold too.
		def, ok := sectionDef(SectionKey(rec.SectionKey))
		if ok && !enforceShapeFor(text, def.Heading, def.ExpectedItems) {
			problems = append(problems, "it does not keep the section's heading and numbered items")
		}
		if !rollup.verifyDraftNumbers(text) {
			if bad := rollup.badNumbers(text); len(bad) > 0 {
				problems = append(problems, "numbers not in this period's figures: "+strings.Join(bad, ", "))
			} else {
				problems = append(problems, "a percentage is stated in the wrong numbered item")
			}
		}
	}

	cited := parseCitedIDs(text)
	if len(cited) == 0 {
		problems = append(problems, "it cites no control or evidence id")
	}
	for _, id := range cited {
		_, ok, _, err := validateCitations(ctx, res, id.String(), allowed)
		if err != nil {
			return fmt.Errorf("boardnarrative: resolve citation: %w", err)
		}
		if !ok {
			problems = append(problems, "citation "+id.String()+" does not resolve")
		}
	}
	if len(problems) > 0 {
		return &UnapprovableError{Problems: problems}
	}
	return nil
}
