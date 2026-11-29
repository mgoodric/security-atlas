//go:build integration

// #1910: a push whose control_id is a superseded control UUID links to the
// active row of that control's bundle. Reads join through the active row,
// so before this the evidence was stored and never seen.

package ingest_test

import (
	"context"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"google.golang.org/protobuf/types/known/timestamppb"

	evidencev1 "github.com/mgoodric/security-atlas/gen/proto/evidence/v1"
	"github.com/mgoodric/security-atlas/internal/dbtest"
	"github.com/mgoodric/security-atlas/internal/evidence/ingest"
)

// seedChain inserts n versions of one bundle under tenant, each
// superseded by the next; the last is the head. One transaction, so the
// deferred superseded_by FK sees every row.
func seedChain(t *testing.T, admin *pgxpool.Pool, tenant, bundleID string, n int) []uuid.UUID {
	t.Helper()
	ids := make([]uuid.UUID, n)
	for i := range ids {
		ids[i] = uuid.New()
	}
	err := pgx.BeginFunc(context.Background(), admin, func(tx pgx.Tx) error {
		for i, id := range ids {
			var next *uuid.UUID
			if i+1 < n {
				next = &ids[i+1]
			}
			if _, err := tx.Exec(context.Background(), `
				INSERT INTO controls (id, tenant_id, title, control_family, implementation_type, bundle_id, version, superseded_by)
				VALUES ($1, $2, '#1910 control', 'IAC', 'manual_attested', $3, $4, $5)
			`, id, tenant, bundleID, i+1, next); err != nil {
				return err
			}
		}
		return nil
	})
	if err != nil {
		t.Fatalf("seed chain: %v", err)
	}
	t.Cleanup(func() {
		for _, id := range ids {
			_, _ = admin.Exec(context.Background(), `UPDATE controls SET superseded_by = NULL WHERE id = $1`, id)
		}
		for _, id := range ids {
			_, _ = admin.Exec(context.Background(), `DELETE FROM controls WHERE id = $1`, id)
		}
	})
	return ids
}

// acceptedReason returns the reason_code of the credential's one accepted
// audit row for recordID.
func acceptedReason(t *testing.T, app *pgxpool.Pool, tenant, credID, recordID string) string {
	t.Helper()
	for _, e := range listAuditEntries(t, app, tenant, credID) {
		if e.RecordID.Valid && uuid.UUID(e.RecordID.Bytes).String() == recordID {
			if e.Decision != "accepted" {
				t.Fatalf("audit decision for %s = %q, want accepted", recordID, e.Decision)
			}
			return e.ReasonCode
		}
	}
	t.Fatalf("no audit row for record %s", recordID)
	return ""
}

// A push to the first version of a three-version chain (two hops from the
// head) links to the head, keeps the requested id in control_ref, reports
// the head in the receipt, and audits the redirect. The middle version
// redirects the same way; the head itself is not a redirect.
func TestPushSupersededControlIDRedirectsToHead(t *testing.T) {
	svc, app, _ := boot(t)
	admin := dbtest.NewMigratePool(t)
	chain := seedChain(t, admin, tenantA, "bundle_1910_"+uuid.NewString()[:8], 3)
	head := chain[2]

	for _, tc := range []struct {
		name   string
		sent   uuid.UUID
		reason string
	}{
		{"two hops", chain[0], ingest.ReasonRedirectedSupersededControlID},
		{"one hop", chain[1], ingest.ReasonRedirectedSupersededControlID},
		{"head", head, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			cred := mkCred(tenantA, nil, "")
			receipt, decision, err := svc.Process(context.Background(),
				boundRecord(t, func(r *evidencev1.EvidenceRecord) { r.ControlId = tc.sent.String() }), cred)
			if err != nil || decision != ingest.DecisionAccepted {
				t.Fatalf("Process: decision %s, err %v", decision, err)
			}
			got, ref := ledgerControl(t, admin, receipt.RecordID)
			if !got.Valid || uuid.UUID(got.Bytes) != head {
				t.Fatalf("control_id = %v, want head %s (sent %s)", got, head, tc.sent)
			}
			if ref != tc.sent.String() {
				t.Fatalf("control_ref = %q, want the requested id %s", ref, tc.sent)
			}
			if receipt.LinkedControlID != head.String() {
				t.Fatalf("receipt.LinkedControlID = %q, want head %s", receipt.LinkedControlID, head)
			}
			if r := acceptedReason(t, app, tenantA, cred.ID, receipt.RecordID); r != tc.reason {
				t.Fatalf("audit reason_code = %q, want %q", r, tc.reason)
			}
		})
	}
}

