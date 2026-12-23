// pdf.go — renders a frozen board brief to a PDF byte stream via headless
// Chrome (chromedp). AC-4: "Output formats: PDF + Markdown".
//
// This reuses the EXISTING chromedp render path established by
// internal/policy/pdf (slice 022) — chromedp is already a go.mod
// dependency; this slice adds NO new dependency. The render path is
// intentionally minimal: structured Brief -> simple HTML -> chrome
// PrintToPDF.
//
// The PDF is rendered ON DEMAND from the frozen `content` + `narrative_md`
// (decisions log D5) — it is NOT stored. The render is deterministic, so a
// re-fetch produces the same document; storing the bytes would bloat the
// row for no correctness gain.
//
// PDF correctness is asserted by the integration test via the leading magic
// bytes `%PDF-`. The render path is NOT a stub.
package board

import (
	"context"
	"errors"
	"fmt"
	"html"
	"strings"

	"github.com/mgoodric/security-atlas/internal/pdfrender"
)

// PDFTimeout is retained as a compatibility alias for callers that referenced
// the old per-package render budget. The authoritative, bounded, env-tunable
// deadline now lives on the shared pdfrender.Limiter (slice 475); the handler
// gets it from pdfrender.Default().RenderTimeout(). Kept so existing
// references compile; new code should not read this directly.
//
// Deprecated: use pdfrender.Default().RenderTimeout().
const PDFTimeout = pdfrender.DefaultRenderTimeout

// ErrChromeUnavailable is returned when chromedp could not launch a browser.
// The HTTP handler maps this to 503 so operators can run the platform
// without Chrome (PDF endpoint disabled) until they install it — the brief
// + Markdown still work. It is the shared pdfrender sentinel.
var ErrChromeUnavailable = pdfrender.ErrChromeUnavailable

// RenderPDF returns a PDF byte stream for the frozen brief. The returned
// bytes begin with the literal `%PDF-` magic header.
//
// The render is governed by the process-wide pdfrender.Limiter (slice 475):
// it acquires a concurrency slot (bounded wait → pdfrender.ErrQueueSaturated
// on saturation) and runs under the limiter's bounded render deadline
// (→ pdfrender.ErrRenderDeadline on expiry). Both degrade to 503 at the
// handler — never a 500 or a hung request. The caller-supplied ctx still
// bounds the whole operation (client disconnect / upstream deadline).
func RenderPDF(ctx context.Context, sb StoredBrief) ([]byte, error) {
	if ctx == nil {
		return nil, errors.New("board/pdf: nil context")
	}
	htmlDoc := buildBriefHTML(sb)
	return pdfrender.Default().Do(ctx, func(ctx context.Context) ([]byte, error) {
		buf, err := pdfrender.PrintHTML(ctx, htmlDoc)
		if err != nil {
			return nil, fmt.Errorf("board/pdf: %w", err)
		}
		return buf, nil
	})
}

// buildBriefHTML renders the frozen brief as a minimal, print-friendly HTML
// document: title + posture stat grid + drift summary + top-risks table.
// Intentional simplicity — the brief is a single page (canvas §7.5).
func buildBriefHTML(sb StoredBrief) string {
	b := sb.Content
	var w strings.Builder
	w.WriteString(`<!doctype html><html><head><meta charset="utf-8"><title>`)
	w.WriteString(html.EscapeString("Monthly Board Brief " + b.PeriodEnd))
	w.WriteString(`</title><style>
body { font-family: -apple-system, "Helvetica Neue", Arial, sans-serif; color: #111; line-height: 1.5; max-width: 760px; margin: 0 auto; padding: 24px; }
h1 { font-size: 22pt; border-bottom: 2px solid #333; padding-bottom: 8px; margin-bottom: 4px; }
.sub { color: #555; font-size: 10pt; margin-bottom: 20px; }
h2 { font-size: 14pt; margin-top: 26px; border-bottom: 1px solid #ddd; padding-bottom: 4px; }
.grid { display: flex; flex-wrap: wrap; gap: 10px; margin: 12px 0; }
.card { border: 1px solid #ddd; border-radius: 8px; padding: 10px 12px; min-width: 150px; }
.card .label { font-size: 8pt; text-transform: uppercase; letter-spacing: 0.04em; color: #777; }
.card .pct { font-size: 18pt; font-weight: 600; }
.card .meta { font-size: 9pt; color: #555; }
.state-audit-ready { color: #065f46; }
.state-in-progress { color: #92400e; }
.state-at-risk { color: #991b1b; }
table { width: 100%; border-collapse: collapse; margin: 12px 0; font-size: 10pt; }
th, td { text-align: left; border-bottom: 1px solid #e5e5e5; padding: 6px 8px; }
th { background: #f5f5f5; font-weight: 600; }
.drift { font-size: 11pt; margin: 10px 0; }
</style></head><body>`)

	fmt.Fprintf(&w, `<h1>Monthly Board Brief — %s</h1>`, html.EscapeString(b.PeriodEnd))
	fmt.Fprintf(&w, `<div class="sub">Generated %s · pinned snapshot — posture as of the report date.</div>`,
		html.EscapeString(b.GeneratedAt))

	// Posture stat grid.
	w.WriteString(`<h2>Program posture</h2>`)
	if b.Coverage != nil {
		writeBriefPosture(&w, b)
	} else {
		writeLegacyBriefPosture(&w, b)
	}

	// Drift summary.
	w.WriteString(`<h2>Control drift</h2>`)
	fmt.Fprintf(&w,
		`<div class="drift">Last %d days (%s to %s): net change in passing controls %s — %s.</div>`,
		b.Drift.WindowDays, html.EscapeString(b.Drift.Since), html.EscapeString(b.Drift.Through),
		html.EscapeString(signedInt(b.Drift.Delta)), html.EscapeString(b.Drift.MovementClause()))

	// Top risks table.
	w.WriteString(`<h2>Top risks aging</h2>`)
	if len(b.TopRisks) == 0 {
		w.WriteString(`<div class="drift">No open risks in the register.</div>`)
	} else {
		w.WriteString(`<table><thead><tr><th>#</th><th>Risk</th><th>Category</th>` +
			`<th>Treatment</th><th>Residual</th><th>Age (days)</th></tr></thead><tbody>`)
		for i, r := range b.TopRisks {
			fmt.Fprintf(&w,
				`<tr><td>%d</td><td>%s</td><td>%s</td><td>%s</td><td>%s</td><td>%d</td></tr>`,
				i+1, html.EscapeString(r.Title), html.EscapeString(r.CategoryLabel()),
				html.EscapeString(r.Treatment), html.EscapeString(r.ResidualLabel()), r.AgeDays)
		}
		w.WriteString(`</tbody></table>`)
	}

	w.WriteString(`</body></html>`)
	return w.String()
}

