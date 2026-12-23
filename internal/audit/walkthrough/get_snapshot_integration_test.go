//go:build integration

package walkthrough_test

import (
	"fmt"
	"sync"
	"testing"

	"github.com/google/uuid"

	"github.com/mgoodric/security-atlas/internal/audit/walkthrough"
	"github.com/mgoodric/security-atlas/internal/dbtest"
)

// #3191: Get reads the row and its attachments. At READ COMMITTED an
// attach committing between the two reads made Get recompute against a
// stale stored hash and log a false tamper_detected. Get runs in a loop
// against a stream of attaches; none may flag or log tamper_detected.
// (A real out-of-band tamper is still detected: TestGet_DetectsAttachmentTampering.)
func TestGet_ConcurrentAttachesDoNotFalseTamper(t *testing.T) {
	admin := dbtest.NewMigratePool(t)
	app := dbtest.NewAppPool(t)
	tenant := freshTenant(t, admin)
	ctrlID := seedControl(t, admin, tenant)
	store := walkthrough.NewStore(walkthrough.Config{Pool: app})
	ctx := dbtest.WithTenantCtx(t, tenant)

	w, err := store.Create(ctx, walkthrough.CreateInput{ControlID: ctrlID, Narrative: "get-race", CreatedBy: "tester"})
	if err != nil {
		t.Fatalf("Create: %v", err)
	}
	const attaches = 40
	done := make(chan struct{})
	var wg sync.WaitGroup
	wg.Add(1)
	go func() {
		defer wg.Done()
		defer close(done)
		for i := 0; i < attaches; i++ {
			if _, err := store.AddAttachment(ctx, walkthrough.AttachInput{
				WalkthroughID: w.ID, StorageKey: "k/" + uuid.NewString(), ContentType: "image/png",
				SizeBytes: 1, SHA256Hex: fmt.Sprintf("%064x", i+1),
				AnnotationsRaw: []byte(`{}`), UploadedBy: "tester",
			}); err != nil {
				t.Errorf("attach %d: %v", i, err)
				return
			}
		}
	}()
	for g := 0; g < 3; g++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for {
				got, err := store.Get(ctx, w.ID)
				if err != nil {
					t.Errorf("Get: %v", err)
					return
				}
				if got.TamperDetected {
					t.Errorf("Get flagged tamper during concurrent attach (%d attachments)", len(got.Attachments))
					return
				}
				select {
				case <-done:
					return
				default:
				}
			}
		}()
	}
	wg.Wait()
	rows, err := store.ListAuditLog(ctx, w.ID)
	if err != nil {
		t.Fatal(err)
	}
	for _, row := range rows {
		if row.Action == "tamper_detected" {
			t.Fatal("false tamper_detected logged")
		}
	}
}
