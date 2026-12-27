// pack_narrative.go — the TEMPLATED quarterly-board-pack narrative renderer.
//
// AC-6 + the P0 anti-criterion "Does NOT generate AI narrative in v1
// (templated only)": the pack narrative is produced by Go `text/template`
// over the structured Pack. There is NO LLM, no inference call, no network
// path. The templates are compile-time constants; the output is a pure,
// deterministic function of the Pack. The approved board narrative a pack
// holds is printed as stored (pack_board_narrative.go).
//
// Two render entry points:
//
//   - renderSectionNarrative renders ONE section's templated text. The
//     generator calls this per section at generation time and writes the
//     result into Section.TemplatedText. For operator-entered sections
//     (operational_metrics, investment, asks) the template emits a
//     PLACEHOLDER narrative that names the section as operator-entered —
//     it never fabricates data (decision D3).
//   - RenderPackNarrative renders the WHOLE pack to a single Markdown
//     document — the board-ready paste-into-deck artifact (AC-6). It walks
//     SectionKeys in canonical order and emits each section's EffectiveText
//     (operator override when present, else the templated text — AC-2).
package board

import (
	"errors"
	"fmt"
	"strings"
	"text/template"
)

// pluralize picks the singular noun when n is 1 and the plural otherwise.
func pluralize(n int, singular, plural string) string {
	if n == 1 {
		return singular
	}
	return plural
}

// packSectionFuncs are the per-section template helpers.
var packSectionFuncs = template.FuncMap{
	"arrow":      arrowGlyph,
	"signed":     signedInt,
	"pts":        signedPts,
	"pct":        formatPct,
	"noBaseline": func() string { return noBaselineText },
	"add1":       func(i int) int { return i + 1 },
	"pluralize":  pluralize,
	// pluralize64 mirrors pluralize for int64 counts (slice 273 — the
	// vendor-burndown totals are int64 from the slice-122 surface).
	"pluralize64": func(n int64, singular, plural string) string {
		if n == 1 {
			return singular
		}
		return plural
	},
}

// sectionTemplates holds the per-section narrative template, keyed by
// section key. Parsed once at package init; a parse failure is a programmer
// error and panics at init rather than at render time.
var sectionTemplates = func() map[string]*template.Template {
	out := make(map[string]*template.Template, len(sectionSources))
	for key, src := range sectionSources {
		out[key] = template.Must(
			template.New("pack-section-" + key).Funcs(packSectionFuncs).Parse(src),
		)
	}
	return out
}()

// sectionRenderContext is what a per-section template executes against: the
// Section itself plus the pack-level PeriodEnd (so a section narrative can
// say "as of <quarter end>"). A small wrapper keeps the templates able to
// reference both without flattening the Section shape.
type sectionRenderContext struct {
	Section
	PeriodEnd string
}

