//go:build integration

// Integration tests for slice 027: walkthrough recording primitive. Real
// Postgres only -- RLS cannot be tested against a fake DB, and the
// canonical-hash + tamper-detection contracts (AC-3 + AC-6) only have
// meaning against a real ledger.
//
// Run with: go test -tags=integration -race ./internal/audit/walkthrough/...
//
// Required env:
//
//	DATABASE_URL      - migration role DSN (BYPASSRLS); used by the harness
//	                    to seed controls + periods outside the tenant GUC.
//	DATABASE_URL_APP  - application role DSN (NOSUPERUSER NOBYPASSRLS); the
//	                    walkthrough.Store runs against this so RLS is enforced.

package walkthrough_test

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/mgoodric/security-atlas/internal/audit/period"
	"github.com/mgoodric/security-atlas/internal/audit/walkthrough"
	"github.com/mgoodric/security-atlas/internal/dbtest"
)

// Slice 435 / 742: the pool/DSN/tenant-seed/tenant-context boilerplate this
// file used to re-derive (appDSN / adminDSN / openPool / freshTenant / inline
// tenancy.WithTenant) now lives in the shared internal/dbtest harness.
// dbtest.NewAppPool opens the RLS-enforcing atlas_app pool (the default — the
// walkthrough.Store and every RLS-bound assertion run through it);
// dbtest.NewMigratePool opens the privileged BYPASSRLS pool used ONLY for
// cross-tenant fixture seeding, the append-only walkthrough_audit_log cleanup,
// and the out-of-band tamper mutations the app role cannot perform.
// dbtest.WithTenantCtx tags the tenant GUC context. seedFrameworkVersion /
// seedControl remain suite-local (FK-parent fixtures dbtest does not provide);
// they route through the migrate pool exactly as before.

// freshTenant returns a fresh tenant id and registers cleanup of the slice-027
// tables (children before parents) via the privileged migrate pool — the
// append-only walkthrough_audit_log / audit_period_audit_log / evidence_records
// rows are not DELETE-able by the app role.
func freshTenant(t *testing.T, admin *pgxpool.Pool) string {
	t.Helper()
	return dbtest.SeedTenant(t, admin,
		"walkthrough_audit_log",
		"walkthrough_attachments",
		"walkthroughs",
		"audit_period_audit_log",
		"audit_periods",
		"evidence_records",
		"controls",
	)
}

func seedFrameworkVersion(t *testing.T, admin *pgxpool.Pool) uuid.UUID {
	t.Helper()
	fwID := uuid.New()
	versionID := uuid.New()
	slug := fmt.Sprintf("slice027-%s", uuid.NewString()[:8])
	if _, err := admin.Exec(context.Background(), `
		INSERT INTO frameworks (id, tenant_id, name, slug, issuer)
		VALUES ($1, NULL, 'Slice 027 test framework', $2, 'test')
	`, fwID, slug); err != nil {
		t.Fatalf("seed framework: %v", err)
	}
	if _, err := admin.Exec(context.Background(), `
		INSERT INTO framework_versions (id, tenant_id, framework_id, version)
		VALUES ($1, NULL, $2, '1.0')
	`, versionID, fwID); err != nil {
		t.Fatalf("seed framework_version: %v", err)
	}
	return versionID
}

func seedControl(t *testing.T, admin *pgxpool.Pool, tenant string) uuid.UUID {
	t.Helper()
	ctrlID := uuid.New()
	if _, err := admin.Exec(context.Background(), `
		INSERT INTO controls (id, tenant_id, title, control_family, implementation_type, bundle_id)
		VALUES ($1, $2, 'slice 027 test control', 'AAA', 'automated', 'test-bundle-027')
	`, ctrlID, tenant); err != nil {
		t.Fatalf("seed control: %v", err)
	}
	return ctrlID
}

// ----- tests -----

