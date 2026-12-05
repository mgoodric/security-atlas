package soc2import

// Pure-Go unit coverage for the helpers in import.go. The integration
// suite (import_test.go, build tag `integration`) exercises Import /
// importIntoTx end-to-end against a real Postgres; this file covers the
// shapes that don't need a DB:
//
//   - uuidFromString    — deterministic UUIDv5 derivation
//   - uuidString        — pgtype.UUID → canonical string (valid + invalid)
//   - parseDate         — RFC3339 date parsing (empty + valid + malformed)
//   - edgeContentEqual  — equality predicate over the four edge attributes
//   - Import            — BeginTx-error branch via a stub pgxBeginner
//
// Together with the existing loader_test.go these push internal/api/soc2import
// from 25.2% unit-only toward the merged-coverage 70%+ slice 310 target;
// the merged lift comes from enrolling the integration suite in CI's
// -coverpkg list (see .github/workflows/ci.yml + slice 310 PR notes).

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"

	"github.com/mgoodric/security-atlas/internal/db/dbx"
)

// uuidFromString is deterministic — the same seed must always map to
// the same UUID. Different seeds must map to different UUIDs. Both are
// load-bearing for idempotent re-imports (slice 007 ISC-15).
func TestUUIDFromString_Deterministic(t *testing.T) {
	t.Parallel()
	a := uuidFromString("framework-soc2")
	b := uuidFromString("framework-soc2")
	if a != b {
		t.Fatalf("uuidFromString not deterministic: %v vs %v", a, b)
	}
	if !a.Valid {
		t.Fatal("uuidFromString returned an invalid pgtype.UUID")
	}
}

func TestUUIDFromString_DistinctSeedsDiffer(t *testing.T) {
	t.Parallel()
	a := uuidFromString("framework-soc2")
	b := uuidFromString("framework-iso27001")
	if a == b {
		t.Fatalf("distinct seeds collided: %v", a)
	}
}

func TestUUIDFromString_EmptySeed(t *testing.T) {
	t.Parallel()
	got := uuidFromString("")
	if !got.Valid {
		t.Fatal("empty seed should still produce a valid pgtype.UUID")
	}
	// Stable second call with the same empty seed.
	again := uuidFromString("")
	if again != got {
		t.Fatalf("empty seed not deterministic: %v vs %v", got, again)
	}
}

// uuidString returns "" for the zero/invalid pgtype.UUID and the canonical
// hyphenated 36-character form for a valid one. importIntoTx feeds the
// result of uuidFromString into the Report — testing the round-trip locks
// the contract.
func TestUUIDString_ValidRoundTrip(t *testing.T) {
	t.Parallel()
	id := uuidFromString("round-trip-seed")
	s := uuidString(id)
	if len(s) != 36 {
		t.Fatalf("canonical UUID string should be 36 chars; got %q (len=%d)", s, len(s))
	}
	if strings.Count(s, "-") != 4 {
		t.Fatalf("canonical UUID string should have 4 hyphens; got %q", s)
	}
}

func TestUUIDString_InvalidReturnsEmpty(t *testing.T) {
	t.Parallel()
	if got := uuidString(pgtype.UUID{}); got != "" {
		t.Fatalf("invalid pgtype.UUID should stringify to %q; got %q", "", got)
	}
	if got := uuidString(pgtype.UUID{Valid: false}); got != "" {
		t.Fatalf("Valid=false should stringify to %q; got %q", "", got)
	}
}

// parseDate accepts "" (no date) and the YYYY-MM-DD form; anything else is an
// error, so a typo cannot silently blank a stored effective_from (#3147).
func TestParseDate_Empty(t *testing.T) {
	t.Parallel()
	got, err := parseDate("")
	if err != nil {
		t.Fatalf("empty string is no date, not an error: %v", err)
	}
	if got.Valid {
		t.Fatalf("empty string should produce invalid pgtype.Date; got %+v", got)
	}
}

func TestParseDate_Valid(t *testing.T) {
	t.Parallel()
	got, err := parseDate("2017-04-01")
	if err != nil {
		t.Fatal(err)
	}
	if !got.Valid {
		t.Fatal("valid ISO date should produce a valid pgtype.Date")
	}
	if got.Time.Year() != 2017 || got.Time.Month() != 4 || got.Time.Day() != 1 {
		t.Fatalf("parsed date wrong: %+v", got.Time)
	}
}