// sectionSources are the per-section narrative templates. Pure text/template
// — no LLM. The operator-entered sections (operational_metrics, investment,
// asks) emit a placeholder that explicitly names the section as
// operator-entered (decision D3 — no fabricated coverage). Templates execute
// against a sectionRenderContext (the Section fields plus .PeriodEnd).
var sectionSources = map[string]string{
	SectionPosture: `Program posture as of {{ .PeriodEnd }}. ` +
		`{{ if .Data.Frameworks }}The program runs against {{ len .Data.Frameworks }} {{ pluralize (len .Data.Frameworks) "framework" "frameworks" }}: ` +
		`{{ range $i, $f := .Data.Frameworks }}{{ if $i }}; {{ end }}{{ $f.Name }}{{ if $f.Version }} {{ $f.Version }}{{ end }} ` +
		`{{ if $f.ScopeNotSet }}has no activated framework scope (scope not set), so no coverage is reported` +
		`{{ else }}at {{ pct $f.CoveragePct }}% coverage ({{ if gt $f.CoveredByExceptionPct 0.0 }}{{ pct $f.CoveredByExceptionPct }}% of requirements covered by exception, {{ end }}{{ $f.State }}, ` +
		`{{ if $f.NoTrendHistory }}{{ noBaseline }}{{ else }}{{ arrow $f.TrendArrow }} {{ pts $f.Delta }} pts over 90 days, from {{ pct $f.BaselinePct }}%{{ end }}){{ end }}{{ end }}.` +
		`{{ else }}No frameworks are registered yet — register a framework to populate per-framework posture.{{ end }}`,

	SectionTopRisks: `{{ if .Data.TopRisks }}The {{ len .Data.TopRisks }} highest-severity open {{ pluralize (len .Data.TopRisks) "risk" "risks" }} aging in the register: ` +
		`{{ range $i, $r := .Data.TopRisks }}{{ add1 $i }}) {{ $r.Title }} ({{ $r.CategoryLabel }}, treatment: {{ $r.Treatment }}, {{ if $r.Unscored }}unscored{{ else if $r.Monetary }}FAIR residual annualized loss exposure {{ $r.ResidualLabel }}{{ else }}residual severity {{ printf "%.1f" $r.ResidualSeverity }} of 25, {{ $r.Band }}{{ end }}, open {{ $r.AgeDays }} {{ pluralize $r.AgeDays "day" "days" }}){{ end }}.` +
		`{{ else }}No open risks in the register.{{ end }}`,

	// A pack stored before #2056 has no scoped-framework count; its figures
	// render as stored (ScopeCountUnknown), never as "no framework scoped".
	SectionCoverageTrend: `{{ if .Data.NoScopedFrameworks }}No framework has an activated scope, so there is no coverage to trend. ` +
		`Activate a framework scope to populate this section.` +
		`{{ else if .Data.ScopeCountUnknown }}Control coverage stands at {{ pct .Data.CoveragePct }}% at quarter end, ` +
		`against a baseline of {{ pct .Data.BaselineCoveragePct }}% — a {{ pts .Data.CoverageDelta }} point change.` +
		`{{ else }}Control coverage averages {{ pct .Data.CoveragePct }}%` +
		`{{ if .Data.ShowsExceptionShare }} ({{ pct .Data.CoveredByExceptionPct }}% of requirements covered only by exception){{ end }} across ` +
		`the {{ .Data.ScopedFrameworks }} {{ pluralize .Data.ScopedFrameworks "framework" "frameworks" }} with an activated scope` +
		`{{ if .Data.NoBaseline }}, with {{ noBaseline }}, so no change is reported. ` +
		`Set baseline_coverage_pct to compare against a prior-quarter figure.` +
		`{{ else }}, against a baseline of {{ pct .Data.BaselineCoveragePct }}%` +
		`{{ if and .Data.ShowsExceptionShare .Data.BaselineExceptionKnown }} ({{ pct .Data.BaselineCoveredByExceptionPct }}% by exception){{ end }}` +
		` — a {{ pts .Data.CoverageDelta }} point change. ` +
		`The baseline is the same frameworks' coverage at the start of the 90-day posture trend, unless the operator has set baseline_coverage_pct.{{ end }}` +
		`{{ end }}`,

	SectionOpenFindings: `{{ if .Data.Findings }}{{ .Data.FindingsCount }} open {{ pluralize .Data.FindingsCount "finding" "findings" }} ` +
		`as of {{ .PeriodEnd }} — each is a control whose latest evaluation is failing as of the quarter-end horizon.` +
		`{{ else }}No open findings — every evaluated control is passing as of {{ .PeriodEnd }}.{{ end }}`,

	// Slice 273: vendor_burndown narrative. Generated from the slice-122
	// high-criticality vendor burndown surface. Three scalars + a derived
	// on-time percentage; the templated text varies by total (none /
	// all-on-time / partial-overdue) so the narrative is informative even
	// at the trivial extremes. NO operator-entered fallback — this is a
	// GENERATED section per slice 273 D1.
	SectionVendorBurndown: `{{ if eq .Data.VendorBurndownTotal 0 }}` +
		`No high-criticality vendors are registered in the vendor module as of {{ .PeriodEnd }} — the burndown is empty. ` +
		`Register high-criticality vendors to populate this section.` +
		`{{ else if eq .Data.VendorBurndownPastDue 0 }}` +
		`All {{ .Data.VendorBurndownTotal }} high-criticality {{ pluralize64 .Data.VendorBurndownTotal "vendor" "vendors" }} ` +
		`are current on review cadence as of {{ .PeriodEnd }} (100% on-time).` +
		`{{ else }}` +
		`{{ .Data.VendorBurndownOnTime }} of {{ .Data.VendorBurndownTotal }} high-criticality vendors ` +
		`({{ .Data.VendorBurndownOnTimePct }}%) are current on review cadence as of {{ .PeriodEnd }}; ` +
		`{{ .Data.VendorBurndownPastDue }} {{ pluralize64 .Data.VendorBurndownPastDue "vendor is" "vendors are" }} past due.` +
		`{{ end }}`,

	SectionOperational: `Operational metrics are operator-entered for v1 — phishing pass rate, P1 patch median, ` +
		`incident count, and vendor reviews on time have no automated connector yet (the training connector and ` +
		`vulnerability-scanner connector ship in a later release). Fill in the operational metrics fields, then ` +
		`override this narrative with the quarter's numbers before approving the section.`,

	SectionInvestment: `{{ if gt .Data.SpendUSD 0 }}Security spend for the quarter was ${{ .Data.SpendUSD }}. ` +
		`{{ if .Data.NoBaseline }}Cost per coverage point: n/a — ` +
		`{{ if .Data.NoScopedFrameworks }}no framework has an activated scope{{ else }}{{ noBaseline }}{{ end }}.` +
		`{{ else }}Against a {{ pts .Data.CoverageDelta }} point coverage change, that is approximately ` +
		`${{ printf "%.0f" .Data.CostPerCoveragePoint }} per coverage point gained.{{ end }}` +
		`{{ else }}Investment vs coverage is operator-entered — enter the quarter's security spend (spend_usd). ` +
		`The cost-per-coverage-point is then computed as spend divided by the coverage-trend section's coverage delta. Override this narrative once the figures are in.{{ end }}`,

	SectionAsks: `Asks of the board are authored by the security leader — there is no generated or AI-assisted ` +
		`text for this section. Replace this placeholder with the specific decisions, budget, or headcount ` +
		`the program needs from the board this quarter, then approve the section.`,
}