// AC-1: POST /v1/walkthroughs creates with control_id + narrative; the
// initial canonical_hash is stamped.
func TestCreate_StampsInitialHash(t *testing.T) {
	admin := dbtest.NewMigratePool(t)
	app := dbtest.NewAppPool(t)
	tenant := freshTenant(t, admin)
	ctrlID := seedControl(t, admin, tenant)

	store := walkthrough.NewStore(walkthrough.Config{Pool: app})
	ctx := dbtest.WithTenantCtx(t, tenant)

	w, err := store.Create(ctx, walkthrough.CreateInput{
		ControlID:  ctrlID,
		Narrative:  "The team rotates the API key every 90 days. We verify rotation via the IAM access keys API.",
		Transcript: "auditor: walk me through. engineer: cron triggers rotation on day 89.",
		CreatedBy:  "key_test_027_ac1",
	})
	if err != nil {
		t.Fatalf("Create: %v", err)
	}
	if w.Status != walkthrough.StatusDraft {
		t.Fatalf("AC-1: expected status=draft, got %q", w.Status)
	}
	if len(w.CanonicalHash) != 32 {
		t.Fatalf("AC-1: expected 32-byte sha256, got %d bytes", len(w.CanonicalHash))
	}
	if w.CreatedBy != "key_test_027_ac1" {
		t.Fatalf("AC-1: expected created_by=key_test_027_ac1, got %q", w.CreatedBy)
	}
}

// AC-3 + AC-6 (write side): adding an attachment recomputes the
// canonical_hash to commit to the new attachment set. The post-add hash
// must NOT equal the pre-add hash.
func TestAddAttachment_RecomputesHash(t *testing.T) {
	admin := dbtest.NewMigratePool(t)
	app := dbtest.NewAppPool(t)
	tenant := freshTenant(t, admin)
	ctrlID := seedControl(t, admin, tenant)

	store := walkthrough.NewStore(walkthrough.Config{Pool: app})
	ctx := dbtest.WithTenantCtx(t, tenant)

	w, err := store.Create(ctx, walkthrough.CreateInput{
		ControlID: ctrlID,
		Narrative: "AC-3 narrative",
		CreatedBy: "key_test_027_ac3",
	})
	if err != nil {
		t.Fatalf("Create: %v", err)
	}
	preHash := append([]byte(nil), w.CanonicalHash...)

	after, err := store.AddAttachment(ctx, walkthrough.AttachInput{
		WalkthroughID:  w.ID,
		StorageKey:     "tenant-" + tenant + "/" + uuid.NewString(),
		ContentType:    "image/png",
		SizeBytes:      1024,
		SHA256Hex:      "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa",
		AnnotationsRaw: []byte(`{"regions":[{"x":10,"y":10,"w":100,"h":50,"label":"key rotation cron"}]}`),
		UploadedBy:     "key_test_027_ac3",
	})
	if err != nil {
		t.Fatalf("AddAttachment: %v", err)
	}
	if hex.EncodeToString(after.CanonicalHash) == hex.EncodeToString(preHash) {
		t.Fatalf("AC-3: hash did not change after attachment add (pre=%x post=%x)",
			preHash, after.CanonicalHash)
	}
}

// AC-4: GET /v1/walkthroughs/:id returns the walkthrough with the
// attachment list and a tamper-detected flag = false on the happy path.
func TestGet_ReturnsAttachmentsAndCleanTamperFlag(t *testing.T) {
	admin := dbtest.NewMigratePool(t)
	app := dbtest.NewAppPool(t)
	tenant := freshTenant(t, admin)
	ctrlID := seedControl(t, admin, tenant)

	store := walkthrough.NewStore(walkthrough.Config{Pool: app})
	ctx := dbtest.WithTenantCtx(t, tenant)

	w, err := store.Create(ctx, walkthrough.CreateInput{
		ControlID: ctrlID,
		Narrative: "AC-4 narrative",
		CreatedBy: "key_test_027_ac4",
	})
	if err != nil {
		t.Fatalf("Create: %v", err)
	}
	if _, err := store.AddAttachment(ctx, walkthrough.AttachInput{
		WalkthroughID:  w.ID,
		StorageKey:     "tenant-" + tenant + "/" + uuid.NewString(),
		ContentType:    "image/png",
		SizeBytes:      256,
		SHA256Hex:      "bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb",
		AnnotationsRaw: []byte(`{}`),
		UploadedBy:     "key_test_027_ac4",
	}); err != nil {
		t.Fatalf("AddAttachment: %v", err)
	}

	got, err := store.Get(ctx, w.ID)
	if err != nil {
		t.Fatalf("Get: %v", err)
	}
	if got.TamperDetected {
		t.Fatalf("AC-4: tamper_detected should be false on a freshly-attached walkthrough, got true")
	}
	if len(got.Attachments) != 1 {
		t.Fatalf("AC-4: expected 1 attachment, got %d", len(got.Attachments))
	}
	if got.Attachments[0].SHA256Hex != "bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb" {
		t.Fatalf("AC-4: attachment sha256 mismatch, got %q", got.Attachments[0].SHA256Hex)
	}
}

