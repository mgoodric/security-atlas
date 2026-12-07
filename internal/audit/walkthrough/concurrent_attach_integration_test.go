//go:build integration

package walkthrough_test

import (
	"fmt"
	"strings"
	"sync"
	"testing"

	"github.com/google/uuid"

	"github.com/mgoodric/security-atlas/internal/audit/walkthrough"
	"github.com/mgoodric/security-atlas/internal/dbtest"
)

// #3184: AddAttachment verifies the stored hash. Without a row lock, a
// concurrent attach that commits between one caller's row read and its
// attachment read made the verifier see a stale hash and log a false
// tamper_detected. Parallel attaches to one draft must both succeed, log
// nothing, and leave a hash covering both attachments.
func TestAddAttachment_ConcurrentAttachesDoNotFalseTamper(t *testing.T) {
	admin := dbtest.NewMigratePool(t)
	app := dbtest.NewAppPool(t)
	tenant := freshTenant(t, admin)
	ctrlID := seedControl(t, admin, tenant)
	store := walkthrough.NewStore(walkthrough.Config{Pool: app})
	ctx := dbtest.WithTenantCtx(t, tenant)

	const rounds, workers = 25, 2
	for r := 0; r < rounds; r++ {
		w, err := store.Create(ctx, walkthrough.CreateInput{ControlID: ctrlID, Narrative: fmt.Sprintf("race-%d", r), CreatedBy: "tester"})
		if err != nil {
			t.Fatalf("Create: %v", err)
		}
		start := make(chan struct{})
		errs := make([]error, workers)
		var wg sync.WaitGroup
		for i := 0; i < workers; i++ {
			wg.Add(1)
			go func(i int) {
				defer wg.Done()
				<-start
				_, errs[i] = store.AddAttachment(ctx, walkthrough.AttachInput{
					WalkthroughID: w.ID, StorageKey: "k/" + uuid.NewString(), ContentType: "image/png",
					SizeBytes: 1, SHA256Hex: strings.Repeat(fmt.Sprintf("%x", i+1), 64),
					AnnotationsRaw: []byte(`{}`), UploadedBy: "tester",
				})
			}(i)
		}
		close(start)
		wg.Wait()
		for i, e := range errs {
			if e != nil {
				t.Fatalf("round %d worker %d: %v", r, i, e)
			}
		}
		got, err := store.Get(ctx, w.ID)
		if err != nil {
			t.Fatalf("Get: %v", err)
		}
		if got.TamperDetected || len(got.Attachments) != workers {
			t.Fatalf("round %d: tamper=%v attachments=%d, want clean with %d", r, got.TamperDetected, len(got.Attachments), workers)
		}
		rows, err := store.ListAuditLog(ctx, w.ID)
		if err != nil {
			t.Fatal(err)
		}
		for _, row := range rows {
			if row.Action == "tamper_detected" {
				t.Fatalf("round %d: false tamper_detected logged", r)
			}
		}
	}
}
