package unifiedlog_test

import (
	"context"
	"testing"
	"time"

	"github.com/mgoodric/security-atlas/internal/audit/unifiedlog"
)

func TestIsCanonical_AllNineKindsAccepted(t *testing.T) {
	t.Parallel()
	for _, k := range unifiedlog.AllKinds {
		if !unifiedlog.IsCanonical(k) {
			t.Errorf("AllKinds member %q is not canonical", k)
		}
	}
}

func TestIsCanonical_RejectsUnknown(t *testing.T) {
	t.Parallel()
	cases := []unifiedlog.Kind{"", "unknown", "DECISION", "audit_period_audit_log"}
	for _, k := range cases {
		k := k
		t.Run(string(k), func(t *testing.T) {
			t.Parallel()
			if unifiedlog.IsCanonical(k) {
				t.Errorf("Kind %q is unexpectedly canonical", k)
			}
		})
	}
}

func TestAllKinds_TwentyTwoExactly(t *testing.T) {
	t.Parallel()
	// Slice 124 wired nine per-domain audit-log tables; issue #1786 added
	// framework_scope_workflow_log as the tenth, #1810
	// taxonomy_audit_log as the eleventh, #1797
	// fw_to_scf_overlay_edge_audit_log as the twelfth and #1782
	// control_import_audit_log as the thirteenth and #1954
	// risk_audit_log as the fourteenth, and #2136
	// framework_posture_target_audit_log as the fifteenth, and #2172
	// member_module_access_audit_log as the sixteenth, and #2450
	// vendor_audit_log as the seventeenth, and #3179
	// control_carry_forward_audit_log as the eighteenth, and #3215
	// control_anchor_choice_audit_log as the nineteenth, and #3219
	// framework_import_audit_log as the twentieth, and #3412
	// scim_audit_log and group_role_audit_log. A change
	// to this count must come with a slice (extension or retirement).
	if got, want := len(unifiedlog.AllKinds), 22; got != want {
		t.Errorf("AllKinds len = %d; want %d", got, want)
	}
}

func TestQuery_RejectsZeroFromOrTo(t *testing.T) {
	t.Parallel()
	now := time.Now().UTC()
	cases := []struct {
		name   string
		params unifiedlog.QueryParams
	}{
		{"zero-from", unifiedlog.QueryParams{To: now, Limit: 10}},
		{"zero-to", unifiedlog.QueryParams{From: now.Add(-time.Hour), Limit: 10}},
	}
	for _, tc := range cases {
		tc := tc
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			if _, _, err := unifiedlog.Query(context.Background(), nil, tc.params); err == nil {
				t.Fatal("expected error for missing from/to")
			}
		})
	}
}

func TestQuery_RejectsInvertedRange(t *testing.T) {
	t.Parallel()
	now := time.Now().UTC()
	_, _, err := unifiedlog.Query(context.Background(), nil, unifiedlog.QueryParams{
		From:  now,
		To:    now.Add(-time.Hour),
		Limit: 10,
	})
	if err == nil {
		t.Fatal("expected error for inverted from/to")
	}
}

func TestQuery_RejectsNonPositiveLimit(t *testing.T) {
	t.Parallel()
	now := time.Now().UTC()
	cases := []int{0, -1, -1000}
	for _, lim := range cases {
		lim := lim
		t.Run("", func(t *testing.T) {
			t.Parallel()
			_, _, err := unifiedlog.Query(context.Background(), nil, unifiedlog.QueryParams{
				From:  now.Add(-time.Hour),
				To:    now,
				Limit: lim,
			})
			if err == nil {
				t.Fatalf("expected error for limit=%d", lim)
			}
		})
	}
}

func TestQuery_RejectsNilQueries(t *testing.T) {
	t.Parallel()
	now := time.Now().UTC()
	_, _, err := unifiedlog.Query(context.Background(), nil, unifiedlog.QueryParams{
		From:  now.Add(-time.Hour),
		To:    now,
		Limit: 10,
	})
	if err == nil {
		t.Fatal("expected error for nil queries")
	}
}
