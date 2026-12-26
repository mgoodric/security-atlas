// pack_board_narrative.go — the approved board narrative inside a board pack.
//
// The text on the board narrative page is AI-assisted and approved section by
// section (internal/boardnarrative). A pack copies the approved sections of its
// period when it is generated, and keeps that copy: nothing refreshes it, and
// publish refuses a draft whose copy no longer matches what is approved.
// Nothing here calls a model.
package board

import (
	"context"
	"errors"
	"fmt"
	"html"
	"slices"
	"strings"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
)

// NarrativeSection is one approved board narrative section as the pack holds it.
type NarrativeSection struct {
	RecordID      string `json:"record_id"`
	Key           string `json:"key"`
	Title         string `json:"title"`
	Text          string `json:"text"`
	Approver      string `json:"approver"`
	ModelName     string `json:"model_name"`
	ModelVersion  string `json:"model_version"`
	ModelProvider string `json:"model_provider"`
}

// Attribution says how the text came to be; every render shows it.
func (n NarrativeSection) Attribution() string {
	return fmt.Sprintf("AI-assisted draft (%s %s, %s), approved by a person.",
		n.ModelName, n.ModelVersion, n.ModelProvider)
}

// ErrPackNarrativeStale refuses to publish a draft whose narrative copy is no
// longer the approved text.
var ErrPackNarrativeStale = errors.New("board: narrative approval changed since this pack was generated; generate a new pack")

const narrativeHeading = "Board narrative"

// narrativeKeys and narrativeTitles mirror internal/boardnarrative's section
// set, which this package cannot import. A test there keeps them in step.
var narrativeKeys = []string{
	"control_coverage_summary",
	"risk_posture_summary",
	"drift_activity_summary",
	"exception_status_summary",
}

var narrativeTitles = map[string]string{
	"control_coverage_summary": "Control coverage summary",
	"risk_posture_summary":     "Risk posture summary",
	"drift_activity_summary":   "Control drift activity",
	"exception_status_summary": "Exception status",
}

// narrativeModule is sectionModule for narrative sections: one that reports a
// switched-off module's data is left out, as that module's pack section is.
var narrativeModule = map[string]string{
	"risk_posture_summary": SectionTopRisks,
}

// NarrativeSectionTitle is the title a pack gives the narrative section key.
func NarrativeSectionTitle(key string) (string, bool) {
	title, ok := narrativeTitles[key]
	return title, ok
}

// narrativeText drops the leading "## <title>" line the section template asks
// for, since the pack prints the title itself. Any other text is kept whole.
func narrativeText(title, final string) string {
	text := strings.TrimSpace(final)
	first, rest, _ := strings.Cut(text, "\n")
	if strings.TrimSpace(first) == "## "+title {
		return strings.TrimSpace(rest)
	}
	return text
}

// approvedNarrative reads the period's approved sections, in narrativeKeys
// order. With lock, their rows cannot be changed until tx ends.
func approvedNarrative(ctx context.Context, tx pgx.Tx, tenantID uuid.UUID, periodEnd string, lock bool) ([]NarrativeSection, error) {
	query := `
		SELECT id::text, section_key, final_text, COALESCE(human_approver, ''),
		       model_name, model_version, model_provider
		FROM board_narrative_sections
		WHERE tenant_id = $1 AND period_end = $2 AND human_approved
		ORDER BY section_key`
	if lock {
		query += ` FOR SHARE`
	}
	rows, err := tx.Query(ctx, query, tenantID, periodEnd)
	if err != nil {
		return nil, fmt.Errorf("board: read approved narrative: %w", err)
	}
	defer rows.Close()
	var out []NarrativeSection
	for rows.Next() {
		var n NarrativeSection
		var final string
		if err := rows.Scan(&n.RecordID, &n.Key, &final, &n.Approver,
			&n.ModelName, &n.ModelVersion, &n.ModelProvider); err != nil {
			return nil, fmt.Errorf("board: scan approved narrative: %w", err)
		}
		title, ok := narrativeTitles[n.Key]
		if !ok {
			title = n.Key
		}
		n.Title = title
		n.Text = narrativeText(title, final)
		out = append(out, n)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("board: approved narrative rows: %w", err)
	}
	slices.SortStableFunc(out, func(a, b NarrativeSection) int {
		return slices.Index(narrativeKeys, a.Key) - slices.Index(narrativeKeys, b.Key)
	})
	return out, nil
}

// staleNarrative returns the keys of held whose text or provenance is not what
// current approves. A section approved after the pack was generated is not
// held, so it is not stale. Who approved is not compared: the same text
// approved again is still approved.
func staleNarrative(held, current []NarrativeSection) []string {
	now := make(map[string]NarrativeSection, len(current))
	for _, n := range current {
		now[n.Key] = n
	}
	var out []string
	for _, h := range held {
		c, ok := now[h.Key]
		h.Approver = c.Approver
		if !ok || h != c {
			out = append(out, h.Key)
		}
	}
	return out
}

func writeNarrativeMarkdown(sb *strings.Builder, sections []NarrativeSection) {
	if len(sections) == 0 {
		return
	}
	fmt.Fprintf(sb, "\n## %s\n", narrativeHeading)
	for _, n := range sections {
		fmt.Fprintf(sb, "\n### %s\n\n_%s_\n\n%s\n", n.Title, n.Attribution(), n.Text)
	}
}

func writeNarrativeHTML(w *strings.Builder, sections []NarrativeSection) {
	if len(sections) == 0 {
		return
	}
	fmt.Fprintf(w, `<section><h2>%s</h2>`, narrativeHeading)
	for _, n := range sections {
		fmt.Fprintf(w, `<h3>%s</h3><div class="muted">%s</div>`+
			`<div class="narrative" style="white-space: pre-wrap">%s</div>`,
			html.EscapeString(n.Title), html.EscapeString(n.Attribution()), html.EscapeString(n.Text))
	}
	w.WriteString(`</section>`)
}