// AC-6: tamper detection at retrieval. Out-of-band mutation of an
// attachment's sha256_hash (simulating someone replacing the bytes
// behind the platform's back) must surface tamper_detected=true on the
// next Get. The mutation must NOT silently flip the stored
// canonical_hash, so the GET-time re-hash deviates.
func TestGet_DetectsAttachmentTampering(t *testing.T) {
	admin := dbtest.NewMigratePool(t)
	app := dbtest.NewAppPool(t)
	tenant := freshTenant(t, admin)
	ctrlID := seedControl(t, admin, tenant)

	store := walkthrough.NewStore(walkthrough.Config{Pool: app})
	ctx := dbtest.WithTenantCtx(t, tenant)

	w, err := store.Create(ctx, walkthrough.CreateInput{
		ControlID: ctrlID,
		Narrative: "AC-6 narrative",
		CreatedBy: "key_test_027_ac6",
	})
	if err != nil {
		t.Fatalf("Create: %v", err)
	}
	if _, err := store.AddAttachment(ctx, walkthrough.AttachInput{
		WalkthroughID:  w.ID,
		StorageKey:     "tenant-" + tenant + "/" + uuid.NewString(),
		ContentType:    "image/png",
		SizeBytes:      512,
		SHA256Hex:      "cccccccccccccccccccccccccccccccccccccccccccccccccccccccccccccccc",
		AnnotationsRaw: []byte(`{}`),
		UploadedBy:     "key_test_027_ac6",
	}); err != nil {
		t.Fatalf("AddAttachment: %v", err)
	}

	// Out-of-band mutation: rewrite the attachment sha256_hash directly
	// in the DB, bypassing the application's hash-recompute. This
	// simulates a privileged operator (or a successful exploit) mutating
	// stored bytes behind the platform's back. The walkthrough's
	// canonical_hash stays at the as-attached value; the GET-time
	// re-compute MUST diverge.
	if _, err := admin.Exec(context.Background(), `
		UPDATE walkthrough_attachments
		SET sha256_hash = 'dddddddddddddddddddddddddddddddddddddddddddddddddddddddddddddddd'
		WHERE tenant_id = $1 AND walkthrough_id = $2
	`, tenant, w.ID); err != nil {
		t.Fatalf("out-of-band tamper: %v", err)
	}

	got, err := store.Get(ctx, w.ID)
	if err != nil {
		t.Fatalf("Get post-tamper: %v", err)
	}
	if !got.TamperDetected {
		t.Fatalf("AC-6: expected tamper_detected=true after out-of-band attachment mutation, got false")
	}
}