func TestParseDate_Malformed(t *testing.T) {
	t.Parallel()
	for _, bad := range []string{
		"not-a-date",
		"2017/04/01",
		"April 1 2017",
		"2017-13-01", // month 13
		"2017-04",    // missing day
		" 2017-04-01",
	} {
		bad := bad
		t.Run(bad, func(t *testing.T) {
			t.Parallel()
			got, err := parseDate(bad)
			if err == nil || got.Valid {
				t.Fatalf("parseDate(%q) should be an error; got %+v, %v", bad, got, err)
			}
		})
	}
}

// edgeContentEqual returns true only when every one of the four content
// attributes match. Used by importIntoTx to decide Unchanged vs Updated
// on a re-import. Each branch must reject if its field differs.
func TestEdgeContentEqual_AllEqual(t *testing.T) {
	t.Parallel()
	row := dbx.FwToScfEdge{
		RelationshipType:  dbx.StrmRelationshipType("equal"),
		Strength:          0.9,
		SourceAttribution: dbx.CrosswalkSourceAttribution("community_draft"),
		Rationale:         "same content",
	}
	if !edgeContentEqual(row,
		dbx.StrmRelationshipType("equal"),
		0.9,
		dbx.CrosswalkSourceAttribution("community_draft"),
		"same content",
	) {
		t.Fatal("edgeContentEqual should return true when all four attributes match")
	}
}

func TestEdgeContentEqual_RelationshipTypeDiffers(t *testing.T) {
	t.Parallel()
	row := dbx.FwToScfEdge{
		RelationshipType:  dbx.StrmRelationshipType("equal"),
		Strength:          0.9,
		SourceAttribution: dbx.CrosswalkSourceAttribution("community_draft"),
		Rationale:         "x",
	}
	if edgeContentEqual(row,
		dbx.StrmRelationshipType("subset_of"),
		0.9,
		dbx.CrosswalkSourceAttribution("community_draft"),
		"x",
	) {
		t.Fatal("edgeContentEqual must reject when relationship_type differs")
	}
}

func TestEdgeContentEqual_StrengthDiffers(t *testing.T) {
	t.Parallel()
	row := dbx.FwToScfEdge{
		RelationshipType:  dbx.StrmRelationshipType("equal"),
		Strength:          0.9,
		SourceAttribution: dbx.CrosswalkSourceAttribution("community_draft"),
		Rationale:         "x",
	}
	if edgeContentEqual(row,
		dbx.StrmRelationshipType("equal"),
		0.7,
		dbx.CrosswalkSourceAttribution("community_draft"),
		"x",
	) {
		t.Fatal("edgeContentEqual must reject when strength differs")
	}
}

func TestEdgeContentEqual_SourceAttributionDiffers(t *testing.T) {
	t.Parallel()
	row := dbx.FwToScfEdge{
		RelationshipType:  dbx.StrmRelationshipType("equal"),
		Strength:          0.9,
		SourceAttribution: dbx.CrosswalkSourceAttribution("community_draft"),
		Rationale:         "x",
	}
	if edgeContentEqual(row,
		dbx.StrmRelationshipType("equal"),
		0.9,
		dbx.CrosswalkSourceAttribution("scf_official"),
		"x",
	) {
		t.Fatal("edgeContentEqual must reject when source_attribution differs")
	}
}

func TestEdgeContentEqual_RationaleDiffers(t *testing.T) {
	t.Parallel()
	row := dbx.FwToScfEdge{
		RelationshipType:  dbx.StrmRelationshipType("equal"),
		Strength:          0.9,
		SourceAttribution: dbx.CrosswalkSourceAttribution("community_draft"),
		Rationale:         "old rationale",
	}
	if edgeContentEqual(row,
		dbx.StrmRelationshipType("equal"),
		0.9,
		dbx.CrosswalkSourceAttribution("community_draft"),
		"new rationale",
	) {
		t.Fatal("edgeContentEqual must reject when rationale differs")
	}
}

