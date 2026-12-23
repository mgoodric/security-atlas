// Package board is the MONTHLY BOARD BRIEF generator of security-atlas
// (slice 031). It assembles a single-page, board-ready posture snapshot —
// per-framework posture, drift in the last 30 days, top-3 risks aging — and
// persists it as a PINNED, IMMUTABLE snapshot (canvas §7.5).
//
// The defining property is immutability. A board brief is a FROZEN snapshot:
// the board reads what posture WAS at the report date even if live state
// changes afterward. Two things enforce this:
//
//   - The `board_briefs` table is append-only by construction (slice 031
//     migration `_031`: SELECT + INSERT RLS policies only, no UPDATE/DELETE
//     under FORCE ROW LEVEL SECURITY). There is no SQL path to mutate a brief
//     row.
//   - The structured metrics are serialized into `content` (JSONB) and the
//     rendered narrative into `narrative_md` (TEXT) at generation time. Every
//     read returns those frozen columns verbatim — AC-5.
//
// The narrative is TEMPLATED — Go `text/template` over the structured Brief
// (see narrative.go). There is NO LLM in v1 (AC-6, P0 anti-criterion): this
// package imports no inference client, opens no network connection, and has
// no Ollama / cloud-LLM path. The CLAUDE.md AI-assist boundary is honored by
// the absence of any AI path, not by a flag.
//
// Constitutional invariants honored:
//
//   - Invariant 6 (tenant isolation): the Store opens a transaction, applies
//     the tenant GUC via internal/tenancy, and runs every query inside it so
//     RLS is enforced. Cross-tenant brief reads return ErrNotFound.
//   - Invariant 2 (separated stages): the Generator is a pure READER of the
//     slice-012 / slice-016 read models (control_drift_snapshots,
//     evidence_freshness), the dashboard's per-framework posture query, and
//     the risks + frameworks tables. Its only write
//     target is `board_briefs` — it never writes a ledger.
package board

import (
	"errors"
	"fmt"
	"math"
	"strconv"
	"time"

	"github.com/google/uuid"

	"github.com/mgoodric/security-atlas/internal/db/dbx"
	"github.com/mgoodric/security-atlas/internal/risk"
)

// ErrBadPeriodEnd is returned (wrapped) when a period_end string is not a
// valid YYYY-MM-DD date. The HTTP layer maps it to 400.
var ErrBadPeriodEnd = errors.New("board: period_end must be a YYYY-MM-DD date")

// DriftWindow is the lookback window for the brief's "recent drift" section.
// Canvas §7.5: the monthly brief reports "drift in the last 30 days".
const DriftWindow = 30 * 24 * time.Hour

// TopRisksCount is how many risks the brief's "top-3 risks aging" section
// surfaces. Canvas §7.5: "single page, posture + drift + top-3 risks".
const TopRisksCount = 3

// Brief is the structured monthly board brief — the shape that is frozen
// into `board_briefs.content` (JSONB) at generation time and read back
// verbatim on every fetch (AC-5). Every field is JSON-tagged so the frozen
// content is self-describing.
type Brief struct {
	// PeriodEnd is the report date the brief is pinned to (YYYY-MM-DD).
	PeriodEnd string `json:"period_end"`
	// GeneratedAt is the wall-clock generation time (RFC3339).
	GeneratedAt string `json:"generated_at"`
	// Frameworks is the per-framework posture summary (AC-2). Since #2210 it
	// is one row per framework version from the dashboard's posture query,
	// the same rows the board pack's posture section carries.
	Frameworks []FrameworkPosture `json:"frameworks"`
	// Coverage is the program coverage figure, the same one the board pack's
	// coverage_trend section reports (#2210). Nil on a brief stored before
	// it existed: such a brief's framework rows hold the tenant-wide
	// evidence freshness rate and render as they always did.
	Coverage *CoverageSummary `json:"coverage,omitempty"`
	// Drift is the 30-day control-drift summary (AC-2).
	Drift DriftSummary `json:"drift"`
	// TopRisks is the top-3 risks aging, ranked by residual severity then
	// age (AC-2).
	TopRisks []RiskAging `json:"top_risks"`
	// Exceptions is the deterministic exception-status aggregate (slice 751).
	Exceptions ExceptionSummary `json:"exceptions"`
}

