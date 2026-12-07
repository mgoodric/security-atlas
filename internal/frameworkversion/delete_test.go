package frameworkversion

import (
	"context"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/mgoodric/security-atlas/internal/tenantpurge"
)

// failBeginner fails the test if DeleteFramework reaches the database: the
// slug guards must refuse before opening a transaction.
type failBeginner struct{ t *testing.T }

func (f failBeginner) BeginTx(context.Context, pgx.TxOptions) (pgx.Tx, error) {
	f.t.Helper()
	f.t.Fatal("DeleteFramework opened a transaction for a slug it should refuse first")
	return nil, nil
}

func TestDeleteFramework_RefusesBeforeTheDatabase(t *testing.T) {
	t.Parallel()
	for slug, want := range map[string]string{
		"":     "slug is required",
		"  ":   "slug is required",
		"scf":  "control spine",
		" scf": "control spine",
	} {
		_, err := DeleteFramework(context.Background(), failBeginner{t}, slug, DeleteOptions{Execute: true, ConfirmDigest: "1-0123456789ab"})
		if err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("DeleteFramework(%q): err = %v, want it to contain %q", slug, err, want)
		}
	}
}

func TestFormatCounts(t *testing.T) {
	t.Parallel()
	got := formatCounts([]tenantpurge.Count{
		{Table: "framework_scopes", Rows: 2},
		{Table: "audit_periods", Rows: 1, Retained: "guarded"},
	})
	if got != "framework_scopes: 2, audit_periods: 1 [guarded]" {
		t.Errorf("formatCounts = %q", got)
	}
	if formatCounts(nil) != "" {
		t.Error("formatCounts(nil) is not empty")
	}
}