// stubBeginner satisfies pgxBeginner without touching a real DB. It's the
// cheapest way to assert Import's BeginTx-error branch wraps the cause
// with the canonical "crosswalk: begin tx" prefix.
type stubBeginner struct {
	err error
}

func (s stubBeginner) BeginTx(_ context.Context, _ pgx.TxOptions) (pgx.Tx, error) {
	return nil, s.err
}

func TestImport_BeginTxErrorIsWrapped(t *testing.T) {
	t.Parallel()
	sentinel := errors.New("test-sentinel-begin-failure")
	report, err := Import(context.Background(), stubBeginner{err: sentinel}, &Crosswalk{})
	if err == nil {
		t.Fatal("Import should fail when BeginTx fails")
	}
	if !errors.Is(err, sentinel) {
		t.Fatalf("error chain should wrap the sentinel; got %v", err)
	}
	if !strings.Contains(err.Error(), "crosswalk: begin tx") {
		t.Fatalf("error message should carry the 'crosswalk: begin tx' prefix; got %q", err.Error())
	}
	// Report carries a map field so it isn't directly comparable; assert
	// the load-bearing zero fields instead. On a BeginTx failure none of
	// the importIntoTx counters should be touched.
	if report.FrameworkSlug != "" || report.RequirementsCreated != 0 || report.EdgesCreated != 0 {
		t.Fatalf("Import should return a zero Report on failure; got %+v", report)
	}
}

// attributionRank orders provenance scf_official > community_draft >
// org_internal (issue #1754); an unknown label ranks below all three.
func TestAttributionRank_Order(t *testing.T) {
	t.Parallel()
	official := attributionRank(dbx.CrosswalkSourceAttributionScfOfficial)
	draft := attributionRank(dbx.CrosswalkSourceAttributionCommunityDraft)
	org := attributionRank(dbx.CrosswalkSourceAttributionOrgInternal)
	unknown := attributionRank(dbx.CrosswalkSourceAttribution("bogus"))
	if official <= draft || draft <= org || org <= unknown {
		t.Fatalf("rank order wrong: official=%d draft=%d org=%d unknown=%d", official, draft, org, unknown)
	}
}

// reseedTier (#1849): changed content restarts at the new source's ADR 0018
// §2 seed tier, except on a rejected edge, which only a reviewer reopens.
func TestReseedTier(t *testing.T) {
	t.Parallel()
	const (
		official = dbx.CrosswalkSourceAttributionScfOfficial
		draftSrc = dbx.CrosswalkSourceAttributionCommunityDraft
		org      = dbx.CrosswalkSourceAttributionOrgInternal
		draft    = dbx.CrosswalkMappingTierDraft
		review   = dbx.CrosswalkMappingTierUnderReview
		verified = dbx.CrosswalkMappingTierVerified
		rejected = dbx.CrosswalkMappingTierRejected
	)
	cases := []struct {
		current     dbx.CrosswalkMappingTier
		incoming    dbx.CrosswalkSourceAttribution
		want        dbx.CrosswalkMappingTier
		wantChanged bool
	}{
		{draft, official, verified, true},
		{review, official, verified, true},
		{verified, official, verified, false},
		{rejected, official, rejected, false},
		{draft, draftSrc, draft, false},
		{review, draftSrc, draft, true},
		{verified, draftSrc, draft, true},
		{rejected, draftSrc, rejected, false},
		{verified, org, draft, true},
		{rejected, org, rejected, false},
	}
	for _, tc := range cases {
		got, changed := reseedTier(tc.current, tc.incoming)
		if got != tc.want || changed != tc.wantChanged {
			t.Errorf("reseedTier(%s, %s) = (%s, %v); want (%s, %v)", tc.current, tc.incoming, got, changed, tc.want, tc.wantChanged)
		}
	}
}

// Every source_attribution enum value carries a nonzero rank (#1849). An
// unranked value ranks 0, so any import would overwrite it; adding an enum
// value without a ranking decision fails here instead.
func TestAttributionRank_CoversEveryEnumValue(t *testing.T) {
	t.Parallel()
	for _, a := range dbx.AllCrosswalkSourceAttributionValues() {
		if attributionRank(a) == 0 {
			t.Errorf("source_attribution %q has no attributionRank", a)
		}
	}
}