// writeBriefPosture renders the #2210 posture: the program coverage figure
// the board pack reports, one card per framework version, and the
// tenant-wide evidence freshness rate under its own name.
func writeBriefPosture(w *strings.Builder, b Brief) {
	c := b.Coverage
	if c.NoScopedFrameworks() {
		w.WriteString(`<div class="drift">No framework has an activated scope, so no coverage figure is reported.</div>`)
	} else {
		fmt.Fprintf(w, `<div class="drift">Requirement coverage averages %s%% across the %d %s with an activated scope.</div>`,
			html.EscapeString(formatPct(c.CoveragePct)), c.ScopedFrameworkCount,
			pluralize(c.ScopedFrameworkCount, "framework", "frameworks"))
	}
	w.WriteString(`<div class="grid">`)
	for _, fp := range b.Frameworks {
		name := fp.Name
		if fp.Version != "" {
			name += " " + fp.Version
		}
		if fp.ScopeNotSet {
			fmt.Fprintf(w,
				`<div class="card"><div class="label">%s</div><div class="pct">Scope not set</div>`+
					`<div class="meta">no coverage until a framework scope is activated</div></div>`,
				html.EscapeString(name))
			continue
		}
		trend := noBaselineText
		if !fp.NoTrendHistory {
			trend = arrowGlyph(fp.TrendArrow) + " " + signedPts(fp.Delta) + " pts over 90 days"
		}
		stateClass := "state-" + strings.ReplaceAll(fp.State, " ", "-")
		fmt.Fprintf(w,
			`<div class="card"><div class="label">%s</div><div class="pct">%s%%</div>`+
				`<div class="meta">requirement coverage</div>`+
				`<div class="meta">%s</div>`+
				`<div class="meta %s">%s</div></div>`,
			html.EscapeString(name), html.EscapeString(formatPct(fp.CoveragePct)),
			html.EscapeString(trend),
			html.EscapeString(stateClass), html.EscapeString(fp.State))
	}
	w.WriteString(`</div>`)
	note := ""
	if c.FreshnessRefreshFailed {
		note = " " + html.EscapeString(freshnessRefreshFailedNote)
	}
	fmt.Fprintf(w, `<div class="drift">Evidence freshness rate (tenant-wide): %d%% of controls have fresh evidence.%s</div>`,
		c.EvidenceFreshnessRatePct, note)
}

// writeLegacyBriefPosture renders a brief stored before #2210 exactly as it
// rendered then: its figures are the tenant-wide evidence freshness rate.
func writeLegacyBriefPosture(w *strings.Builder, b Brief) {
	w.WriteString(`<div class="grid">`)
	for _, fp := range b.Frameworks {
		stateClass := "state-" + strings.ReplaceAll(fp.State, " ", "-")
		fmt.Fprintf(w,
			`<div class="card"><div class="label">%s</div><div class="pct">%d%%</div>`+
				`<div class="meta">evidence freshness rate (tenant-wide)</div>`+
				`<div class="meta">%s %s pts · controls fresh %d%%</div>`+
				`<div class="meta %s">%s</div></div>`,
			html.EscapeString(fp.Name), legacyInt(fp.CoveragePct),
			html.EscapeString(arrowGlyph(fp.TrendArrow)), html.EscapeString(signedInt(legacyInt(fp.Delta))),
			legacyInt(fp.FreshnessPct),
			html.EscapeString(stateClass), html.EscapeString(fp.State))
	}
	w.WriteString(`</div>`)
}
