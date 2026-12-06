package tenantpurge

import (
	"strings"
	"testing"
)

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