// testID derives a distinct, stable row id for a pure-Go test.
func testID(seed string) pgtype.UUID { return uuidFromString("test-" + seed) }

// staleEdges retires only unlisted edges whose provenance the crosswalk
// writes (#1971); listed edges and other sources' edges are left alone.
func TestStaleEdges(t *testing.T) {
	t.Parallel()
	row := func(code, anchor, anchorRow string, attr dbx.CrosswalkSourceAttribution) dbx.ListFwToScfEdgesForVersionForUpdateRow {
		return dbx.ListFwToScfEdgesForVersionForUpdateRow{
			FrameworkRequirementID: testID(code),
			ScfAnchorID:            testID(anchorRow),
			RequirementCode:        code,
			ScfID:                  anchor,
			SourceAttribution:      attr,
			MappingTier:            dbx.CrosswalkMappingTierDraft,
		}
	}
	community := dbx.CrosswalkSourceAttributionCommunityDraft
	official := dbx.CrosswalkSourceAttributionScfOfficial
	stored := []dbx.ListFwToScfEdgesForVersionForUpdateRow{
		row("R-1", "IAC-14", "IAC-14@new", community), // listed: kept
		row("R-1", "IAC-14", "IAC-14@old", community), // same code, older release row: retired
		row("R-1", "IAC-10", "IAC-10@new", community), // remapped away: retired
		row("R-2", "IAC-37", "IAC-37@new", official),  // unlisted, another source: kept, reported
		row("R-3", "IAC-06", "IAC-06@old", community), // requirement dropped: retired
	}
	listed := map[edgeKey]bool{{testID("R-1").Bytes, testID("IAC-14@new").Bytes}: true}
	owned := map[dbx.CrosswalkSourceAttribution]bool{community: true}

	// No recorded source (pre-#1971 rows): a YAML import owns them.
	retire, keep := staleEdges(stored, listed, "yaml:x.yaml", owned)

	var got []string
	for _, e := range retire {
		got = append(got, e.RequirementCode+"->"+e.ScfID)
	}
	if strings.Join(got, ",") != "R-1->IAC-14,R-1->IAC-10,R-3->IAC-06" {
		t.Fatalf("retire = %v; want R-1->IAC-14 (old row), R-1->IAC-10, R-3->IAC-06", got)
	}
	if len(keep) != 1 || keep[0].ScfID != "IAC-37" {
		t.Fatalf("keep = %+v; want only the scf_official R-2->IAC-37 edge", keep)
	}
	if p := catalogEdge(retire[1]); p.Attribution != "community_draft" || p.Tier != "draft" || p.SCFAnchor != "IAC-10" || p.Source != LegacySource {
		t.Fatalf("catalogEdge = %+v", p)
	}
}

// Each source retires only the edges it wrote; a workbook import never
// retires a pre-#1971 edge with no recorded source (#1971).
func TestStaleEdges_ScopedToSource(t *testing.T) {
	t.Parallel()
	src := func(s string) *string { return &s }
	community := dbx.CrosswalkSourceAttributionCommunityDraft
	stored := []dbx.ListFwToScfEdgesForVersionForUpdateRow{
		{ScfAnchorID: testID("A-1"), RequirementCode: "R-1", ScfID: "A-1", SourceAttribution: community, CrosswalkSource: src("yaml:x.yaml")},
		{ScfAnchorID: testID("A-2"), RequirementCode: "R-2", ScfID: "A-2", SourceAttribution: community, CrosswalkSource: src("scf-workbook:ISO 27001 2022")},
		{ScfAnchorID: testID("A-3"), RequirementCode: "R-3", ScfID: "A-3", SourceAttribution: community},
	}
	owned := map[dbx.CrosswalkSourceAttribution]bool{community: true}
	cases := []struct {
		source string
		want   string
	}{
		{"yaml:x.yaml", "R-1,R-3"},
		{"yaml:other.yaml", "R-3"},
		{"scf-workbook:ISO 27001 2022", "R-2"},
		{"scf-workbook:ISO 27002 2022=A.", ""},
		{"", "R-3"},
	}
	for _, c := range cases {
		retire, keep := staleEdges(stored, map[edgeKey]bool{}, c.source, owned)
		var got []string
		for _, e := range retire {
			got = append(got, e.RequirementCode)
		}
		if strings.Join(got, ",") != c.want {
			t.Errorf("source %q retired %v; want %q", c.source, got, c.want)
		}
		if len(retire)+len(keep) != len(stored) {
			t.Errorf("source %q: retire+keep = %d; want %d", c.source, len(retire)+len(keep), len(stored))
		}
	}
}

