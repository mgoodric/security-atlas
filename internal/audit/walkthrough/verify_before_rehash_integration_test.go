//go:build integration

package walkthrough_test

import (
	"bytes"
	"context"
	"errors"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/mgoodric/security-atlas/internal/audit/walkthrough"
	"github.com/mgoodric/security-atlas/internal/dbtest"
)

// #3184: AddAttachment and Finalize verify the stored hash before writing a
// new one. A tampered row is refused with ErrTampered, a tamper_detected row
// is logged, and the stored hash is left untouched (not re-stamped).
func TestMutations_RefuseTamperedRow(t *testing.T) {
	for _, op := range []string{"attach", "finalize"} {
		t.Run(op, func(t *testing.T) {
			admin := dbtest.NewMigratePool(t)
			app := dbtest.NewAppPool(t)
			tenant := freshTenant(t, admin)
			ctrlID := seedControl(t, admin, tenant)
			store := walkthrough.NewStore(walkthrough.Config{Pool: app})
			ctx := dbtest.WithTenantCtx(t, tenant)

			w, err := store.Create(ctx, walkthrough.CreateInput{ControlID: ctrlID, Narrative: "orig", CreatedBy: "tester"})
			if err != nil {
				t.Fatalf("Create: %v", err)
			}
			if _, err := admin.Exec(context.Background(), `
				UPDATE walkthroughs SET narrative = 'edited' WHERE tenant_id = $1 AND id = $2
			`, tenant, w.ID); err != nil {
				t.Fatalf("out-of-band edit: %v", err)
			}
			var before []byte
			if err := admin.QueryRow(context.Background(), `SELECT canonical_hash FROM walkthroughs WHERE tenant_id = $1 AND id = $2`, tenant, w.ID).Scan(&before); err != nil {
				t.Fatal(err)
			}

			if op == "attach" {
				_, err = store.AddAttachment(ctx, walkthrough.AttachInput{
					WalkthroughID: w.ID, StorageKey: "k/" + uuid.NewString(), ContentType: "image/png",
					SizeBytes: 1, SHA256Hex: "eeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeee",
					AnnotationsRaw: []byte(`{}`), UploadedBy: "tester",
				})
			} else {
				_, err = store.Finalize(ctx, w.ID, "tester")
			}
			if !errors.Is(err, walkthrough.ErrTampered) {
				t.Fatalf("expected ErrTampered, got %v", err)
			}

			var after []byte
			var status string
			if err := admin.QueryRow(context.Background(), `SELECT canonical_hash, status FROM walkthroughs WHERE tenant_id = $1 AND id = $2`, tenant, w.ID).Scan(&after, &status); err != nil {
				t.Fatal(err)
			}
			if !bytes.Equal(before, after) {
				t.Fatalf("stored hash was rewritten on a tampered row")
			}
			if status != "draft" {
				t.Fatalf("status = %s, want draft", status)
			}
			var n int
			if err := admin.QueryRow(context.Background(), `SELECT count(*) FROM walkthrough_attachments WHERE tenant_id = $1 AND walkthrough_id = $2`, tenant, w.ID).Scan(&n); err != nil {
				t.Fatal(err)
			}
			if n != 0 {
				t.Fatalf("attachment persisted on a refused attach")
			}
			rows, err := store.ListAuditLog(ctx, w.ID)
			if err != nil {
				t.Fatal(err)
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
		})
	}
}

// #3184: untampered rows and #3180 legacy nanosecond-hash rows still attach
// and finalize.
func TestMutations_AcceptCleanAndLegacyRows(t *testing.T) {
	admin := dbtest.NewMigratePool(t)
	app := dbtest.NewAppPool(t)
	tenant := freshTenant(t, admin)
	ctrlID := seedControl(t, admin, tenant)
	nsClock := time.Date(2026, 5, 13, 12, 34, 56, 789012345, time.UTC)
	store := walkthrough.NewStore(walkthrough.Config{Pool: app, Clock: func() time.Time { return nsClock }})
	ctx := dbtest.WithTenantCtx(t, tenant)

	attach := func(id uuid.UUID, hexch string) error {
		_, err := store.AddAttachment(ctx, walkthrough.AttachInput{
			WalkthroughID: id, StorageKey: "k/" + uuid.NewString(), ContentType: "image/png",
			SizeBytes: 1, SHA256Hex: hexch, AnnotationsRaw: []byte(`{}`), UploadedBy: "tester",
		})
		return err
	}
	clean, err := store.Create(ctx, walkthrough.CreateInput{ControlID: ctrlID, Narrative: "clean", CreatedBy: "tester"})
	if err != nil {
		t.Fatal(err)
	}
	if err := attach(clean.ID, "1111111111111111111111111111111111111111111111111111111111111111"); err != nil {
		t.Fatalf("attach clean: %v", err)
	}
	if _, err := store.Finalize(ctx, clean.ID, "tester"); err != nil {
		t.Fatalf("finalize clean: %v", err)
	}
	for _, op := range []string{"attach", "finalize"} {
		legacy, err := store.Create(ctx, walkthrough.CreateInput{ControlID: ctrlID, Narrative: "legacy-" + op, CreatedBy: "tester"})
		if err != nil {
			t.Fatal(err)
		}
		if _, err := admin.Exec(context.Background(), `
			UPDATE walkthroughs SET canonical_hash = $3 WHERE tenant_id = $1 AND id = $2
		`, tenant, legacy.ID, legacyHash(ctrlID, "legacy-"+op, "tester", nsClock)); err != nil {
			t.Fatal(err)
		}
		if op == "attach" {
			err = attach(legacy.ID, "2222222222222222222222222222222222222222222222222222222222222222")
		} else {
			_, err = store.Finalize(ctx, legacy.ID, "tester")
		}
		if err != nil {
			t.Fatalf("legacy %s: %v", op, err)
		}
	}
}