// P0-3 / AC-6 (period freeze): once the walkthrough's audit_period_id
// points at a frozen period, AddAttachment + Finalize both return
// ErrPeriodFrozen.
func TestMutationAfterPeriodFreeze_Rejected(t *testing.T) {
	admin := dbtest.NewMigratePool(t)
	app := dbtest.NewAppPool(t)
	tenant := freshTenant(t, admin)
	fwID := seedFrameworkVersion(t, admin)
	ctrlID := seedControl(t, admin, tenant)

	periodStore := period.NewStore(app)
	wtStore := walkthrough.NewStore(walkthrough.Config{Pool: app})
	ctx := dbtest.WithTenantCtx(t, tenant)

	p, err := periodStore.Create(ctx, period.CreateInput{
		Name:               "Slice 027 freeze test",
		FrameworkVersionID: fwID,
		PeriodStart:        time.Date(2026, 4, 1, 0, 0, 0, 0, time.UTC),
		PeriodEnd:          time.Date(2026, 6, 30, 0, 0, 0, 0, time.UTC),
		CreatedBy:          "key_test_027_p0",
	})
	if err != nil {
		t.Fatalf("period.Create: %v", err)
	}

	w, err := wtStore.Create(ctx, walkthrough.CreateInput{
		ControlID:     ctrlID,
		AuditPeriodID: &p.ID,
		Narrative:     "freeze-gated walkthrough",
		CreatedBy:     "key_test_027_p0",
	})
	if err != nil {
		t.Fatalf("walkthrough.Create: %v", err)
	}

	if _, err := periodStore.Freeze(ctx, p.ID, "key_test_027_p0", time.Now().UTC()); err != nil {
		t.Fatalf("period.Freeze: %v", err)
	}

	// Attempt to add an attachment after the period is frozen.
	_, err = wtStore.AddAttachment(ctx, walkthrough.AttachInput{
		WalkthroughID:  w.ID,
		StorageKey:     "tenant-" + tenant + "/" + uuid.NewString(),
		ContentType:    "image/png",
		SizeBytes:      128,
		SHA256Hex:      "eeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeee",
		AnnotationsRaw: []byte(`{}`),
		UploadedBy:     "key_test_027_p0",
	})
	if !errors.Is(err, walkthrough.ErrPeriodFrozen) {
		t.Fatalf("P0-3: expected ErrPeriodFrozen on add after freeze, got %v", err)
	}

	// Attempt to finalize after the period is frozen.
	_, err = wtStore.Finalize(ctx, w.ID, "key_test_027_p0")
	if !errors.Is(err, walkthrough.ErrPeriodFrozen) {
		t.Fatalf("P0-3: expected ErrPeriodFrozen on finalize after freeze, got %v", err)
	}
}

// Tamper rejection writes a tamper_detected row to the audit log.
func TestTamperDetection_WritesAuditLog(t *testing.T) {
	admin := dbtest.NewMigratePool(t)
	app := dbtest.NewAppPool(t)
	tenant := freshTenant(t, admin)
	ctrlID := seedControl(t, admin, tenant)

	store := walkthrough.NewStore(walkthrough.Config{Pool: app})
	ctx := dbtest.WithTenantCtx(t, tenant)

	w, err := store.Create(ctx, walkthrough.CreateInput{
		ControlID: ctrlID,
		Narrative: "audit-log narrative",
		CreatedBy: "key_test_027_log",
	})
	if err != nil {
		t.Fatalf("Create: %v", err)
	}
	if _, err := store.AddAttachment(ctx, walkthrough.AttachInput{
		WalkthroughID:  w.ID,
		StorageKey:     "tenant-" + tenant + "/" + uuid.NewString(),
		ContentType:    "image/png",
		SizeBytes:      256,
		SHA256Hex:      "1111111111111111111111111111111111111111111111111111111111111111",
		AnnotationsRaw: []byte(`{}`),
		UploadedBy:     "key_test_027_log",
	}); err != nil {
		t.Fatalf("AddAttachment: %v", err)
	}
	// Tamper.
	if _, err := admin.Exec(context.Background(), `
		UPDATE walkthrough_attachments
		SET sha256_hash = '2222222222222222222222222222222222222222222222222222222222222222'
		WHERE tenant_id = $1 AND walkthrough_id = $2
	`, tenant, w.ID); err != nil {
		t.Fatalf("out-of-band tamper: %v", err)
	}
	// Trigger detection.
	if _, err := store.Get(ctx, w.ID); err != nil {
		t.Fatalf("Get: %v", err)
	}
	// Check the audit log.
	rows, err := store.ListAuditLog(ctx, w.ID)
	if err != nil {
		t.Fatalf("ListAuditLog: %v", err)
	}
	var sawTamper, sawCreated, sawAttach bool
	for _, r := range rows {
		switch r.Action {
		case "tamper_detected":
			sawTamper = true
		case "walkthrough_created":
			sawCreated = true
		case "attachment_added":
			sawAttach = true
		}
	}
	if !sawCreated {
		t.Errorf("expected walkthrough_created audit log row, missing")
	}
	if !sawAttach {
		t.Errorf("expected attachment_added audit log row, missing")
	}
	if !sawTamper {
		t.Errorf("expected tamper_detected audit log row, missing")
	}
}