func TestRetiredBySourceAndSourceParam(t *testing.T) {
	t.Parallel()
	r := Report{EdgesRetired: []CatalogEdge{{Source: "yaml:a"}, {Source: "yaml:a"}, {Source: LegacySource}}}
	got := r.RetiredBySource()
	if got["yaml:a"] != 2 || got[LegacySource] != 1 || len(got) != 2 {
		t.Fatalf("RetiredBySource = %v", got)
	}
	if n := retireNote("yaml:a"); n != "retired: dropped by crosswalk yaml:a" {
		t.Fatalf("retireNote = %q", n)
	}
	if n := restoreNote(""); n != "restored: listed again by crosswalk "+LegacySource {
		t.Fatalf("restoreNote = %q", n)
	}
	if sourceParam("") != nil {
		t.Fatal("an empty source must be stored as NULL")
	}
	if p := sourceParam("yaml:a"); p == nil || *p != "yaml:a" {
		t.Fatalf("sourceParam(yaml:a) = %v", p)
	}
}

func TestStaleEdges_NothingStored(t *testing.T) {
	t.Parallel()
	retire, keep := staleEdges(nil, map[edgeKey]bool{}, "", map[dbx.CrosswalkSourceAttribution]bool{})
	if len(retire) != 0 || len(keep) != 0 {
		t.Fatalf("empty input gave retire=%v keep=%v", retire, keep)
	}
}

// isFrozenVersionStatus mirrors enforce_framework_requirement_immutability,
// which freezes current, legacy and withdrawn versions (#1730). Adding an
// enum value (a draft stage, say) fails here until it is classified.
func TestIsFrozenVersionStatus(t *testing.T) {
	t.Parallel()
	frozen := map[dbx.FrameworkVersionStatus]bool{
		dbx.FrameworkVersionStatusCurrent:   true,
		dbx.FrameworkVersionStatusLegacy:    true,
		dbx.FrameworkVersionStatusWithdrawn: true,
	}
	for _, s := range dbx.AllFrameworkVersionStatusValues() {
		want, known := frozen[s]
		if !known {
			t.Errorf("framework_version_status %q is not classified as frozen or not", s)
			continue
		}
		if got := isFrozenVersionStatus(s); got != want {
			t.Errorf("isFrozenVersionStatus(%q) = %v; want %v", s, got, want)
		}
	}
	if isFrozenVersionStatus(dbx.FrameworkVersionStatus("draft")) {
		t.Error("an unfrozen status must not read as frozen")
	}
}

// #3147: DeleteFramework refuses these before it touches the database, so a
// nil handle is enough.
func TestDeleteFramework_RefusesBeforeTheDatabase(t *testing.T) {
	t.Parallel()
	for slug, want := range map[string]string{
		"":     "slug is required",
		"  ":   "slug is required",
		"scf":  "control spine",
		" scf": "control spine",
	} {
		plan, err := DeleteFramework(context.Background(), nil, slug, DeleteFrameworkOptions{Execute: true})
		if err == nil || !strings.Contains(err.Error(), want) {
			t.Fatalf("DeleteFramework(%q): err = %v, want %q", slug, err, want)
		}
		if plan.Deleted {
			t.Fatalf("DeleteFramework(%q) reported a delete", slug)
		}
	}
}

func TestFormatCounts_IsSortedAndStable(t *testing.T) {
	t.Parallel()
	got := formatCounts(map[string]int{"b.col": 2, "a.col": 1})
	if got != "a.col: 1, b.col: 2" {
		t.Fatalf("formatCounts = %q", got)
	}
}
