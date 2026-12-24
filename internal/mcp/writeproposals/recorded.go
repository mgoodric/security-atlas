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
	"google.golang.org/protobuf/proto"

	evidencev1 "github.com/mgoodric/security-atlas/gen/proto/evidence/v1"
	"github.com/mgoodric/security-atlas/internal/api/schemaregistry"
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
// evidence: the record found is logged and returned as unchecked, for the
// decision's audit row.
func refuseRecorded(ctx context.Context, ing EvidenceProcessor, tx pgx.Tx, p Proposal) (unchecked string, err error) {
	var build func(Proposal) (*evidencev1.EvidenceRecord, error)
	switch p.ToolName {
	case ToolPushEvidence:
		build = pushEvidenceRecord
	case ToolUpdateControlState:
		build = controlStateRecord
	default:
		return "", nil
	}
	key := idempotencyKey(p.ID)
	row, err := dbx.New(tx).GetEvidenceRecordByIdempotency(ctx, dbx.GetEvidenceRecordByIdempotencyParams{
		TenantID:       pgtype.UUID{Bytes: p.TenantID, Valid: true},
		IdempotencyKey: &key,
	})
	if errors.Is(err, pgx.ErrNoRows) {
		return "", nil
	}
	if err != nil {
		return "", fmt.Errorf("look up recorded evidence: %w", err)
	}
	want, err := build(p)
	if err != nil {
		slog.WarnContext(ctx, "mcp proposal: cannot check for the evidence this proposal wrote",
			"proposal_id", p.ID, "record_id", ingest.RowID(row))
		return ingest.RowID(row), nil
	}
	wrote, err := recordedAs(redact.WithTx(ctx, tx), ing, p, want, row)
	// Its payload cannot be compared without the kind's rules, and confirm
	// cannot apply it either, so it is not held.
	if errors.Is(err, ingest.ErrUnknownKind) || errors.Is(err, ingest.ErrSchemaUnusable) {
		slog.WarnContext(ctx, "mcp proposal: cannot check for the evidence this proposal wrote",
			"proposal_id", p.ID, "record_id", ingest.RowID(row), "error", err.Error())
		return ingest.RowID(row), nil
	}
	if err != nil {
		return "", err
	}
	if wrote {
		return "", ErrEvidenceRecorded
	}
	return "", nil
}

// recordRedactor applies a kind's redaction rules as ingest does.
// *ingest.Service satisfies it.
type recordRedactor interface {
	Redact(ctx context.Context, tenantID string, rec *evidencev1.EvidenceRecord) error
}

// recordedAs reports whether row, the record already under p's key, holds
// want, what p writes, as ing stores it. want is not changed. A record that
// differs outside the payload is told apart without the kind's rules; when
// the rest matches and the kind is not registered, the error is
// ingest.ErrUnknownKind, and ingest.ErrSchemaUnusable when its schema cannot
// be used.
func recordedAs(ctx context.Context, ing EvidenceProcessor, p Proposal, want *evidencev1.EvidenceRecord,
	row dbx.EvidenceRecord) (bool, error) {
	got, err := ingest.RecordFromLedgerRow(row)
	if err != nil {
		return false, fmt.Errorf("read recorded evidence: %w", err)
	}
	if r, ok := ing.(recordRedactor); ok {
		want = proto.Clone(want).(*evidencev1.EvidenceRecord)
		plain := proto.Clone(want).(*evidencev1.EvidenceRecord)
		plain.Payload = got.GetPayload()
		same, err := wroteRecord(p, plain, got)
		if err != nil {
			return false, fmt.Errorf("compare recorded evidence: %w", err)
		}
		if !same {
			return false, nil
		}
		err = r.Redact(ctx, p.TenantID.String(), want)
		if errors.Is(err, schemaregistry.ErrUnknownKind) {
			return false, fmt.Errorf("%w: redact proposed evidence: %w", ingest.ErrUnknownKind, err)
		}
		if err != nil {
			return false, fmt.Errorf("redact proposed evidence: %w", err)
		}
		// The record may predate a rule that now applies to it.
		if err := r.Redact(ctx, p.TenantID.String(), got); err != nil {
			return false, fmt.Errorf("redact recorded evidence: %w", err)
		}
	}
	wrote, err := wroteRecord(p, want, got)
	if err != nil {
		return false, fmt.Errorf("compare recorded evidence: %w", err)
	}
	return wrote, nil
}

// wroteRecord reports whether got holds what p's applier writes, want,
// already redacted. observed_at counts only when p names it, since it
// otherwise defaults to the time of the run.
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
		got.GetPayloadUri() == want.GetPayloadUri() &&
		got.GetResult() == want.GetResult() &&
		bytes.Equal(gotScope, wantScope) &&
		was.GetActorType() == by.GetActorType() &&
		was.GetActorId() == by.GetActorId() &&
		was.GetSessionId() == by.GetSessionId() &&
		reflect.DeepEqual(want.GetPayload().AsMap(), got.GetPayload().AsMap()), nil
}