// AC-5 (JSON side): finalize then export to JSON. The export shape must
// carry the audit-binding hash + every attachment.
func TestFinalizeAndExportJSON(t *testing.T) {
	admin := dbtest.NewMigratePool(t)
	app := dbtest.NewAppPool(t)
	tenant := freshTenant(t, admin)
	ctrlID := seedControl(t, admin, tenant)

	store := walkthrough.NewStore(walkthrough.Config{Pool: app})
	ctx := dbtest.WithTenantCtx(t, tenant)

	w, err := store.Create(ctx, walkthrough.CreateInput{
		ControlID: ctrlID,
		Narrative: "AC-5 narrative",
		CreatedBy: "key_test_027_ac5",
	})
	if err != nil {
		t.Fatalf("Create: %v", err)
	}
	if _, err := store.AddAttachment(ctx, walkthrough.AttachInput{
		WalkthroughID:  w.ID,
		StorageKey:     "tenant-" + tenant + "/" + uuid.NewString(),
		ContentType:    "image/png",
		SizeBytes:      777,
		SHA256Hex:      "3333333333333333333333333333333333333333333333333333333333333333",
		AnnotationsRaw: []byte(`{}`),
		UploadedBy:     "key_test_027_ac5",
	}); err != nil {
		t.Fatalf("AddAttachment: %v", err)
	}
	finalized, err := store.Finalize(ctx, w.ID, "key_test_027_ac5")
	if err != nil {
		t.Fatalf("Finalize: %v", err)
	}
	if finalized.Status != walkthrough.StatusFinalized {
		t.Fatalf("AC-5: expected status=finalized, got %q", finalized.Status)
	}

	// Finalize-after-finalize rejects.
	if _, err := store.Finalize(ctx, w.ID, "key_test_027_ac5"); !errors.Is(err, walkthrough.ErrFinalized) {
		t.Fatalf("expected ErrFinalized on double-finalize, got %v", err)
	}

	// Add-after-finalize rejects.
	if _, err := store.AddAttachment(ctx, walkthrough.AttachInput{
		WalkthroughID:  w.ID,
		StorageKey:     "tenant-" + tenant + "/" + uuid.NewString(),
		ContentType:    "image/png",
		SizeBytes:      1,
		SHA256Hex:      "4444444444444444444444444444444444444444444444444444444444444444",
		AnnotationsRaw: []byte(`{}`),
		UploadedBy:     "key_test_027_ac5",
	}); !errors.Is(err, walkthrough.ErrFinalized) {
		t.Fatalf("expected ErrFinalized on attach after finalize, got %v", err)
	}

	ex := walkthrough.ToExportJSON(finalized)
	if ex.Status != string(walkthrough.StatusFinalized) {
		t.Fatalf("AC-5 export: status mismatch %q", ex.Status)
	}
	if len(ex.Attachments) != 1 {
		t.Fatalf("AC-5 export: expected 1 attachment, got %d", len(ex.Attachments))
	}
	if ex.Attachments[0].SHA256 != "3333333333333333333333333333333333333333333333333333333333333333" {
		t.Fatalf("AC-5 export: attachment sha256 mismatch")
	}
	if ex.CanonicalHash == "" {
		t.Fatalf("AC-5 export: canonical_hash must be non-empty")
	}
}