// ExceptionSummary is the brief's DETERMINISTIC, RLS-scoped exception-status
// aggregate (slice 751) — the ground truth an exception-status board narrative
// claim is checked against. It carries exactly the three numbers judged
// board-grade (decisions log D1 in
// docs/audit-log/751-board-narrative-exception-status-decisions.md); every
// other exception fact the register holds is deliberately absent, so a number
// outside these three cannot be grounded and therefore cannot reach the board.
//
// The aggregate is computed under the caller's tenant GUC over the slice-021
// `exceptions` table, which carries FORCE ROW LEVEL SECURITY — cross-tenant
// waivers are invisible to the count, not filtered out of it (invariant #6).
//
// A frozen pre-slice-751 brief deserializes this as the zero value. That is
// indistinguishable from a genuinely empty exception register in the STORED
// content; the AI-narrative surface never reads a stored brief — it grounds on
// a live Generator.Assemble, which always populates the aggregate (decisions
// log D4).
type ExceptionSummary struct {
	// ActiveCount is how many exceptions are in force (status='active') as of
	// the brief's generation time. THE headline number: accepted risk the
	// program is currently carrying under an explicit waiver.
	ActiveCount int `json:"active_count"`
	// PastDueCount is how many of those active exceptions are already past
	// their own `expires_at` — a waiver still in force beyond the sunset date
	// it was granted under. The governance-hygiene number.
	PastDueCount int `json:"past_due_count"`
	// OldestActiveAgeDays is the age in days of the longest-standing active
	// exception, measured from when the waiver started applying
	// (effective_from, falling back to approved_at then requested_at). Zero
	// when no exception is active.
	OldestActiveAgeDays int `json:"oldest_active_age_days"`
}

// FrameworkPosture is one framework version's posture row in the brief: the
// board pack's row type (#2210), so the brief and the pack cannot drift
// apart.
//
// A brief stored before #2210 carries the slice-031 shape under the same
// JSON names: integer coverage_pct and freshness_pct holding the tenant-wide
// evidence freshness figures, and delta as the 30-day drift count. Those
// decode into this type unchanged; Brief.Coverage being nil marks them, and
// the renderers word them as before.
type FrameworkPosture = PackFrameworkPosture

// CoverageSummary is the brief's program coverage figure (#2210).
type CoverageSummary struct {
	// CoveragePct is the unweighted mean of the scoped frameworks' coverage,
	// the board pack's coverage_trend figure (#2056 decision D5). Zero and
	// not reported when ScopedFrameworkCount is 0.
	CoveragePct float64 `json:"coverage_pct"`
	// ScopedFrameworkCount is how many framework versions have an activated
	// scope, the frameworks the mean is over.
	ScopedFrameworkCount int `json:"scoped_framework_count"`
	// EvidenceFreshnessRatePct is the tenant-wide share of controls whose
	// evidence is fresh [0,100], rounded. It is a freshness rate, not
	// coverage, and is always labelled so.
	EvidenceFreshnessRatePct int `json:"evidence_freshness_rate_pct"`
	// FreshnessRefreshFailed marks a brief whose freshness read model could
	// not be refreshed at generation, so the rate may be out of date (#3360).
	FreshnessRefreshFailed bool `json:"freshness_refresh_failed,omitempty"`
}

// freshnessRefreshFailedNote is what the narrative and the PDF add to the rate.
const freshnessRefreshFailedNote = "The freshness data could not be refreshed when this brief was generated, so this rate may be out of date."

// NoScopedFrameworks reports that no framework has an activated scope, so
// there is no coverage figure to state.
func (c CoverageSummary) NoScopedFrameworks() bool { return c.ScopedFrameworkCount == 0 }

// DriftSummary is the brief's 30-day control-drift section.
type DriftSummary struct {
	// WindowDays is the lookback window in days (30 for the monthly brief).
	WindowDays int `json:"window_days"`
	// Since / Through bound the window (YYYY-MM-DD).
	Since   string `json:"since"`
	Through string `json:"through"`
	// Delta is the net change in passing controls over the window
	// (controls_passing on the latest snapshot minus the earliest). It is
	// NOT started-passing minus flipped-out: a control can fail and recover
	// inside the window, so render it beside both counts, labelled as net.
	Delta int `json:"delta"`
	// FlippedOutCount is how many controls drifted OUT of passing in the
	// window.
	FlippedOutCount int `json:"flipped_out_count"`
	// StartedPassingCount is how many controls pass on the latest snapshot
	// that were not passing on some earlier day in the window (#2195). Nil on
	// a brief stored before it existed: those render without a gains count
	// rather than claiming zero.
	StartedPassingCount *int `json:"started_passing_count,omitempty"`
}

