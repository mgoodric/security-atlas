// Package eval is the EVALUATION STAGE of the security-atlas evidence
// pipeline (canvas §4.3). It is a read-only consumer of the append-only
// evidence ledger (`evidence_records`, slice 013): it reads evidence,
// applies each control's evidence queries, computes `(control × scope_cell ×
// time) → {pass, fail, na, inconclusive}` plus a freshness status, and
// APPENDS the derived state to `control_evaluations` (slice 012's own table,
// migration _027).
//
// Constitutional invariant #2 — ingestion and evaluation are separated
// stages — is enforced structurally: this package's only writes are its own
// control_evaluations (Store.appendEvaluation) and
// control_evaluation_failures (#3263), neither of which is the evidence ledger.
// It imports no ingestion-side write path. The evidence ledger is also
// append-only at the RLS layer (slice 013: no UPDATE/DELETE policy under
// FORCE), so even a bug here cannot mutate the source-of-truth record.
// Because state is derived purely from the immutable ledger, point-in-time
// replay (AC-7) is always possible.
//
// state.go holds the PURE evaluation logic — deterministic functions with no
// I/O. Given the same evidence they always produce the same result; that
// determinism is what AC-3 (idempotency) and AC-7 (replay) rest on. Wall
// clock enters only as an explicit `now` parameter for the freshness-window
// cutoff; it never leaks into the pass/fail result itself.
package eval

import (
	"encoding/json"
	"sort"
	"time"

	"github.com/mgoodric/security-atlas/internal/control/attestation"
)

// ResultPass / Fail / NA / Inconclusive mirror the `evidence_result` Postgres
// enum. Kept as plain strings so the pure logic has no DB dependency.
const (
	ResultPass         = "pass"
	ResultFail         = "fail"
	ResultNA           = "na"
	ResultInconclusive = "inconclusive"
	// ResultExcepted is written when an active exception covers the cell
	// (#2112). It never comes from evidence and is never a pass.
	ResultExcepted = "excepted"
)

// FreshnessFresh / Stale / NoEvidence mirror the `freshness_status` CHECK
// vocabulary on control_evaluations.
const (
	FreshnessFresh      = "fresh"
	FreshnessStale      = "stale"
	FreshnessNoEvidence = "no_evidence"
)

// defaultFreshnessMaxAge is the fallback window — 90 days, the `monthly`
// class. It matches the NOT NULL DEFAULT 'monthly' on evidence_records so a
// control that omits freshness_class evaluates consistently with its
// evidence rows.
const defaultFreshnessMaxAge = 90 * 24 * time.Hour

// freshnessMaxAgeTable is the canvas §2.3 freshness model: class → max
// acceptable evidence age. realtime 24h · daily 7d · weekly 30d · monthly
// 90d · quarterly 120d · annual 400d.
var freshnessMaxAgeTable = map[string]time.Duration{
	"realtime":  24 * time.Hour,
	"daily":     7 * 24 * time.Hour,
	"weekly":    30 * 24 * time.Hour,
	"monthly":   90 * 24 * time.Hour,
	"quarterly": 120 * 24 * time.Hour,
	"annual":    400 * 24 * time.Hour,
}

// freshnessMaxAge returns the max acceptable evidence age for a freshness
// class. An unknown or empty class (e.g. "hourly", which the evidence enum
// lacks and the bundle parser refuses since #2826) falls back to the monthly default; `ok` is
// always true so callers do not have to special-case the fallback, but the
// distinction is available for logging.
func freshnessMaxAge(class string) (time.Duration, bool) {
	if d, ok := freshnessMaxAgeTable[class]; ok {
		return d, true
	}
	return defaultFreshnessMaxAge, true
}

// FreshnessMaxAge is the exported accessor for the canvas §2.3 freshness
// model — the class -> max-acceptable-evidence-age mapping. It exists so
// sibling packages (slice 016's freshness read model) reuse the SAME mapping
// rather than redefining it. The one other copy is the CASE blocks in
// internal/db/queries/calendar.sql, pinned to this table by
// calendar_freshness_sync_test.go (#2868). An unknown or empty class falls back to the
// `monthly` (90d) default; the returned bool reports whether the class was a
// known member of the table. Callers may surface that in logging but never
// need to special-case it — the returned duration is always usable.
func FreshnessMaxAge(class string) (time.Duration, bool) {
	_, known := freshnessMaxAgeTable[class]
	d, _ := freshnessMaxAge(class)
	return d, known
}