// RLS: a tenant cannot read another tenant's walkthroughs. Two distinct
// tenant GUC contexts must yield two non-overlapping List results.
func TestRLS_TenantBoundaryEnforced(t *testing.T) {
	admin := dbtest.NewMigratePool(t)
	app := dbtest.NewAppPool(t)
	tenantA := freshTenant(t, admin)
	tenantB := freshTenant(t, admin)
	ctrlA := seedControl(t, admin, tenantA)
	ctrlB := seedControl(t, admin, tenantB)

	store := walkthrough.NewStore(walkthrough.Config{Pool: app})

	wA, err := store.Create(dbtest.WithTenantCtx(t, tenantA), walkthrough.CreateInput{
		ControlID: ctrlA,
		Narrative: "tenant A walkthrough",
		CreatedBy: "key_test_027_rls_a",
	})
	if err != nil {
		t.Fatalf("Create A: %v", err)
	}
	wB, err := store.Create(dbtest.WithTenantCtx(t, tenantB), walkthrough.CreateInput{
		ControlID: ctrlB,
		Narrative: "tenant B walkthrough",
		CreatedBy: "key_test_027_rls_b",
	})
	if err != nil {
		t.Fatalf("Create B: %v", err)
	}

	// Tenant A's List must NOT include the tenant-B walkthrough.
	listA, err := store.List(dbtest.WithTenantCtx(t, tenantA))
	if err != nil {
		t.Fatalf("List A: %v", err)
	}
	for _, w := range listA {
		if w.ID == wB.ID {
			t.Fatalf("RLS: tenant A list returned tenant B walkthrough %s", wB.ID)
		}
	}
	// Tenant A cannot Get the tenant-B walkthrough -- the RLS-shielded
	// lookup returns ErrNotFound, NOT a 403, to avoid existence
	// disclosure.
	if _, err := store.Get(dbtest.WithTenantCtx(t, tenantA), wB.ID); !errors.Is(err, walkthrough.ErrNotFound) {
		t.Fatalf("RLS: tenant A get on tenant B walkthrough: expected ErrNotFound, got %v", err)
	}

	// And the symmetric check.
	if _, err := store.Get(dbtest.WithTenantCtx(t, tenantB), wA.ID); !errors.Is(err, walkthrough.ErrNotFound) {
		t.Fatalf("RLS: tenant B get on tenant A walkthrough: expected ErrNotFound, got %v", err)
	}
}

// legacyHash replicates the canonical hash a pre-#3178 Create stamped: over
// the nanosecond created_at, no attachments (computeHash is unexported).
func legacyHash(controlID uuid.UUID, narrative, createdBy string, createdAt time.Time) []byte {
	buf, _ := json.Marshal(struct {
		ControlID        string   `json:"control_id"`
		Narrative        string   `json:"narrative"`
		Transcript       string   `json:"transcript"`
		CreatedBy        string   `json:"created_by"`
		CreatedAt        string   `json:"created_at"`
		AttachmentHashes []string `json:"attachment_hashes"`
	}{controlID.String(), narrative, "", createdBy, createdAt.UTC().Format(time.RFC3339Nano), nil})
	sum := sha256.Sum256(buf)
	return sum[:]
}

// #3180: a row created before Create truncated, hashed over a nanosecond
// created_at and stored at microseconds, reads as clean with no
// tamper_detected row; a real content change still reads as tampered.
func TestGet_NanosecondCreatedAtIsNotTamper(t *testing.T) {
	// 345 and 678 ns remainders: below and above 500, so the test fails if
	// the column ever rounds instead of truncating.
	for _, nsec := range []int{789012345, 789012678} {
		t.Run(fmt.Sprint(nsec), func(t *testing.T) { nanosecondNotTamper(t, nsec) })
	}
}

func nanosecondNotTamper(t *testing.T, nsec int) {
	admin := dbtest.NewMigratePool(t)
	app := dbtest.NewAppPool(t)
	tenant := freshTenant(t, admin)
	ctrlID := seedControl(t, admin, tenant)

	nsClock := time.Date(2026, 5, 13, 12, 34, 56, nsec, time.UTC)
	store := walkthrough.NewStore(walkthrough.Config{Pool: app, Clock: func() time.Time { return nsClock }})
	ctx := dbtest.WithTenantCtx(t, tenant)

	w, err := store.Create(ctx, walkthrough.CreateInput{
		ControlID: ctrlID, Narrative: "ns narrative", CreatedBy: "key_test_3180",
	})
	if err != nil {
		t.Fatalf("Create: %v", err)
	}
	// Make it a legacy row: stamp the hash Create used to produce.
	if _, err := admin.Exec(context.Background(), `
		UPDATE walkthroughs SET canonical_hash = $3 WHERE tenant_id = $1 AND id = $2
	`, tenant, w.ID, legacyHash(ctrlID, "ns narrative", "key_test_3180", nsClock)); err != nil {
		t.Fatalf("seed legacy hash: %v", err)
	}
	got, err := store.Get(ctx, w.ID)
	if err != nil {
		t.Fatalf("Get: %v", err)
	}
	if got.TamperDetected {
		t.Fatalf("nanosecond-hashed row must not read as tampered")
	}
	rows, err := store.ListAuditLog(ctx, w.ID)
	if err != nil {
		t.Fatalf("ListAuditLog: %v", err)
	}
	for _, r := range rows {
		if r.Action == "tamper_detected" {
			t.Fatalf("unexpected tamper_detected audit row")
		}
	}

	if _, err := admin.Exec(context.Background(), `
		UPDATE walkthroughs SET narrative = 'edited' WHERE tenant_id = $1 AND id = $2
	`, tenant, w.ID); err != nil {
		t.Fatalf("out-of-band edit: %v", err)
	}
	got, err = store.Get(ctx, w.ID)
	if err != nil {
		t.Fatalf("Get after edit: %v", err)
	}
	if !got.TamperDetected {
		t.Fatalf("content change must still read as tampered")
	}
}

