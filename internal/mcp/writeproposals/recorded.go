package writeproposals

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"reflect"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"

	evidencev1 "github.com/mgoodric/security-atlas/gen/proto/evidence/v1"
	"github.com/mgoodric/security-atlas/internal/canonjson"
	"github.com/mgoodric/security-atlas/internal/db/dbx"
	"github.com/mgoodric/security-atlas/internal/evidence/ingest"
	"github.com/mgoodric/security-atlas/internal/evidence/redact"
)

// refuseRecorded refuses with ErrEvidenceRecorded to end p as if nothing
// happened when the ledger already holds the evidence p wrote, as an earlier
// build could leave it. Confirming p adopts that record
// (ingestProposalRecord), so p can still be closed.
//
// An earlier build also took input no record can be built from today. Such a
// p cannot be confirmed, so it is not held, though it may have written
// evidence: that is logged for an operator.
func refuseRecorded(ctx context.Context, tx pgx.Tx, p Proposal) error {
	var build func(Proposal) (*evidencev1.EvidenceRecord, error)
	switch p.ToolName {
	case ToolPushEvidence:
		build = pushEvidenceRecord
	case ToolUpdateControlState:
		build = controlStateRecord
	default:
		return nil
	}
	key := idempotencyKey(p.ID)
	row, err := dbx.New(tx).GetEvidenceRecordByIdempotency(ctx, dbx.GetEvidenceRecordByIdempotencyParams{
		TenantID:       pgtype.UUID{Bytes: p.TenantID, Valid: true},
		IdempotencyKey: &key,
	})
	if errors.Is(err, pgx.ErrNoRows) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("look up recorded evidence: %w", err)
	}
	want, err := build(p)
	if err != nil {
		slog.WarnContext(ctx, "mcp proposal: cannot check for the evidence this proposal wrote",
			"proposal_id", p.ID, "record_id", ingest.RowID(row))
		return nil
	}
	got, err := ingest.RecordFromLedgerRow(row)
	if err != nil {
		return fmt.Errorf("read recorded evidence: %w", err)
	}
	wrote, err := wroteRecord(p, want, got)
	if err != nil {
		return fmt.Errorf("compare recorded evidence: %w", err)
	}
	if wrote {
		return ErrEvidenceRecorded
	}
	return nil
}

// wroteRecord reports whether got holds what p's applier writes, want.
// observed_at counts only when p names it, since it otherwise defaults to the
// time of the run; a payload value ingest redacted matches any value.
func wroteRecord(p Proposal, want, got *evidencev1.EvidenceRecord) (bool, error) {
	var named struct {
		ObservedAt string `json:"observed_at"`
	}
	if err := json.Unmarshal(p.ToolInput, &named); err != nil {
		return false, err
	}
	if named.ObservedAt != "" && p.ToolName == ToolPushEvidence &&
		!want.GetObservedAt().AsTime().Truncate(time.Microsecond).Equal(got.GetObservedAt().AsTime().Truncate(time.Microsecond)) {
		return false, nil
	}
	wantScope, err := canonjson.MarshalCanonicalScope(want.GetScope())
	if err != nil {
		return false, err
	}
	gotScope, err := canonjson.MarshalCanonicalScope(got.GetScope())
	if err != nil {
		return false, err
	}
	by, was := want.GetSourceAttribution(), got.GetSourceAttribution()
	return got.GetEvidenceKind() == want.GetEvidenceKind() &&
		got.GetSchemaVersion() == want.GetSchemaVersion() &&
		got.GetControlId() == want.GetControlId() &&
		got.GetResult() == want.GetResult() &&
		bytes.Equal(gotScope, wantScope) &&
		was.GetActorType() == by.GetActorType() &&
		was.GetActorId() == by.GetActorId() &&
		was.GetSessionId() == by.GetSessionId() &&
		samePayload(want.GetPayload().AsMap(), got.GetPayload().AsMap()), nil
}

// samePayload reports whether got is want as the ledger stores it.
func samePayload(want, got any) bool {
	if got == redact.Marker {
		return true
	}
	switch g := got.(type) {
	case map[string]any:
		w, ok := want.(map[string]any)
		if !ok || len(w) != len(g) {
			return false
		}
		for k, v := range g {
			if inner, has := w[k]; !has || !samePayload(inner, v) {
				return false
			}
		}
		return true
	case []any:
		w, ok := want.([]any)
		if !ok || len(w) != len(g) {
			return false
		}
		for i := range g {
			if !samePayload(w[i], g[i]) {
				return false
			}
		}
		return true
	}
	return reflect.DeepEqual(want, got)
}