// FreshnessClasses returns every class freshnessMaxAgeTable maps, shortest
// window first. The control-bundle parser derives its allowed set from it, so
// a bundle cannot declare a class the engine has no window for (#2896).
func FreshnessClasses() []string {
	classes := make([]string, 0, len(freshnessMaxAgeTable))
	for c := range freshnessMaxAgeTable {
		classes = append(classes, c)
	}
	sort.Slice(classes, func(i, j int) bool {
		return freshnessMaxAgeTable[classes[i]] < freshnessMaxAgeTable[classes[j]]
	})
	return classes
}

// inWindowRecord is one evidence record that fell INSIDE the freshness window.
// computeResult only ever sees in-window records — the freshness filter
// (inWindowRecords) is applied first. This is the type-level expression of
// anti-criterion P0-2: out-of-window evidence cannot reach the result
// computation.
//
// payload + observedAt carry the JSONB payload bytes and the observed_at stamp
// so the SQL + JSON-path evidence-query evaluators (slice 495) can run over
// each in-window record. The Rego path ignores payload (it sees only result);
// keeping the fields on the in-window struct lets all three evaluators share
// one record set without a second DB read.
//
// kind, ingestedAt and id identify the record for latestAttestationWins
// (#2111): kind picks out attestations, and (observedAt, ingestedAt, id)
// orders them.
type inWindowRecord struct {
	result     string
	observedAt time.Time
	payload    []byte
	kind       string
	ingestedAt time.Time
	id         string
}

// allRecord is one evidence record before the freshness filter — the full
// ledger slice for a (control, scope_cell). Carries observed_at because
// computeFreshness needs the freshest timestamp regardless of window, and
// payload so the in-window slice can hand the JSONB to the SQL / JSON-path
// evaluators (slice 495).
type allRecord struct {
	observedAt time.Time
	result     string
	payload    []byte
	kind       string
	ingestedAt time.Time
	id         string
}

// inWindowRecords filters a full ledger slice down to the records whose
// observed_at is within `class`'s max-age window relative to `now`. The
// window edge is inclusive: observed_at == cutoff is in-window.
func inWindowRecords(all []allRecord, class string, now time.Time) []inWindowRecord {
	maxAge, _ := freshnessMaxAge(class)
	cutoff := now.Add(-maxAge)
	out := make([]inWindowRecord, 0, len(all))
	for _, r := range all {
		if !r.observedAt.Before(cutoff) {
			out = append(out, inWindowRecord{
				result:     r.result,
				observedAt: r.observedAt,
				payload:    r.payload,
				kind:       r.kind,
				ingestedAt: r.ingestedAt,
				id:         r.id,
			})
		}
	}
	return out
}

// latestAttestationWins keeps only the latest manual attestation in an
// in-window record set and passes every other record through unchanged, in
// its original order (#2111). An attestation is a person's current word on
// the control, so a later pass supersedes an earlier fail and a later fail
// supersedes an earlier pass. Automated evidence is not collapsed: any fail
// among it still fails the control through computeResult.
//
// "Latest" is decided by, in order:
//
//  1. min(observed_at, ingested_at), later wins;
//  2. ingested_at, later wins, when that is equal (two attestations
//     stamped the same moment, or a client clock that repeats);
//  3. id, the greater string wins, when both are equal.
//
// The comparison is explicit, so the outcome does not depend on the order
// the records arrive in. A backdated attestation is ordered by the moment
// it claims, so backdating can only make it lose. A future-dated one is
// capped at the moment the platform received it (#2509): ingest accepts
// observed_at up to MaxObservedAtSkew ahead, and without the cap a pusher
// could date a pass a day ahead and outvote every honest later fail.
func latestAttestationWins(records []inWindowRecord) []inWindowRecord {
	latest := -1
	for i, r := range records {
		if r.kind != attestation.Kind {
			continue
		}
		if latest < 0 || attestationAfter(r, records[latest]) {
			latest = i
		}
	}
	if latest < 0 {
		return records
	}
	out := make([]inWindowRecord, 0, len(records))
	for i, r := range records {
		if r.kind == attestation.Kind && i != latest {
			continue
		}
		out = append(out, r)
	}
	return out
}

// attestationAfter reports whether a is later than b under the
// latestAttestationWins order.
func attestationAfter(a, b inWindowRecord) bool {
	if ae, be := attestedAt(a), attestedAt(b); !ae.Equal(be) {
		return ae.After(be)
	}
	if !a.ingestedAt.Equal(b.ingestedAt) {
		return a.ingestedAt.After(b.ingestedAt)
	}
	return a.id > b.id
}