// #3180: Create hashes created_at, and Postgres stores timestamptz at
// microsecond precision. A clock with sub-microsecond digits (any Linux
// time.Now) made Get recompute a different hash from the stored value and
// report a fresh walkthrough as tampered. No attachment is added, so Get's
// recompute is the first comparison against the Create-time hash.
func TestCreate_SubMicrosecondClockIsNotTamper(t *testing.T) {
	admin := dbtest.NewMigratePool(t)
	app := dbtest.NewAppPool(t)
	tenant := freshTenant(t, admin)
	ctrlID := seedControl(t, admin, tenant)

	store := walkthrough.NewStore(walkthrough.Config{
		Pool:  app,
		Clock: func() time.Time { return time.Date(2026, 12, 6, 12, 0, 0, 123456789, time.UTC) },
	})
	ctx := dbtest.WithTenantCtx(t, tenant)

	w, err := store.Create(ctx, walkthrough.CreateInput{ControlID: ctrlID, Narrative: "ns clock", CreatedBy: "tester"})
	if err != nil {
		t.Fatalf("Create: %v", err)
	}
	got, err := store.Get(ctx, w.ID)
	if err != nil {
		t.Fatalf("Get: %v", err)
	}
	if got.TamperDetected {
		t.Fatalf("fresh walkthrough reads as tampered: created_at %s", got.CreatedAt.Format(time.RFC3339Nano))
	}
	if want := time.Date(2026, 12, 6, 12, 0, 0, 123456000, time.UTC); !got.CreatedAt.Equal(want) {
		t.Fatalf("created_at = %s, want truncation to %s", got.CreatedAt.Format(time.RFC3339Nano), want.Format(time.RFC3339Nano))
	}
}

