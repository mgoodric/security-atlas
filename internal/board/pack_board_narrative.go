// pack_board_narrative.go — the approved board narrative inside a board pack.
//
// The text on the board narrative page is AI-assisted and approved section by
// section (internal/boardnarrative). A pack copies the approved sections of its
// period when it is generated, and keeps that copy: nothing refreshes it, and
// publish refuses a draft whose copy no longer matches what is approved. The
// copy carries no record ids in its text: each cited id becomes a numbered
// reference to the source's name at that moment. Nothing here calls a model.
package board

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"html"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
)

// NarrativeSection is one approved board narrative section as the pack holds it.
type NarrativeSection struct {
	RecordID string `json:"record_id"`
	Key      string `json:"key"`
	Title    string `json:"title"`
	Text     string `json:"text"`
	// Sources names what the [n] references in Text cite, in order.
	Sources []string `json:"sources,omitempty"`
	// SourceHash names the approved text Text was made from.
	SourceHash string `json:"source_hash"`
	// FiguresAsOf is the UTC day the text's figures were last checked: the
	// approval's for text a person changed, else the draft's.
	FiguresAsOf   string `json:"figures_as_of"`
	Approver      string `json:"approver"`
	PromptVersion string `json:"prompt_version"`
	ModelName     string `json:"model_name"`
	ModelVersion  string `json:"model_version"`
	ModelProvider string `json:"model_provider"`
}

