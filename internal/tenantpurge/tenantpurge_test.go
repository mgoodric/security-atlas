package tenantpurge

import (
	"errors"
	"fmt"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5/pgconn"
)

// 55P03 (lock_timeout) and 40P01 (deadlock victim) both become ErrBusy, at
// any depth of wrapping; every other error, and nil, passes through.
func TestMapBusy(t *testing.T) {
	t.Parallel()
	for _, code := range []string{"55P03", "40P01"} {
		raw := &pgconn.PgError{Code: code, Message: "boom"}
		got := MapBusy(fmt.Errorf("delete framework: walk x: %w", raw))
		if !errors.Is(got, ErrBusy) {
			t.Errorf("%s: err = %v, want it to wrap ErrBusy", code, got)
		}
		var pgErr *pgconn.PgError
		if !errors.As(got, &pgErr) || pgErr.Code != code {
			t.Errorf("%s: the original error was lost: %v", code, got)
		}
		if !strings.Contains(got.Error(), "retry") || !strings.Contains(got.Error(), code) {
			t.Errorf("%s: message %q does not say retry and the SQLSTATE", code, got)
		}
	}
	other := fmt.Errorf("wrapped: %w", &pgconn.PgError{Code: "23503"})
	if got := MapBusy(other); got != other || errors.Is(got, ErrBusy) {
		t.Errorf("a foreign-key error was changed: %v", got)
	}
	if MapBusy(nil) != nil {
		t.Error("MapBusy(nil) != nil")
	}
}

// The digest changes when rows move between tables with the total unchanged,
// and not when the same entries come in another order.
func TestDigest(t *testing.T) {
	t.Parallel()
	a := []DigestEntry{{Key: "scopes", Rows: 3}, {Key: "ratings", Rows: 1}}
	b := []DigestEntry{{Key: "scopes", Rows: 2}, {Key: "ratings", Rows: 2}}
	if Digest(4, a) == Digest(4, b) {
		t.Error("two plans with one total and different per-table counts share a digest")
	}
	if Digest(4, a) != Digest(4, []DigestEntry{a[1], a[0]}) {
		t.Error("the digest depends on entry order")
	}
	if got := Digest(4, a); !strings.HasPrefix(got, "4-") || len(got) != len("4-")+12 {
		t.Errorf("digest = %q, want <total>-<12 hex>", got)
	}
	// The value docs-site/docs/migration/oauth.md shows, computed there with
	// `printf 'risks\0003\n' | shasum -a 256`.
	if got := CountsDigest(3, []Count{{Table: "risks", Rows: 3}}); got != "3-54b0e392d752" {
		t.Errorf("CountsDigest = %q, want 3-54b0e392d752 (the documented example)", got)
	}
}

// A tenant row whose reference is cleared needs consent, and in a table that
// is never written to it blocks, like a deleted one (#3172 item 2).
func TestClosurePlan_NulledTenantRows(t *testing.T) {
	t.Parallel()
	plan := ClosurePlan{Nulled: []NulledColumn{
		{Table: "framework_scopes.superseded_by", Rows: 2, TenantRows: 2},
		{Table: "frameworks.latest_version_id", Rows: 1},
		{Table: "audit_periods.framework_version_id", Rows: 1, TenantRows: 1, Retained: RetainedDeleteTrigger},
	}}
	td := plan.TenantData()
	if len(td) != 1 || td[0].Table != "framework_scopes.superseded_by (set to NULL)" || td[0].Rows != 2 {
		t.Errorf("TenantData = %+v, want only the tenant scopes", td)
	}
	b := plan.Blockers()
	if len(b) != 1 || !strings.HasPrefix(b[0].Table, "audit_periods.framework_version_id") || b[0].Retained == "" {
		t.Errorf("Blockers = %+v, want only the retained table", b)
	}
	if plan.Total() != 0 {
		t.Errorf("Total = %d: a nulled row is not a deleted one", plan.Total())
	}
	other := ClosurePlan{Nulled: []NulledColumn{{Table: "framework_scopes.superseded_by", Rows: 1, TenantRows: 1}}}
	if plan.Digest() == other.Digest() {
		t.Error("plans with different nulled counts share a digest")
	}
}

func TestCompareLedgerTotals(t *testing.T) {
	t.Parallel()
	before := map[string]int64{"evidence_records": 40, "change_audit_log": 3}
	if err := CompareLedgerTotals(before, map[string]int64{"evidence_records": 40, "change_audit_log": 3}); err != nil {
		t.Errorf("unchanged ledgers: err = %v", err)
	}
	err := CompareLedgerTotals(before, map[string]int64{"evidence_records": 39, "change_audit_log": 3})
	if err == nil || !strings.Contains(err.Error(), "changed ledger table evidence_records (40 rows across all tenants, now 39)") {
		t.Errorf("changed ledger: err = %v", err)
	}
	if err := CompareLedgerTotals(before, map[string]int64{"evidence_records": 40}); err == nil {
		t.Error("ledger missing after purge: err = nil, want a change reported")
	}
}

func TestTableRefString(t *testing.T) {
	t.Parallel()
	if got := (TableRef{Schema: "public", Name: "controls"}).String(); got != "controls" {
		t.Errorf("public table = %q", got)
	}
	if got := (TableRef{Schema: "ext", Name: "controls"}).String(); got != "ext.controls" {
		t.Errorf("other schema = %q", got)
	}
	if got := (TableRef{Schema: "public", Name: "controls"}).Ident(); got != `"public"."controls"` {
		t.Errorf("ident = %q", got)
	}
}

func TestRetainedReason(t *testing.T) {
	t.Parallel()
	for kind, want := range map[string]string{
		"":               "",
		"ledger":         RetainedLedger,
		"delete_trigger": RetainedDeleteTrigger,
		"unrecognised":   RetainedLedger, // fails closed
	} {
		if got := RetainedReason(kind); got != want {
			t.Errorf("RetainedReason(%q) = %q, want %q", kind, got, want)
		}
	}
}

func TestPurgeableRowsAndNonNil(t *testing.T) {
	t.Parallel()
	counts := []Count{{Table: "a", Rows: 2}, {Table: "b", Rows: 5, Retained: RetainedLedger}, {Table: "c", Rows: 1}}
	if got := PurgeableRows(counts); got != 3 {
		t.Errorf("PurgeableRows = %d, want 3", got)
	}
	if NonNil(nil) == nil {
		t.Error("NonNil(nil) = nil")
	}
}

func TestCompareLedgerNotShrunk(t *testing.T) {
	t.Parallel()
	before := map[string]int64{"audit_log": 10, "evidence_records": 4}
	if err := CompareLedgerNotShrunk(before, map[string]int64{"audit_log": 11, "evidence_records": 4}); err != nil {
		t.Errorf("a ledger that grew is not a failure: %v", err)
	}
	err := CompareLedgerNotShrunk(before, map[string]int64{"audit_log": 10, "evidence_records": 3})
	if err == nil || !strings.Contains(err.Error(), "shrank ledger table evidence_records (4 tenant rows before, 3 now)") {
		t.Errorf("a ledger that lost a row: err = %v", err)
	}
	if err := CompareLedgerNotShrunk(before, map[string]int64{"audit_log": 10}); err == nil {
		t.Error("a ledger missing after the delete: err = nil")
	}
}