// Get's tamper log is best-effort (#3193): a failing log INSERT must not
// abort the read transaction, so Get still returns the walkthrough with
// tampered=true. A trigger rejecting tamper_detected rows forces the
// INSERT to fail.
func TestGet_TamperLogFailureStillReturnsWalkthrough(t *testing.T) {
	admin := dbtest.NewMigratePool(t)
	app := dbtest.NewAppPool(t)
	tenant := freshTenant(t, admin)
	ctrlID := seedControl(t, admin, tenant)

	store := walkthrough.NewStore(walkthrough.Config{Pool: app})
	ctx := dbtest.WithTenantCtx(t, tenant)

	w, err := store.Create(ctx, walkthrough.CreateInput{ControlID: ctrlID, Narrative: "log-fail narrative", CreatedBy: "key_test_3193"})
	if err != nil {
		t.Fatalf("Create: %v", err)
	}
	if _, err := store.AddAttachment(ctx, walkthrough.AttachInput{
		WalkthroughID:  w.ID,
		StorageKey:     "tenant-" + tenant + "/" + uuid.NewString(),
		ContentType:    "image/png",
		SizeBytes:      128,
		SHA256Hex:      "3333333333333333333333333333333333333333333333333333333333333333",
		AnnotationsRaw: []byte(`{}`),
		UploadedBy:     "key_test_3193",
	}); err != nil {
		t.Fatalf("AddAttachment: %v", err)
	}
	if _, err := admin.Exec(context.Background(), `
		UPDATE walkthrough_attachments
		SET sha256_hash = '4444444444444444444444444444444444444444444444444444444444444444'
		WHERE tenant_id = $1 AND walkthrough_id = $2
	`, tenant, w.ID); err != nil {
		t.Fatalf("out-of-band tamper: %v", err)
	}

	// Force the tamper_detected INSERT to fail, for this tenant only.
	if _, err := admin.Exec(context.Background(), `
		DROP TRIGGER IF EXISTS wt_3193_reject_tamper_log ON walkthrough_audit_log;
		CREATE OR REPLACE FUNCTION wt_3193_reject_tamper_log() RETURNS trigger AS $$
		BEGIN
			IF NEW.action = 'tamper_detected' AND NEW.tenant_id = '`+tenant+`'::uuid THEN
				RAISE EXCEPTION 'forced tamper log failure (#3193 test)';
			END IF;
			RETURN NEW;
		END $$ LANGUAGE plpgsql;
		CREATE TRIGGER wt_3193_reject_tamper_log BEFORE INSERT ON walkthrough_audit_log
			FOR EACH ROW EXECUTE FUNCTION wt_3193_reject_tamper_log();
	`); err != nil {
		t.Fatalf("install failing trigger: %v", err)
	}
	t.Cleanup(func() {
		if _, err := admin.Exec(context.Background(), `
			DROP TRIGGER IF EXISTS wt_3193_reject_tamper_log ON walkthrough_audit_log;
			DROP FUNCTION IF EXISTS wt_3193_reject_tamper_log();
		`); err != nil {
			t.Errorf("drop failing trigger: %v", err)
		}
	})

	got, err := store.Get(ctx, w.ID)
	if err != nil {
		t.Fatalf("Get must survive a failed tamper log write, got: %v", err)
	}
	if !got.TamperDetected {
		t.Fatalf("expected tamper_detected=true")
	}
	if got.ID != w.ID {
		t.Fatalf("Get returned wrong walkthrough")
	}
	rows, err := store.ListAuditLog(ctx, w.ID)
	if err != nil {
		t.Fatalf("ListAuditLog: %v", err)
	}
	for _, r := range rows {
		if r.Action == "tamper_detected" {
			t.Fatalf("tamper_detected row exists despite forced failure")
		}
	}
}

// #3344: the export and PDF name the control by its own ID, which is not
// hashed, so a walkthrough recorded before the control had one still
// verifies.
func TestGet_OwnControlIDInExport_NotHashed(t *testing.T) {
	admin := dbtest.NewMigratePool(t)
	app := dbtest.NewAppPool(t)
	tenant := freshTenant(t, admin)
	ctrlID := seedControl(t, admin, tenant)
	store := walkthrough.NewStore(walkthrough.Config{Pool: app})
	ctx := dbtest.WithTenantCtx(t, tenant)

	w, err := store.Create(ctx, walkthrough.CreateInput{ControlID: ctrlID, Narrative: "n", CreatedBy: "key_3344"})
	if err != nil {
		t.Fatalf("Create: %v", err)
	}
	get := func() walkthrough.Walkthrough {
		t.Helper()
		got, err := store.Get(ctx, w.ID)
		if err != nil {
			t.Fatalf("Get: %v", err)
		}
		return got
	}
	if got := walkthrough.ToExportJSON(get()).OrgControlID; got != "" {
		t.Errorf("no own ID: org_control_id = %q", got)
	}
	if _, err := admin.Exec(context.Background(), `UPDATE controls SET external_refs = $2::jsonb WHERE id = $1`,
		ctrlID, `[{"system":"organisation","kind":"reference","id":"ACME-21"}]`); err != nil {
		t.Fatalf("set own ID: %v", err)
	}
	got := get()
	if ex := walkthrough.ToExportJSON(got); ex.OrgControlID != "ACME-21" || ex.ControlID != ctrlID.String() {
		t.Errorf("export = %q / %q", ex.OrgControlID, ex.ControlID)
	}
	if got.TamperDetected {
		t.Error("an own ID must not change the walkthrough's hash")
	}
}
