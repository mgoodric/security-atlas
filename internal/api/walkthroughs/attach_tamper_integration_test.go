//go:build integration

package walkthroughs_test

import (
	"context"
	"net/http"
	"testing"

	"github.com/google/uuid"

	walkthroughsapi "github.com/mgoodric/security-atlas/internal/api/walkthroughs"
	"github.com/mgoodric/security-atlas/internal/audit/walkthrough"
	"github.com/mgoodric/security-atlas/internal/dbtest"
)

// #3184: a tampered draft is refused (409) before the blob is stored, and
// the tamper_detected row is committed even though the attach is refused.
func TestAttach_TamperedWalkthroughStoresNoBlob(t *testing.T) {
	admin := dbtest.NewMigratePool(t)
	app := dbtest.NewAppPool(t)
	tenant := freshTenant(t, admin)
	ctrl := seedControl(t, admin, tenant)
	id := seedWalkthrough(t, app, tenant, ctrl)

	if _, err := admin.Exec(context.Background(),
		`UPDATE walkthroughs SET narrative = 'edited out of band' WHERE tenant_id = $1 AND id = $2`,
		tenant, id); err != nil {
		t.Fatalf("out-of-band edit: %v", err)
	}

	store := walkthrough.NewStore(walkthrough.Config{Pool: app})
	up := &recordingUploader{}
	rec := attach(t, walkthroughsapi.New(store, up), tenant, id, []byte("late evidence"))

	if rec.Code != http.StatusConflict {
		t.Fatalf("attach to tampered walkthrough = %d, want 409; body=%s", rec.Code, rec.Body.String())
	}
	if n := up.calls(); n != 0 {
		t.Fatalf("artifact store received %d uploads for a refused attach, want 0", n)
	}
	rows, err := store.ListAuditLog(dbtest.WithTenantCtx(t, tenant), uuid.MustParse(id))
	if err != nil {
		t.Fatalf("ListAuditLog: %v", err)
	}
	found := false
	for _, r := range rows {
		if r.Action == "tamper_detected" {
			found = true
		}
	}
	if !found {
		t.Fatalf("tamper_detected audit row missing")
	}
}