// MovementClause says which way controls moved in the window, for the
// sentence that follows the net change: "3 control(s) started passing and 1
// control(s) drifted out of passing". A brief stored before
// StartedPassingCount existed states only the losses, as it always did.
func (d DriftSummary) MovementClause() string {
	out := "no controls drifted out of passing"
	if d.FlippedOutCount > 0 {
		out = fmt.Sprintf("%d control(s) drifted out of passing", d.FlippedOutCount)
	}
	if d.StartedPassingCount == nil {
		return out
	}
	if *d.StartedPassingCount == 0 && d.FlippedOutCount == 0 {
		return "no controls started or stopped passing"
	}
	return fmt.Sprintf("%d control(s) started passing and %s", *d.StartedPassingCount, out)
}

// RiskAging is one risk in the brief's "top-3 risks aging" section.
type RiskAging struct {
	// ID is the risk's UUID.
	ID string `json:"id"`
	// Title is the risk title.
	Title string `json:"title"`
	// Category is the slug of the risk's category.
	Category string `json:"category"`
	// CategoryName is the organisation's display name for the category
	// (#1814). Briefs and packs stored before it existed lack it; render
	// through Label, which falls back to the slug.
	CategoryName string `json:"category_name,omitempty"`
	// Treatment is the current treatment status.
	Treatment string `json:"treatment"`
	// Methodology is the risk's scoring methodology (#2185). It says what
	// ResidualSeverity is: a 1..25 severity, or for "fair" a dollar amount.
	// Briefs and packs stored before it existed lack it and read as 5x5.
	Methodology string `json:"methodology,omitempty"`
	// ResidualSeverity is the residual scalar used for ranking, read from
	// the risk's residual_score JSONB (falling back to inherent_score) —
	// see generator.go. On a Monetary risk it is dollars, not 1..25.
	ResidualSeverity float64 `json:"residual_severity"`
	// Unscored marks a risk with neither a residual nor an inherent score,
	// logged before it is assessed (#2511). It ranks last and prints as
	// "Unscored", not as a severity of 0. Briefs and packs stored before it
	// existed lack it.
	Unscored bool `json:"unscored,omitempty"`
	// AgeDays is the age-since-treatment proxy: now - updated_at, in days
	// (decisions log D4 — risks have no treatment-applied timestamp).
	AgeDays int `json:"age_days"`
}

// CategoryLabel is the category as a reader sees it: the organisation's
// name, or the slug for a brief or pack stored before names were frozen
// into it.
func (r RiskAging) CategoryLabel() string {
	if r.CategoryName != "" {
		return r.CategoryName
	}
	return r.Category
}

// Monetary reports whether ResidualSeverity is a dollar amount (a FAIR
// risk) rather than a 1..25 severity (#2185).
func (r RiskAging) Monetary() bool {
	return risk.Monetary(dbx.RiskMethodology(r.Methodology))
}

// Band is the residual's Low/Medium/High band, or "" for a Monetary or
// Unscored risk: neither has a 5x5 band.
func (r RiskAging) Band() string {
	if r.Monetary() || r.Unscored {
		return ""
	}
	return risk.SeverityBand(r.ResidualSeverity)
}

// ResidualLabel is the residual as the PDF and narrative print it: an
// unscored risk as "Unscored", a FAIR risk in whole dollars ("$250,000"),
// anything else as its 1..25 severity and band ("12.0 Medium"). Matches
// the web board-pack table.
func (r RiskAging) ResidualLabel() string {
	if r.Unscored {
		return "Unscored"
	}
	if r.Monetary() {
		return formatDollars(r.ResidualSeverity)
	}
	return fmt.Sprintf("%.1f %s", r.ResidualSeverity, r.Band())
}

// formatDollars renders a dollar amount rounded to whole dollars with
// thousands separators, as the web's formatDollars does ("$1,250,000",
// "-$40").
func formatDollars(v float64) string {
	if math.IsNaN(v) || math.IsInf(v, 0) {
		return "n/a"
	}
	n := int64(math.Round(v))
	sign := ""
	if n < 0 {
		sign, n = "-", -n
	}
	digits := strconv.FormatInt(n, 10)
	out := make([]byte, 0, len(digits)+len(digits)/3)
	for i := range len(digits) {
		if i > 0 && (len(digits)-i)%3 == 0 {
			out = append(out, ',')
		}
		out = append(out, digits[i])
	}
	return sign + "$" + string(out)
}

// StoredBrief is a frozen brief as it lives in the `board_briefs` table —
// the Brief plus its row identity. Returned by the Store's read methods.
type StoredBrief struct {
	ID          uuid.UUID
	PeriodEnd   string // YYYY-MM-DD
	GeneratedAt time.Time
	Content     Brief
	NarrativeMd string
}