// renderSectionNarrative renders one section's templated narrative against
// the pack-level periodEnd. Pure, deterministic, NO LLM. The generator
// calls this per section and stores the result in Section.TemplatedText.
func renderSectionNarrative(sec Section, periodEnd string) (string, error) {
	tmpl, ok := sectionTemplates[sec.Key]
	if !ok {
		return "", fmt.Errorf("%w: %q", ErrUnknownSection, sec.Key)
	}
	var sb strings.Builder
	ctx := sectionRenderContext{Section: sec, PeriodEnd: periodEnd}
	if err := tmpl.Execute(&sb, ctx); err != nil {
		return "", fmt.Errorf("board: render section %q: %w", sec.Key, err)
	}
	return strings.TrimSpace(sb.String()), nil
}

// ErrPackSectionMissing marks a stored pack that lacks a section this release
// has. It cannot be rendered, so it cannot be changed or published.
var ErrPackSectionMissing = errors.New("board: pack missing section")

type missingSectionError struct{ key string }

func (e missingSectionError) Error() string {
	return fmt.Sprintf("%v %q", ErrPackSectionMissing, e.key)
}

func (e missingSectionError) Unwrap() error { return ErrPackSectionMissing }

// checkSections reports the first section p should carry and does not.
func (p Pack) checkSections() error {
	for _, key := range p.Keys() {
		if _, ok := p.Sections[key]; !ok {
			return missingSectionError{key: key}
		}
	}
	return nil
}

// RenderPackNarrative renders the whole pack to a single Markdown document —
// the board-ready paste-into-deck artifact (AC-6). It walks SectionKeys in
// canonical order and emits each section's EffectiveText (operator override
// when present, else templated — AC-2). Pure, deterministic, NO LLM.
func RenderPackNarrative(p Pack) (string, error) {
	if err := p.checkSections(); err != nil {
		return "", err
	}
	var sb strings.Builder
	fmt.Fprintf(&sb, "# Quarterly Board Pack — %s\n\n", p.PeriodEnd)
	fmt.Fprintf(&sb, "_Generated %s. Status: %s._\n", p.GeneratedAt, p.Status)

	for i, key := range p.Keys() {
		sec := p.Sections[key]
		fmt.Fprintf(&sb, "\n## %d. %s\n\n", i+1, sectionTitles[key])
		// A draft says which sections a person has approved, as its PDF does.
		if p.Status == PackStatusDraft {
			label := "not approved"
			if sec.Approved {
				label = "approved"
			}
			fmt.Fprintf(&sb, "_Section %s._\n\n", label)
		}
		sb.WriteString(sec.EffectiveText())
		sb.WriteString("\n")
		writeFindingsMarkdown(&sb, sec.Data.Findings)
	}
	writeNarrativeMarkdown(&sb, p.Narrative)
	return strings.TrimRight(sb.String(), "\n \t") + "\n", nil
}