// attestedAt is the moment an attestation counts from:
// min(observed_at, ingested_at). A record with no ingested_at (a fixture
// record) counts from observed_at.
func attestedAt(r inWindowRecord) time.Time {
	if !r.ingestedAt.IsZero() && r.ingestedAt.Before(r.observedAt) {
		return r.ingestedAt
	}
	return r.observedAt
}

// recordsOfKind returns the records one evidence query evaluates over (ADR
// 0028 decision 5, #2818): those of the evidence_kind its manifest declares,
// in their original order. A query that declares no kind sees every record,
// as every query did before #2818; the bundle validator warns on it. A record
// with no kind reaches only such a query, except under matchUnkinded, which
// the fixture runner sets so a test record that omits evidence_kind stands
// for a record of whatever kind the query reads.
func recordsOfKind(records []inWindowRecord, kind string, matchUnkinded bool) []inWindowRecord {
	if kind == "" {
		return records
	}
	out := make([]inWindowRecord, 0, len(records))
	for _, r := range records {
		if r.kind == kind || (matchUnkinded && r.kind == "") {
			out = append(out, r)
		}
	}
	return out
}

// computeResult rolls a set of in-window evidence results into a single
// control state. The precedence, strictest first:
//
//   - zero records          → inconclusive  (absence of evidence is NOT failure)
//   - any `fail`            → fail
//   - any `pass`            → pass          (the control demonstrably operated)
//   - any `inconclusive`    → inconclusive
//   - otherwise (all `na`)  → na
//
// Deterministic: the result depends only on the multiset of result values,
// not on order, count, or wall clock.
func computeResult(records []inWindowRecord) string {
	if len(records) == 0 {
		return ResultInconclusive
	}
	var sawFail, sawPass, sawInconclusive bool
	for _, r := range records {
		switch r.result {
		case ResultFail:
			sawFail = true
		case ResultPass:
			sawPass = true
		case ResultInconclusive:
			sawInconclusive = true
		}
	}
	switch {
	case sawFail:
		return ResultFail
	case sawPass:
		return ResultPass
	case sawInconclusive:
		return ResultInconclusive
	default:
		return ResultNA
	}
}

// computeFreshness classifies a control's evidence freshness relative to its
// freshness class:
//
//   - zero records                       → no_evidence
//   - freshest observed_at within window → fresh
//   - freshest observed_at past window   → stale
//
// `stale` is orthogonal to the pass/fail result: a control can be pass+stale
// (the freshest passing evidence is old) or pass+fresh.
func computeFreshness(all []allRecord, class string, now time.Time) string {
	if len(all) == 0 {
		return FreshnessNoEvidence
	}
	maxAge, _ := freshnessMaxAge(class)
	cutoff := now.Add(-maxAge)
	var freshest time.Time
	for _, r := range all {
		if r.observedAt.After(freshest) {
			freshest = r.observedAt
		}
	}
	if freshest.Before(cutoff) {
		return FreshnessStale
	}
	return FreshnessFresh
}

// inWindowRecordsToJSON marshals the in-window record set to a JSONB array
// suitable for the SQL evidence-query CTE ($1::jsonb). Each element is
// {result, observed_at, payload}; payload is the record's raw JSONB (decoded so
// it nests as an object/array, not a quoted string). Pure (no I/O) so the SQL
// path's parameter construction is unit-testable without a DB.
func inWindowRecordsToJSON(records []inWindowRecord) ([]byte, error) {
	type elem struct {
		Result     string          `json:"result"`
		ObservedAt time.Time       `json:"observed_at"`
		Payload    json.RawMessage `json:"payload"`
	}
	out := make([]elem, 0, len(records))
	for _, r := range records {
		p := r.payload
		if len(p) == 0 {
			p = []byte("null")
		}
		out = append(out, elem{Result: r.result, ObservedAt: r.observedAt, Payload: json.RawMessage(p)})
	}
	return json.Marshal(out)
}

// latestObservedAt returns the freshest observed_at across a ledger slice, or
// the zero time when the slice is empty. Used to populate
// control_evaluations.last_observed_at.
func latestObservedAt(all []allRecord) time.Time {
	var latest time.Time
	for _, r := range all {
		if r.observedAt.After(latest) {
			latest = r.observedAt
		}
	}
	return latest
}