// FiguresNote dates the section's figures, which the pack's own can differ
// from; every render shows it.
func (n NarrativeSection) FiguresNote() string {
	return fmt.Sprintf("Figures as of %s. They can differ from the pack's own.", n.FiguresAsOf)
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

const sourceUnavailable = "source no longer available"

const uuidExpr = `[0-9a-fA-F]{8}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{12}`

// citedID matches a cited record id, with the brackets around it if it has any.
var citedID = regexp.MustCompile(`\[\s*(` + uuidExpr + `)\s*\]|(` + uuidExpr + `)`)

// numberCitations replaces each id in text with [n], one number per id in
// order of first use, and returns the name of each. name reports false for an
// id it cannot resolve.
func numberCitations(text string, name func(uuid.UUID) (string, bool, error)) (string, []string, error) {
	var sources []string
	var failed error
	numbers := map[uuid.UUID]int{}
	out := citedID.ReplaceAllStringFunc(text, func(match string) string {
		// The id is whichever of the two alternatives' groups matched.
		groups := citedID.FindStringSubmatch(match)
		id := uuid.MustParse(groups[1] + groups[2])
		n, seen := numbers[id]
		if !seen {
			label, ok, err := name(id)
			if err != nil {
				failed = err
			}
			sources = append(sources, resolvedName(label, ok))
			n = len(sources)
			numbers[id] = n
		}
		return fmt.Sprintf("[%d]", n)
	})
	return out, sources, failed
}

// resolvedName is a looked-up name as a pack stores it: on one line, or
// sourceUnavailable for an id the lookup did not find.
func resolvedName(name string, ok bool) string {
	if !ok {
		return sourceUnavailable
	}
	return oneLine(name)
}

func oneLine(s string) string { return strings.Join(strings.Fields(s), " ") }

// scopeCellName names the tenant's scope cell id as the web pages do: its
// label, else its dimensions in key order.
func scopeCellName(ctx context.Context, tx pgx.Tx, tenantID, id uuid.UUID) (string, bool, error) {
	var name string
	err := tx.QueryRow(ctx, `
		SELECT COALESCE(NULLIF(btrim(label), ''),
		       (SELECT string_agg(d.key || '=' || d.value, ' / ' ORDER BY d.key)
		          FROM jsonb_each_text(dimensions) d), '')
		FROM scope_cells WHERE tenant_id = $1 AND id = $2`, tenantID, id).Scan(&name)
	if errors.Is(err, pgx.ErrNoRows) {
		return "", false, nil
	}
	if err != nil {
		return "", false, fmt.Errorf("board: name scope cell: %w", err)
	}
	return name, true, nil
}

// wholeOrganization names the evaluation of a control that has no scope cell.
const wholeOrganization = "Whole organization"

// nameFindings sets each finding's ControlName and ScopeName. Neither is left
// empty: an empty name would render the finding by its ids.
func nameFindings(ctx context.Context, tx pgx.Tx, tenantID uuid.UUID, findings []Finding) error {
	named := map[string]string{}
	lookup := func(id, blank string, find func(context.Context, pgx.Tx, uuid.UUID, uuid.UUID) (string, bool, error)) (string, error) {
		if name, seen := named[id]; seen {
			return name, nil
		}
		parsed, err := uuid.Parse(id)
		if err != nil {
			return "", fmt.Errorf("board: finding id: %w", err)
		}
		name, ok, err := find(ctx, tx, tenantID, parsed)
		if err != nil {
			return "", err
		}
		if name = resolvedName(name, ok); name == "" {
			name = blank
		}
		named[id] = name
		return name, nil
	}
	for i := range findings {
		f := &findings[i]
		var err error
		if f.ControlName, err = lookup(f.ControlID, "Untitled control", sourceName); err != nil {
			return err
		}
		if f.ScopeCellID == uuid.Nil.String() {
			f.ScopeName = wholeOrganization
			continue
		}
		if f.ScopeName, err = lookup(f.ScopeCellID, "Unnamed scope cell", scopeCellName); err != nil {
			return err
		}
	}
	return nil
}

// writeFindingsMarkdown lists the findings that carry names. A pack generated
// before names were stored gets no list, as it had none.
func writeFindingsMarkdown(sb *strings.Builder, findings []Finding) {
	sep := "\n\n"
	for _, f := range findings {
		if f.ControlName == "" {
			continue
		}
		fmt.Fprintf(sb, "%s- %s, %s (evaluated %s, %s)\n",
			sep, findingControl(f), f.ScopeName, f.EvaluatedAt, f.FreshnessStatus)
		sep = ""
	}
}

// sourceName names the tenant's control or evidence record id.
func sourceName(ctx context.Context, tx pgx.Tx, tenantID, id uuid.UUID) (string, bool, error) {
	var title string
	err := tx.QueryRow(ctx, `SELECT title FROM controls WHERE tenant_id = $1 AND id = $2`,
		tenantID, id).Scan(&title)
	if err == nil {
		return title, true, nil
	}
	if !errors.Is(err, pgx.ErrNoRows) {
		return "", false, fmt.Errorf("board: name cited control: %w", err)
	}
	var kind string
	var control *string
	var observed time.Time
	err = tx.QueryRow(ctx, `
		SELECT COALESCE(NULLIF(e.evidence_kind, ''), 'Evidence'), c.title, e.observed_at
		FROM evidence_records e
		LEFT JOIN controls c ON c.tenant_id = e.tenant_id AND c.id = e.control_id
		WHERE e.tenant_id = $1 AND e.id = $2`, tenantID, id).Scan(&kind, &control, &observed)
	if errors.Is(err, pgx.ErrNoRows) {
		return "", false, nil
	}
	if err != nil {
		return "", false, fmt.Errorf("board: name cited evidence: %w", err)
	}
	if control != nil {
		kind += " for " + *control
	}
	return fmt.Sprintf("%s, observed %s", kind, observed.UTC().Format("2006-01-02")), true, nil
}

// approvedNarrative reads the period's approved sections, in narrativeKeys
// order, with Text as approved: record ids and all. With lock, their rows
// cannot be changed until tx ends.
func approvedNarrative(ctx context.Context, tx pgx.Tx, tenantID uuid.UUID, periodEnd string, lock bool) ([]NarrativeSection, error) {
	query := `
		SELECT s.id::text, s.section_key, s.final_text, COALESCE(s.human_approver, ''),
		       s.prompt_version, s.model_name, s.model_version, s.model_provider,
		       CASE WHEN s.final_text <> s.raw_draft THEN s.updated_at
		       ELSE COALESCE((SELECT g.created_at FROM ai_generations g
		                 WHERE g.tenant_id = s.tenant_id
		                   AND g.surface = 'board_narrative'
		                   AND g.surface_subject = s.period_end || ':' || s.section_key
		                   AND g.raw_draft = s.raw_draft
		                 ORDER BY g.created_at DESC LIMIT 1), s.created_at)
		       END
		FROM board_narrative_sections s
		WHERE s.tenant_id = $1 AND s.period_end = $2 AND s.human_approved
		ORDER BY s.section_key`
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
		var asOf time.Time
		if err := rows.Scan(&n.RecordID, &n.Key, &final, &n.Approver,
			&n.PromptVersion, &n.ModelName, &n.ModelVersion, &n.ModelProvider, &asOf); err != nil {
			return nil, fmt.Errorf("board: scan approved narrative: %w", err)
		}
		title, ok := narrativeTitles[n.Key]
		if !ok {
			title = n.Key
		}
		n.Title = title
		n.Text = narrativeText(title, final)
		sum := sha256.Sum256([]byte(final))
		n.SourceHash = hex.EncodeToString(sum[:])
		n.FiguresAsOf = asOf.UTC().Format("2006-01-02")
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

// staleNarrative returns the keys of held whose approved text or provenance
// is not what current approves. A section approved after the pack was
// generated is not held, so it is not stale. Who approved is not compared:
// the same text approved again is still approved, and publish copies the
// current approver.
func staleNarrative(held, current []NarrativeSection) []string {
	now := make(map[string]NarrativeSection, len(current))
	for _, n := range current {
		now[n.Key] = n
	}
	var out []string
	for _, h := range held {
		c, ok := now[h.Key]
		if !ok || h.RecordID != c.RecordID || h.SourceHash != c.SourceHash ||
			h.PromptVersion != c.PromptVersion || h.ModelName != c.ModelName ||
			h.ModelVersion != c.ModelVersion || h.ModelProvider != c.ModelProvider {
			out = append(out, h.Key)
		}
	}
	return out
}

// withCurrentApprovers returns held naming whoever approves each section in
// current, which must hold nothing stale.
func withCurrentApprovers(held, current []NarrativeSection) []NarrativeSection {
	out := slices.Clone(held)
	for i := range out {
		for _, c := range current {
			if c.Key == out[i].Key {
				out[i].Approver = c.Approver
			}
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
		fmt.Fprintf(sb, "\n### %s\n\n_%s_\n\n_%s_\n\n%s\n", n.Title, n.Attribution(), n.FiguresNote(), n.Text)
		if len(n.Sources) > 0 {
			sb.WriteString("\nSources:\n\n")
			for i, source := range n.Sources {
				fmt.Fprintf(sb, "- [%d] %s\n", i+1, source)
			}
		}
	}
}

func writeNarrativeHTML(w *strings.Builder, sections []NarrativeSection) {
	if len(sections) == 0 {
		return
	}
	fmt.Fprintf(w, `<section><h2>%s</h2>`, narrativeHeading)
	for _, n := range sections {
		fmt.Fprintf(w, `<h3>%s</h3><div class="muted">%s</div><div class="muted">%s</div>`+
			`<div class="narrative" style="white-space: pre-wrap">%s</div>`,
			html.EscapeString(n.Title), html.EscapeString(n.Attribution()),
			html.EscapeString(n.FiguresNote()), html.EscapeString(n.Text))
		for i, source := range n.Sources {
			fmt.Fprintf(w, `<div class="muted">[%d] %s</div>`, i+1, html.EscapeString(source))
		}
	}
	w.WriteString(`</section>`)
}
