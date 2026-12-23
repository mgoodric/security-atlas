//go:build integration

// Issue #3254: a superseding upload reports the owner, risk and exception
// links it leaves on the old control, the same ones carry-forward moves.

package control_test

import (
	"testing"

	"github.com/mgoodric/security-atlas/internal/control"
	"github.com/mgoodric/security-atlas/internal/dbtest"
)

func TestUploadReportsLinksLeftBehind(t *testing.T) {
	admin := dbtest.NewMigratePool(t)
	app := dbtest.NewAppPool(t)
	seeded, code := seedSCFAnchor(t, admin, "IAC-3254", "IAC")
	code += "@" + releaseOfAnchor(t, admin, seeded)
	tenant := dbtest.SeedTenant(t, admin,
		"incident_controls", "incidents",
		"decision_controls", "decisions", "action_plan_controls", "action_plans",
		"change_controls", "changes", "personnel_security_checklists",
		"control_manifest_revisions", "risk_control_links", "risks", "exceptions",
		"control_owner_assignments", "evidence_records", "controls",
	)
	store := control.NewStore(app)
	ctx := dbtest.WithTenantCtx(t, tenant)

	upload := func(title string) control.UploadResult {
		t.Helper()
		b, err := control.FinalizeBundleForHTTP(manifestWith("left-behind", code, title, "Left behind."))
		if err != nil {
			t.Fatalf("parse: %v", err)
		}
		res, err := store.Upload(ctx, b, "key_admin")
		if err != nil {
			t.Fatalf("upload: %v", err)
		}
		return res
	}

	v1 := upload("Access review v1")
	if v1.LeftOnSuperseded != (control.SupersededLinks{}) {
		t.Fatalf("initial upload left %+v", v1.LeftOnSuperseded)
	}
	cfSeedAll(t, admin, tenant, v1.ControlID)

	v2 := upload("Access review v2")
	got := v2.LeftOnSuperseded
	if got.Owners == 0 || got.Risks == 0 || got.Exceptions == 0 {
		t.Fatalf("left behind = %+v, want every kind counted", got)
	}
	dry, err := store.CarryForward(ctx, v2.SupersededID, "key_admin", [16]byte{}, true)
	if err != nil {
		t.Fatalf("dry run: %v", err)
	}
	moved := map[string]int64{}
	for _, tb := range dry.Tables {
		moved[tb.Table] = tb.Moved
	}
	want := control.SupersededLinks{
		Owners:     moved["control_owner_assignments"],
		Risks:      moved["risk_control_links"],
		Exceptions: moved["exceptions"],
	}
	if got != want {
		t.Fatalf("left behind = %+v, carry-forward would move %+v", got, want)
	}
}