// A superseded control whose bundle has no active row (its successor sits in
// another bundle) keeps the requested id rather than dropping the record,
// and the audit row says why.
func TestPushSupersededControlIDNoActiveRowKeepsRequestedID(t *testing.T) {
	svc, app, _ := boot(t)
	admin := dbtest.NewMigratePool(t)
	successor := seedBundleControl(t, admin, tenantA, "bundle_1910_succ_"+uuid.NewString()[:8])
	orphan := uuid.New()
	if _, err := admin.Exec(context.Background(), `
		INSERT INTO controls (id, tenant_id, title, control_family, implementation_type, bundle_id, superseded_by)
		VALUES ($1, $2, '#1910 orphan', 'IAC', 'manual_attested', $3, $4)
	`, orphan, tenantA, "bundle_1910_orphan_"+uuid.NewString()[:8], successor); err != nil {
		t.Fatalf("seed orphan: %v", err)
	}
	t.Cleanup(func() {
		_, _ = admin.Exec(context.Background(), `DELETE FROM controls WHERE id = $1`, orphan)
	})

	cred := mkCred(tenantA, nil, "")
	receipt, decision, err := svc.Process(context.Background(),
		boundRecord(t, func(r *evidencev1.EvidenceRecord) { r.ControlId = orphan.String() }), cred)
	if err != nil || decision != ingest.DecisionAccepted {
		t.Fatalf("Process: decision %s, err %v", decision, err)
	}
	got, ref := ledgerControl(t, admin, receipt.RecordID)
	if !got.Valid || uuid.UUID(got.Bytes) != orphan {
		t.Fatalf("control_id = %v, want the requested id %s", got, orphan)
	}
	if ref != orphan.String() {
		t.Fatalf("control_ref = %q, want %s", ref, orphan)
	}
	if receipt.LinkedControlID != orphan.String() {
		t.Fatalf("receipt.LinkedControlID = %q, want %s", receipt.LinkedControlID, orphan)
	}
	if r := acceptedReason(t, app, tenantA, cred.ID, receipt.RecordID); r != ingest.ReasonSupersededControlIDNoActive {
		t.Fatalf("audit reason_code = %q, want %q", r, ingest.ReasonSupersededControlIDNoActive)
	}
}

// The frozen-period edge: a record pushed to the superseded id after a
// freeze, observed before frozen_at, lands on the head. The frozen read of
// the superseded id keeps exactly what it held at the freeze, the frozen
// read of the head does not admit the post-freeze row (ingested_at bound),
// and the tenant-wide freeze hash still replays.
func TestPushSupersededControlIDAfterFreeze(t *testing.T) {
	f := setupFreezeFixture(t)
	bundleID := "bundle_1910_frozen_" + uuid.NewString()[:8]
	old := uuid.New()
	if _, err := f.admin.Exec(context.Background(), `
		INSERT INTO controls (id, tenant_id, title, control_family, implementation_type, bundle_id)
		VALUES ($1, $2, '#1910 v1', 'IAC', 'manual_attested', $3)
	`, old, f.tenant, bundleID); err != nil {
		t.Fatalf("seed v1: %v", err)
	}

	// Before the supersede, a push to v1 links to v1.
	pre := f.attestation(t)
	pre.ControlId = old.String()
	pre.ObservedAt = timestamppb.New(time.Now().Add(-2 * time.Hour))
	preReceipt, _, err := f.svc.Process(context.Background(), pre, f.cred())
	if err != nil || preReceipt.LinkedControlID != old.String() {
		t.Fatalf("pre-supersede push: linked %q, err %v", preReceipt.LinkedControlID, err)
	}

	// Re-upload: v2 supersedes v1.
	head := uuid.New()
	if err := pgx.BeginFunc(context.Background(), f.admin, func(tx pgx.Tx) error {
		if _, err := tx.Exec(context.Background(),
			`UPDATE controls SET superseded_by = $1 WHERE id = $2`, head, old); err != nil {
			return err
		}
		_, err := tx.Exec(context.Background(), `
			INSERT INTO controls (id, tenant_id, title, control_family, implementation_type, bundle_id, version)
			VALUES ($1, $2, '#1910 v2', 'IAC', 'manual_attested', $3, 2)
		`, head, f.tenant, bundleID)
		return err
	}); err != nil {
		t.Fatalf("supersede: %v", err)
	}

	if _, err := f.periods.Freeze(f.ctx, f.period.ID, "key_test_1910", time.Time{}); err != nil {
		t.Fatalf("Freeze: %v", err)
	}
	frozenOld, err := f.periods.ControlState(f.ctx, f.period.ID, old)
	if err != nil {
		t.Fatalf("ControlState(v1) at freeze: %v", err)
	}

	// After the freeze, a connector still configured with v1's UUID pushes
	// a record observed before frozen_at.
	post := f.attestation(t)
	post.ControlId = old.String()
	postReceipt, decision, err := f.svc.Process(context.Background(), post, f.cred())
	if err != nil || decision != ingest.DecisionAccepted {
		t.Fatalf("post-freeze push: decision %s, err %v", decision, err)
	}
	if postReceipt.LinkedControlID != head.String() {
		t.Fatalf("post-freeze receipt.LinkedControlID = %q, want head %s", postReceipt.LinkedControlID, head)
	}
	got, ref := ledgerControl(t, f.admin, postReceipt.RecordID)
	if !got.Valid || uuid.UUID(got.Bytes) != head || ref != old.String() {
		t.Fatalf("post-freeze row: control_id %v control_ref %q, want %s / %s", got, ref, head, old)
	}

	afterOld, err := f.periods.ControlState(f.ctx, f.period.ID, old)
	if err != nil {
		t.Fatalf("ControlState(v1) after push: %v", err)
	}
	if len(frozenOld) != 1 || frozenOld[0].EvidenceRecordID.String() != preReceipt.RecordID ||
		len(afterOld) != 1 || afterOld[0].EvidenceRecordID != frozenOld[0].EvidenceRecordID {
		t.Fatalf("frozen v1 read: at freeze %+v, after push %+v; want only the pre-supersede record %s",
			frozenOld, afterOld, preReceipt.RecordID)
	}
	frozenHead, err := f.periods.ControlState(f.ctx, f.period.ID, head)
	if err != nil {
		t.Fatalf("ControlState(v2): %v", err)
	}
	if len(frozenHead) != 0 {
		t.Fatalf("frozen v2 read admitted %+v; a row ingested after frozen_at must stay out", frozenHead)
	}
	got2 := f.assertHashReplays(t)
	if !postReceipt.IngestedAt.After(*got2.FrozenAt) {
		t.Fatalf("ingested_at %s not after frozen_at %s", postReceipt.IngestedAt, *got2.FrozenAt)
	}
}
