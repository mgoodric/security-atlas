// Package walkthrough owns the slice 027 walkthrough recording primitive.
//
// Canvas §8.3: a Walkthrough(control, narrative, attachments[]) is an
// auditor's or control-owner's recorded explanation of how a control
// operates, hashed and signed. Each walkthrough is a tenant-scoped audit
// artifact with provenance (created_by + created_at), an optional pin to
// an audit_period_id (slice 028), zero-or-more attachments stored in the
// slice 036 artifact store, and a SHA-256 content commitment over the
// canonical JSON form.
//
// The hash inputs follow ADR 0003's content-only-inputs principle:
// content-derived fields only -- no random salt, no wall-clock other than
// the immutable created_at -- so the same content rehashes to the same
// bytes (tamper detection at retrieval, AC-6).
//
// Lifecycle:
//
//	draft       -> draft     attachment added; hash recomputed.
//	draft       -> finalized terminal; one final hash recompute is committed.
//	finalized   -> finalized any mutation attempt returns ErrFinalized (409).
//
// Audit-period freeze (constitutional invariant #10): when the walkthrough's
// audit_period_id points at a frozen audit_periods row, the store rejects
// all mutation paths with ErrPeriodFrozen.
package walkthrough

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"sort"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/mgoodric/security-atlas/internal/audit/sink"
	"github.com/mgoodric/security-atlas/internal/audit/unifiedlog"
	"github.com/mgoodric/security-atlas/internal/db/dbx"
	"github.com/mgoodric/security-atlas/internal/tenancy"
)

// ErrNotFound is returned when a tenant-scoped lookup yields zero rows.
var ErrNotFound = errors.New("walkthrough: not found")

// ErrFinalized is returned when a mutation is attempted on a walkthrough
// in status='finalized'. The HTTP handler surfaces this as 409 Conflict.
var ErrFinalized = errors.New("walkthrough: already finalized")

// ErrPeriodFrozen is returned when the walkthrough's audit_period_id
// points at a frozen audit_periods row. Constitutional invariant #10 +
// anti-criterion P0-3 ("no mutation after period freeze").
var ErrPeriodFrozen = errors.New("walkthrough: audit period is frozen")

// ErrTampered is returned by AddAttachment, CheckAttachable and Finalize when the stored
// canonical_hash does not match the row's current content. They refuse
// rather than re-hash, which would erase the evidence of tampering.
var ErrTampered = errors.New("walkthrough: stored hash does not match content (tamper detected)")

// Status enumerates the walkthrough lifecycle states. The DB CHECK
// constraint mirrors this enum.
type Status string

const (
	StatusDraft     Status = "draft"
	StatusFinalized Status = "finalized"
)

// Walkthrough is the public shape returned from the Store. Mirrors the
// walkthroughs row plus any attachment list the caller requested.
type Walkthrough struct {
	ID            uuid.UUID
	TenantID      uuid.UUID
	AuditPeriodID *uuid.UUID
	ControlID     uuid.UUID
	// OrgControlID is the organisation's own ID of that control, "" when
	// it has none (#3344). Read for display on Get; never hashed.
	OrgControlID  string
	Narrative     string
	Transcript    string
	CanonicalHash []byte
	Status        Status
	CreatedBy     string
	CreatedAt     time.Time
	UpdatedAt     time.Time
	// Attachments is populated by Get / List when the caller requests it.
	// nil when the caller asked for the metadata-only shape.
	Attachments []Attachment
	// TamperDetected is set on Get when the stored canonical_hash does
	// not match the re-computed hash from the current attachment set.
	// Walkthroughs that pass the check have TamperDetected = false. (AC-6)
	TamperDetected bool
}

// Attachment is the metadata for one file attached to a walkthrough.
type Attachment struct {
	ID             uuid.UUID
	TenantID       uuid.UUID
	WalkthroughID  uuid.UUID
	StorageKey     string
	ContentType    string
	SizeBytes      int64
	SHA256Hex      string
	AnnotationsRaw []byte // raw JSON bytes; callers decode per-feature
	UploadedBy     string
	UploadedAt     time.Time
}

// CreateInput is the API shape for POST /v1/walkthroughs.
type CreateInput struct {
	ControlID     uuid.UUID
	AuditPeriodID *uuid.UUID // optional pin
	Narrative     string
	Transcript    string // optional
	CreatedBy     string
}

// AttachInput is the API shape for adding one attachment to an existing
// walkthrough.
type AttachInput struct {
	WalkthroughID  uuid.UUID
	StorageKey     string
	ContentType    string
	SizeBytes      int64
	SHA256Hex      string
	AnnotationsRaw []byte
	UploadedBy     string
}

// Store is the entry point for slice-027 read/write operations.
type Store struct {
	pool  *pgxpool.Pool
	clock func() time.Time
}

// Config wires the Store.
type Config struct {
	Pool  *pgxpool.Pool
	Clock func() time.Time // optional; defaults to time.Now
}

// NewStore constructs a Store.
func NewStore(cfg Config) *Store {
	clock := cfg.Clock
	if clock == nil {
		clock = func() time.Time { return time.Now().UTC() }
	}
	return &Store{pool: cfg.Pool, clock: clock}
}

// Create inserts a new walkthrough in status='draft', stamps the initial
// canonical_hash (over the no-attachment shape), and writes a
// walkthrough_created audit log row. AC-1.
//
// If AuditPeriodID is set, the period must exist for the caller's tenant
// AND not be frozen; otherwise ErrPeriodFrozen / ErrNotFound is returned.
func (s *Store) Create(ctx context.Context, in CreateInput) (Walkthrough, error) {
	if in.Narrative == "" {
		return Walkthrough{}, fmt.Errorf("walkthrough: narrative must be non-empty")
	}
	if in.CreatedBy == "" {
		return Walkthrough{}, fmt.Errorf("walkthrough: created_by must be non-empty")
	}
	if in.ControlID == uuid.Nil {
		return Walkthrough{}, fmt.Errorf("walkthrough: control_id must be non-zero")
	}

	// Truncate to microseconds: the hash covers created_at, and Postgres stores
	// timestamptz at microsecond precision, so a nanosecond clock reading would
	// hash differently from the value Get reads back (#3180).
	now := s.clock().UTC().Truncate(time.Microsecond)
	var out Walkthrough
	err := s.inTx(ctx, func(ctx context.Context, q *dbx.Queries, tenantID uuid.UUID) error {
		if err := s.assertPeriodNotFrozen(ctx, q, tenantID, in.AuditPeriodID); err != nil {
			return err
		}
		id := uuid.New()
		initialHash, err := computeHash(hashInputs{
			ControlID:        in.ControlID,
			Narrative:        in.Narrative,
			Transcript:       in.Transcript,
			CreatedBy:        in.CreatedBy,
			CreatedAt:        now,
			AttachmentHashes: nil,
		})
		if err != nil {
			return fmt.Errorf("compute initial hash: %w", err)
		}
		row, err := q.CreateWalkthrough(ctx, dbx.CreateWalkthroughParams{
			ID:            pgUUID(id),
			TenantID:      pgUUID(tenantID),
			AuditPeriodID: pgUUIDPtr(in.AuditPeriodID),
			ControlID:     pgUUID(in.ControlID),
			Narrative:     in.Narrative,
			Transcript:    nullableString(in.Transcript),
			CanonicalHash: initialHash,
			CreatedBy:     in.CreatedBy,
			CreatedAt:     pgTimestamptz(now),
		})
		if err != nil {
			return fmt.Errorf("create walkthrough: %w", err)
		}
		if err := writeLog(ctx, q, tenantID, row.ID, "walkthrough_created", in.CreatedBy,
			map[string]any{
				"control_id":      in.ControlID.String(),
				"audit_period_id": uuidPtrString(in.AuditPeriodID),
			}); err != nil {
			return err
		}
		out = walkthroughFromRow(row)
		return nil
	})
	return out, err
}

// Get returns one walkthrough by id, with the attachment list and a
// tamper-detection flag. AC-4 + AC-6.
//
// Tamper detection: the stored canonical_hash is compared to the hash
// re-computed from the current attachment set. A mismatch flips
// TamperDetected to true and writes a tamper_detected audit log row.
// One exception: a stored hash that matches after adding 1-999 ns to
// created_at is a precision artifact of a pre-truncation Create (#3180),
// not tampering, and sets no flag and writes no row.
// The walkthrough is still returned (the auditor can inspect what
// changed) -- the surfaced flag is the signal.
func (s *Store) Get(ctx context.Context, id uuid.UUID) (Walkthrough, error) {
	var out Walkthrough
	// REPEATABLE READ: the row and its attachments are read from one
	// snapshot. At READ COMMITTED a concurrent attach committing between
	// the two reads left the row's hash stale against the new attachment
	// set and logged a false tamper_detected (#3191). The tx can't be
	// read-only: it writes the tamper log, after both reads.
	err := s.inTxWithTx(ctx, pgx.TxOptions{IsoLevel: pgx.RepeatableRead}, func(ctx context.Context, tx pgx.Tx, q *dbx.Queries, tenantID uuid.UUID) error {
		row, err := q.GetWalkthroughByID(ctx, dbx.GetWalkthroughByIDParams{
			TenantID: pgUUID(tenantID),
			ID:       pgUUID(id),
		})
		if err != nil {
			if errors.Is(err, pgx.ErrNoRows) {
				return ErrNotFound
			}
			return fmt.Errorf("get walkthrough: %w", err)
		}
		// AC-6 tamper detection: re-hash the current content + sorted
		// attachment hashes, compare to the stored canonical_hash.
		wt, recomputed, tampered, err := checkStoredHash(ctx, q, tenantID, row)
		if err != nil {
			return err
		}
		// Copy the assembled walkthrough into the function result, then
		// flip TamperDetected on `out` directly when the hash mismatch
		// is detected. (Writing `wt.TamperDetected = true` before the
		// copy is functionally identical, but CodeQL's
		// `go/useless-assignment-to-field` taint analysis can't see
		// through the value copy and flags the local-var write as
		// useless.)
		out = wt
		name, err := q.GetControlName(ctx, dbx.GetControlNameParams{
			TenantID: pgUUID(tenantID),
			ID:       row.ControlID,
		})
		if err != nil && !errors.Is(err, pgx.ErrNoRows) {
			return fmt.Errorf("get walkthrough control: %w", err)
		}
		out.OrgControlID = name.OrgControlID
		if tampered {
			out.TamperDetected = true
			// Best-effort: log the detection. A failure here does NOT
			// fail the Get -- the auditor still needs to see the row.
			// The write runs in a savepoint: in Postgres a failed
			// statement aborts the whole transaction, so without it the
			// Commit below would fail and Get would return an error.
			logTamperBestEffort(ctx, tx, tenantID, row.ID, wt.CanonicalHash, recomputed)
		}
		return nil
	})
	return out, err
}

// List returns walkthroughs for the current tenant. Newest first.
// Attachments are NOT populated on the list path -- callers needing the
// full shape call Get per row.
func (s *Store) List(ctx context.Context) ([]Walkthrough, error) {
	var out []Walkthrough
	err := s.inTx(ctx, func(ctx context.Context, q *dbx.Queries, tenantID uuid.UUID) error {
		rows, err := q.ListWalkthroughsByTenant(ctx, pgUUID(tenantID))
		if err != nil {
			return fmt.Errorf("list walkthroughs: %w", err)
		}
		out = make([]Walkthrough, len(rows))
		for i, r := range rows {
			out[i] = walkthroughFromRow(r)
		}
		return nil
	})
	return out, err
}

// CheckAttachable reports whether AddAttachment would accept an
// attachment for walkthrough id right now: ErrNotFound, ErrFinalized,
// ErrPeriodFrozen or ErrTampered, the same as AddAttachment, or nil. The upload handler
// calls it before storing the blob, so a rejected attach does not leave
// an artifact nothing references (security-atlas#1939). It holds no lock
// across to AddAttachment, which repeats the checks under its own lock.
func (s *Store) CheckAttachable(ctx context.Context, id uuid.UUID, actor string) error {
	var refused error
	err := s.inTx(ctx, func(ctx context.Context, q *dbx.Queries, tenantID uuid.UUID) error {
		row, err := s.attachableRow(ctx, q, tenantID, id, actor)
		if err != nil {
			return err
		}
		// Same tamper check as AddAttachment (#3184), so a tampered draft
		// is refused before the blob is stored. Commits so the
		// tamper_detected row persists.
		if err := verifyStoredHash(ctx, q, tenantID, row); err != nil {
			return refuseTampered(err, &refused)
		}
		return nil
	})
	if err == nil {
		err = refused
	}
	return err
}

// attachableRow loads walkthrough id and rejects it unless it is a draft
// in an unfrozen period. A frozen-period rejection is audit-logged.
func (s *Store) attachableRow(ctx context.Context, q *dbx.Queries, tenantID, id uuid.UUID, actor string) (dbx.Walkthrough, error) {
	row, err := q.GetWalkthroughByIDForUpdate(ctx, dbx.GetWalkthroughByIDForUpdateParams{
		TenantID: pgUUID(tenantID),
		ID:       pgUUID(id),
	})
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return dbx.Walkthrough{}, ErrNotFound
		}
		return dbx.Walkthrough{}, fmt.Errorf("get walkthrough (attach): %w", err)
	}
	if row.Status != string(StatusDraft) {
		return dbx.Walkthrough{}, ErrFinalized
	}
	var periodPtr *uuid.UUID
	if row.AuditPeriodID.Valid {
		pid := uuid.UUID(row.AuditPeriodID.Bytes)
		periodPtr = &pid
	}
	if err := s.assertPeriodNotFrozen(ctx, q, tenantID, periodPtr); err != nil {
		if errors.Is(err, ErrPeriodFrozen) {
			_ = writeLog(ctx, q, tenantID, row.ID, "mutation_rejected_frozen", actor,
				map[string]any{"attempted_action": "attachment_added"})
		}
		return dbx.Walkthrough{}, err
	}
	return row, nil
}

// AddAttachment appends one attachment to a walkthrough and recomputes
// the canonical_hash to commit to the new attachment set. AC-2 + AC-3.
//
// Rejects with ErrFinalized when the walkthrough is finalized; rejects
// with ErrPeriodFrozen when the walkthrough's audit_period is frozen;
// rejects with ErrTampered (and logs tamper_detected) when the stored
// hash does not match the row's content.
func (s *Store) AddAttachment(ctx context.Context, in AttachInput) (Walkthrough, error) {
	if in.WalkthroughID == uuid.Nil {
		return Walkthrough{}, fmt.Errorf("walkthrough: walkthrough_id required")
	}
	if in.StorageKey == "" {
		return Walkthrough{}, fmt.Errorf("walkthrough: storage_key required")
	}
	if in.SHA256Hex == "" || len(in.SHA256Hex) != 64 {
		return Walkthrough{}, fmt.Errorf("walkthrough: sha256_hex must be 64 lowercase hex chars")
	}
	if in.UploadedBy == "" {
		return Walkthrough{}, fmt.Errorf("walkthrough: uploaded_by required")
	}
	annotations := in.AnnotationsRaw
	if len(annotations) == 0 {
		annotations = []byte(`{}`)
	}

	var out Walkthrough
	var refused error
	err := s.inTx(ctx, func(ctx context.Context, q *dbx.Queries, tenantID uuid.UUID) error {
		row, err := s.attachableRow(ctx, q, tenantID, in.WalkthroughID, in.UploadedBy)
		if err != nil {
			return err
		}
		// Verify before writing: re-hashing a tampered row would erase
		// the evidence (#3184).
		if err := verifyStoredHash(ctx, q, tenantID, row); err != nil {
			return refuseTampered(err, &refused)
		}
		if _, err := q.CreateWalkthroughAttachment(ctx, dbx.CreateWalkthroughAttachmentParams{
			ID:            pgUUID(uuid.New()),
			TenantID:      pgUUID(tenantID),
			WalkthroughID: pgUUID(in.WalkthroughID),
			StorageKey:    in.StorageKey,
			ContentType:   in.ContentType,
			SizeBytes:     in.SizeBytes,
			Sha256Hash:    in.SHA256Hex,
			Annotations:   annotations,
			UploadedBy:    in.UploadedBy,
		}); err != nil {
			return fmt.Errorf("create attachment: %w", err)
		}

		// Recompute the hash over the new attachment set. The hashes
		// come back already sorted by SQL ORDER BY sha256_hash, so the
		// Go-side sort is defensive but free of complexity.
		hashes, err := q.ListWalkthroughAttachmentHashes(ctx, dbx.ListWalkthroughAttachmentHashesParams{
			TenantID:      pgUUID(tenantID),
			WalkthroughID: pgUUID(in.WalkthroughID),
		})
		if err != nil {
			return fmt.Errorf("list attachment hashes: %w", err)
		}
		var transcript string
		if row.Transcript != nil {
			transcript = *row.Transcript
		}
		createdAt := time.Time{}
		if row.CreatedAt.Valid {
			createdAt = row.CreatedAt.Time
		}
		newHash, err := computeHash(hashInputs{
			ControlID:        uuid.UUID(row.ControlID.Bytes),
			Narrative:        row.Narrative,
			Transcript:       transcript,
			CreatedBy:        row.CreatedBy,
			CreatedAt:        createdAt,
			AttachmentHashes: hashes,
		})
		if err != nil {
			return fmt.Errorf("recompute hash after attach: %w", err)
		}
		updated, err := q.UpdateWalkthroughHash(ctx, dbx.UpdateWalkthroughHashParams{
			TenantID:      pgUUID(tenantID),
			ID:            pgUUID(in.WalkthroughID),
			CanonicalHash: newHash,
		})
		if err != nil {
			if errors.Is(err, pgx.ErrNoRows) {
				// Race: another caller finalized between our SELECT
				// and our UPDATE. Surface 409.
				return ErrFinalized
			}
			return fmt.Errorf("update walkthrough hash: %w", err)
		}
		if err := writeLog(ctx, q, tenantID, updated.ID, "attachment_added", in.UploadedBy,
			map[string]any{
				"sha256":       in.SHA256Hex,
				"size_bytes":   in.SizeBytes,
				"content_type": in.ContentType,
				"storage_key":  in.StorageKey,
			}); err != nil {
			return err
		}
		out = walkthroughFromRow(updated)
		return nil
	})
	if err == nil && refused != nil {
		return Walkthrough{}, refused
	}
	return out, err
}

// Finalize flips status draft->finalized and stamps the as-finalized
// canonical_hash one final time. AC-3 (commitment time).
//
// Rejects with ErrFinalized when already finalized; rejects with
// ErrPeriodFrozen when the audit_period is frozen; rejects with
// ErrTampered (and logs tamper_detected) when the stored hash does not
// match the row's content.
func (s *Store) Finalize(ctx context.Context, id uuid.UUID, actor string) (Walkthrough, error) {
	if actor == "" {
		return Walkthrough{}, fmt.Errorf("walkthrough: actor required")
	}
	var out Walkthrough
	var refused error
	err := s.inTx(ctx, func(ctx context.Context, q *dbx.Queries, tenantID uuid.UUID) error {
		row, err := q.GetWalkthroughByIDForUpdate(ctx, dbx.GetWalkthroughByIDForUpdateParams{
			TenantID: pgUUID(tenantID),
			ID:       pgUUID(id),
		})
		if err != nil {
			if errors.Is(err, pgx.ErrNoRows) {
				return ErrNotFound
			}
			return fmt.Errorf("get walkthrough (finalize): %w", err)
		}
		if row.Status != string(StatusDraft) {
			return ErrFinalized
		}
		var periodPtr *uuid.UUID
		if row.AuditPeriodID.Valid {
			pid := uuid.UUID(row.AuditPeriodID.Bytes)
			periodPtr = &pid
		}
		if err := s.assertPeriodNotFrozen(ctx, q, tenantID, periodPtr); err != nil {
			if errors.Is(err, ErrPeriodFrozen) {
				_ = writeLog(ctx, q, tenantID, row.ID, "mutation_rejected_frozen", actor,
					map[string]any{"attempted_action": "walkthrough_finalized"})
			}
			return err
		}
		// Verify before writing: re-hashing a tampered row would erase
		// the evidence (#3184).
		if err := verifyStoredHash(ctx, q, tenantID, row); err != nil {
			return refuseTampered(err, &refused)
		}
		// Recompute the hash one last time so the stored value matches
		// the as-finalized content.
		hashes, err := q.ListWalkthroughAttachmentHashes(ctx, dbx.ListWalkthroughAttachmentHashesParams{
			TenantID:      pgUUID(tenantID),
			WalkthroughID: pgUUID(id),
		})
		if err != nil {
			return fmt.Errorf("list attachment hashes (finalize): %w", err)
		}
		var transcript string
		if row.Transcript != nil {
			transcript = *row.Transcript
		}
		createdAt := time.Time{}
		if row.CreatedAt.Valid {
			createdAt = row.CreatedAt.Time
		}
		finalHash, err := computeHash(hashInputs{
			ControlID:        uuid.UUID(row.ControlID.Bytes),
			Narrative:        row.Narrative,
			Transcript:       transcript,
			CreatedBy:        row.CreatedBy,
			CreatedAt:        createdAt,
			AttachmentHashes: hashes,
		})
		if err != nil {
			return fmt.Errorf("compute final hash: %w", err)
		}
		updated, err := q.FinalizeWalkthrough(ctx, dbx.FinalizeWalkthroughParams{
			TenantID:      pgUUID(tenantID),
			ID:            pgUUID(id),
			CanonicalHash: finalHash,
		})
		if err != nil {
			if errors.Is(err, pgx.ErrNoRows) {
				return ErrFinalized
			}
			return fmt.Errorf("finalize walkthrough: %w", err)
		}
		if err := writeLog(ctx, q, tenantID, updated.ID, "walkthrough_finalized", actor,
			map[string]any{
				"hash":          hex.EncodeToString(finalHash),
				"attachments_n": len(hashes),
			}); err != nil {
			return err
		}
		out = walkthroughFromRow(updated)
		// Hydrate attachments for the caller's response.
		atts, err := q.ListWalkthroughAttachments(ctx, dbx.ListWalkthroughAttachmentsParams{
			TenantID:      pgUUID(tenantID),
			WalkthroughID: pgUUID(id),
		})
		if err != nil {
			return fmt.Errorf("list attachments after finalize: %w", err)
		}
		out.Attachments = make([]Attachment, len(atts))
		for i, a := range atts {
			out.Attachments[i] = attachmentFromRow(a)
		}
		return nil
	})
	if err == nil && refused != nil {
		return Walkthrough{}, refused
	}
	return out, err
}

// ListAuditLog returns the lifecycle audit log entries for a walkthrough.
func (s *Store) ListAuditLog(ctx context.Context, id uuid.UUID) ([]dbx.WalkthroughAuditLog, error) {
	var out []dbx.WalkthroughAuditLog
	err := s.inTx(ctx, func(ctx context.Context, q *dbx.Queries, tenantID uuid.UUID) error {
		rows, err := q.ListWalkthroughAuditLog(ctx, dbx.ListWalkthroughAuditLogParams{
			TenantID:      pgUUID(tenantID),
			WalkthroughID: pgUUID(id),
		})
		if err != nil {
			return fmt.Errorf("list walkthrough log: %w", err)
		}
		out = rows
		return nil
	})
	return out, err
}

// assertPeriodNotFrozen looks up the referenced audit_periods row (if
// any) and returns ErrPeriodFrozen when status='frozen'. A nil period
// reference is a no-op (live walkthrough). An unknown period returns
// ErrNotFound.
func (s *Store) assertPeriodNotFrozen(ctx context.Context, q *dbx.Queries, tenantID uuid.UUID, periodID *uuid.UUID) error {
	if periodID == nil {
		return nil
	}
	row, err := q.GetAuditPeriodByID(ctx, dbx.GetAuditPeriodByIDParams{
		TenantID: pgUUID(tenantID),
		ID:       pgUUID(*periodID),
	})
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return ErrNotFound
		}
		return fmt.Errorf("get audit period (walkthrough): %w", err)
	}
	if row.Status == "frozen" {
		return ErrPeriodFrozen
	}
	return nil
}

// checkStoredHash loads the row's attachments and re-hashes the current
// content, comparing against the stored canonical_hash. A match, or a
// #3180 precision artifact, is not tampering. It returns the assembled
// walkthrough (with attachments), the recomputed hash and the verdict.
// Writes nothing; the callers decide how to log (Get is best-effort,
// the mutations fail closed).
func checkStoredHash(ctx context.Context, q *dbx.Queries, tenantID uuid.UUID, row dbx.Walkthrough) (wt Walkthrough, recomputed []byte, tampered bool, err error) {
	wt = walkthroughFromRow(row)
	atts, err := q.ListWalkthroughAttachments(ctx, dbx.ListWalkthroughAttachmentsParams{
		TenantID:      pgUUID(tenantID),
		WalkthroughID: row.ID,
	})
	if err != nil {
		return wt, nil, false, fmt.Errorf("list attachments: %w", err)
	}
	wt.Attachments = make([]Attachment, len(atts))
	for i, a := range atts {
		wt.Attachments[i] = attachmentFromRow(a)
	}
	recomputed, err = computeHash(hashInputs{
		ControlID:        wt.ControlID,
		Narrative:        wt.Narrative,
		Transcript:       wt.Transcript,
		CreatedBy:        wt.CreatedBy,
		CreatedAt:        wt.CreatedAt,
		AttachmentHashes: sortedHashes(wt.Attachments),
	})
	if err != nil {
		return wt, nil, false, fmt.Errorf("recompute hash: %w", err)
	}
	tampered = !hashEqual(recomputed, wt.CanonicalHash) && !precisionArtifact(wt, wt.CanonicalHash)
	return wt, recomputed, tampered, nil
}

// logTamper writes the tamper_detected audit row.
func logTamper(ctx context.Context, q *dbx.Queries, tenantID uuid.UUID, id pgtype.UUID, stored, recomputed []byte) error {
	return writeLog(ctx, q, tenantID, id, "tamper_detected", "system",
		map[string]any{
			"stored_hash":     hex.EncodeToString(stored),
			"recomputed_hash": hex.EncodeToString(recomputed),
		})
}

// logTamperBestEffort writes the tamper_detected row inside a savepoint
// and swallows any failure, rolling back to the savepoint so the
// enclosing transaction stays usable and can still commit.
func logTamperBestEffort(ctx context.Context, tx pgx.Tx, tenantID uuid.UUID, id pgtype.UUID, stored, recomputed []byte) {
	// pgx.BeginFunc on a pgx.Tx opens a SAVEPOINT, releases it on nil and
	// rolls back to it on error.
	err := pgx.BeginFunc(ctx, tx, func(sp pgx.Tx) error {
		return logTamper(ctx, dbx.New(sp), tenantID, id, stored, recomputed)
	})
	if err != nil {
		slog.WarnContext(ctx, "walkthrough: tamper_detected log write failed",
			"walkthrough_id", uuid.UUID(id.Bytes).String(), "err", err)
	}
}

// verifyStoredHash is the mutation paths' gate: on a real mismatch it
// writes the tamper_detected row and returns ErrTampered (failing
// closed, unlike Get). The caller must commit the transaction on
// ErrTampered so the log row persists (see refuseTampered). The row must
// have been read with GetWalkthroughByIDForUpdate so no concurrent
// mutation can re-stamp the hash between the row and attachment reads.
func verifyStoredHash(ctx context.Context, q *dbx.Queries, tenantID uuid.UUID, row dbx.Walkthrough) error {
	wt, recomputed, tampered, err := checkStoredHash(ctx, q, tenantID, row)
	if err != nil {
		return err
	}
	if !tampered {
		return nil
	}
	if err := logTamper(ctx, q, tenantID, row.ID, wt.CanonicalHash, recomputed); err != nil {
		return err
	}
	return ErrTampered
}

// refuseTampered lets a mutation's transaction commit when verification
// failed with ErrTampered (so the tamper_detected row is kept) and
// records the error for the caller to return after the commit.
func refuseTampered(err error, refused *error) error {
	if errors.Is(err, ErrTampered) {
		*refused = err
		return nil
	}
	return err
}

// ----- hash -----
//
// hashInputs is the canonical-JSON shape committed to by the walkthrough's
// canonical_hash. ADR 0003 principles:
//   - Content-only inputs. No random salt, no wall-clock other than the
//     immutable created_at (the row's authorship moment).
//   - Stable key order via the wire-shape struct (encoding/json emits in
//     struct declaration order).
//   - Sorted attachment_hashes so any add/remove invalidates the hash but
//     reorderings do not.

type hashInputs struct {
	ControlID        uuid.UUID
	Narrative        string
	Transcript       string
	CreatedBy        string
	CreatedAt        time.Time
	AttachmentHashes []string
}

// computeHash returns the slice-027 walkthrough content commitment. The
// wire shape is identical between the Go writer and any future verifier
// reimplementation (Python / TS); the canonical-JSON contract is the
// declared key order + RFC-3339 timestamp + sorted-by-string attachment
// hashes.
func computeHash(in hashInputs) ([]byte, error) {
	type wire struct {
		ControlID        string   `json:"control_id"`
		Narrative        string   `json:"narrative"`
		Transcript       string   `json:"transcript"`
		CreatedBy        string   `json:"created_by"`
		CreatedAt        string   `json:"created_at"`
		AttachmentHashes []string `json:"attachment_hashes"`
	}
	hashes := append([]string(nil), in.AttachmentHashes...)
	sort.Strings(hashes)
	w := wire{
		ControlID:  in.ControlID.String(),
		Narrative:  in.Narrative,
		Transcript: in.Transcript,
		CreatedBy:  in.CreatedBy,
		// Render CreatedAt in UTC with nanosecond precision so two
		// freezes of the same row produce identical bytes. The
		// timestamp is part of the content commitment because it pins
		// the authoring moment -- changing the author or the moment
		// changes the content.
		CreatedAt:        in.CreatedAt.UTC().Format(time.RFC3339Nano),
		AttachmentHashes: hashes,
	}
	buf, err := json.Marshal(w)
	if err != nil {
		return nil, err
	}
	sum := sha256.Sum256(buf)
	return sum[:], nil
}

// precisionArtifact reports whether stored was hashed over a created_at
// with sub-microsecond digits that timestamptz later truncated. Rows
// created on a nanosecond clock before Create truncated its clock carry
// such a hash; Get recomputes over the microsecond value and would
// otherwise report them as tampered (#3180). Read-time only: nothing is
// rewritten. Any content difference still fails every candidate.
func precisionArtifact(wt Walkthrough, stored []byte) bool {
	atts := sortedHashes(wt.Attachments)
	for ns := time.Duration(1); ns < time.Microsecond; ns++ {
		h, err := computeHash(hashInputs{
			ControlID:        wt.ControlID,
			Narrative:        wt.Narrative,
			Transcript:       wt.Transcript,
			CreatedBy:        wt.CreatedBy,
			CreatedAt:        wt.CreatedAt.Add(ns),
			AttachmentHashes: atts,
		})
		if err == nil && hashEqual(h, stored) {
			return true
		}
	}
	return false
}

func sortedHashes(atts []Attachment) []string {
	out := make([]string, len(atts))
	for i, a := range atts {
		out[i] = a.SHA256Hex
	}
	sort.Strings(out)
	return out
}

func hashEqual(a, b []byte) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}

// ----- audit log -----

func writeLog(ctx context.Context, q *dbx.Queries, tenantID uuid.UUID, walkthroughID pgtype.UUID, action, actor string, detail map[string]any) error {
	var detailJSON []byte
	if detail != nil {
		b, err := json.Marshal(detail)
		if err != nil {
			return fmt.Errorf("marshal log detail: %w", err)
		}
		detailJSON = b
	} else {
		detailJSON = []byte(`{}`)
	}
	auditID := uuid.New()
	_, err := q.WriteWalkthroughAuditLog(ctx, dbx.WriteWalkthroughAuditLogParams{
		ID:            pgUUID(auditID),
		TenantID:      pgUUID(tenantID),
		WalkthroughID: walkthroughID,
		Action:        action,
		Actor:         actor,
		Detail:        detailJSON,
	})
	if err != nil {
		return fmt.Errorf("write walkthrough log: %w", err)
	}
	// Slice 126: fan out to the external sink.
	wtID := ""
	if walkthroughID.Valid {
		wtID = uuid.UUID(walkthroughID.Bytes).String()
	}
	sink.EmitDefault(ctx, unifiedlog.Entry{
		OccurredAt:    time.Now().UTC(),
		ActorID:       actor,
		TenantID:      tenantID,
		Kind:          unifiedlog.KindWalkthrough,
		TargetType:    "walkthrough",
		TargetID:      wtID,
		Action:        action,
		RowID:         auditID,
		SubjectModule: unifiedlog.SubjectModuleCore,
		PayloadJSON:   detailJSON,
	})
	return nil
}

// ----- tx plumbing -----

func (s *Store) inTx(ctx context.Context, fn func(context.Context, *dbx.Queries, uuid.UUID) error) error {
	return s.inTxOpts(ctx, pgx.TxOptions{}, fn)
}

// inTxOpts is inTx with explicit transaction options (Get uses
// REPEATABLE READ so its two reads share one snapshot).
func (s *Store) inTxOpts(ctx context.Context, opts pgx.TxOptions, fn func(context.Context, *dbx.Queries, uuid.UUID) error) error {
	return s.inTxWithTx(ctx, opts, func(ctx context.Context, _ pgx.Tx, q *dbx.Queries, tenantID uuid.UUID) error {
		return fn(ctx, q, tenantID)
	})
}

// inTxWithTx is inTxOpts that also hands fn the pgx.Tx, for callers that
// need a savepoint (Get's best-effort tamper log).
func (s *Store) inTxWithTx(ctx context.Context, opts pgx.TxOptions, fn func(context.Context, pgx.Tx, *dbx.Queries, uuid.UUID) error) error {
	tenantStr, err := tenancy.TenantFromContext(ctx)
	if err != nil {
		return err
	}
	tenantID, err := uuid.Parse(tenantStr)
	if err != nil {
		return fmt.Errorf("walkthrough: parse tenant id: %w", err)
	}
	tx, err := s.pool.BeginTx(ctx, opts)
	if err != nil {
		return fmt.Errorf("walkthrough: begin tx: %w", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	if err := tenancy.ApplyTenant(ctx, tx); err != nil {
		return err
	}
	q := dbx.New(tx)
	if err := fn(ctx, tx, q, tenantID); err != nil {
		return err
	}
	if err := tx.Commit(ctx); err != nil {
		return fmt.Errorf("walkthrough: commit: %w", err)
	}
	return nil
}

// ----- row converters / helpers -----

func walkthroughFromRow(r dbx.Walkthrough) Walkthrough {
	w := Walkthrough{
		ID:        uuid.UUID(r.ID.Bytes),
		TenantID:  uuid.UUID(r.TenantID.Bytes),
		ControlID: uuid.UUID(r.ControlID.Bytes),
		Narrative: r.Narrative,
		Status:    Status(r.Status),
		CreatedBy: r.CreatedBy,
	}
	if r.AuditPeriodID.Valid {
		p := uuid.UUID(r.AuditPeriodID.Bytes)
		w.AuditPeriodID = &p
	}
	if r.Transcript != nil {
		w.Transcript = *r.Transcript
	}
	if len(r.CanonicalHash) > 0 {
		w.CanonicalHash = append([]byte(nil), r.CanonicalHash...)
	}
	if r.CreatedAt.Valid {
		w.CreatedAt = r.CreatedAt.Time
	}
	if r.UpdatedAt.Valid {
		w.UpdatedAt = r.UpdatedAt.Time
	}
	return w
}

func attachmentFromRow(r dbx.WalkthroughAttachment) Attachment {
	a := Attachment{
		ID:             uuid.UUID(r.ID.Bytes),
		TenantID:       uuid.UUID(r.TenantID.Bytes),
		WalkthroughID:  uuid.UUID(r.WalkthroughID.Bytes),
		StorageKey:     r.StorageKey,
		ContentType:    r.ContentType,
		SizeBytes:      r.SizeBytes,
		SHA256Hex:      r.Sha256Hash,
		AnnotationsRaw: append([]byte(nil), r.Annotations...),
		UploadedBy:     r.UploadedBy,
	}
	if r.UploadedAt.Valid {
		a.UploadedAt = r.UploadedAt.Time
	}
	return a
}

func pgUUID(u uuid.UUID) pgtype.UUID {
	return pgtype.UUID{Bytes: u, Valid: true}
}

func pgUUIDPtr(p *uuid.UUID) pgtype.UUID {
	if p == nil {
		return pgtype.UUID{}
	}
	return pgtype.UUID{Bytes: *p, Valid: true}
}

func pgTimestamptz(t time.Time) pgtype.Timestamptz {
	if t.IsZero() {
		return pgtype.Timestamptz{}
	}
	return pgtype.Timestamptz{Time: t.UTC(), Valid: true}
}

func nullableString(s string) *string {
	if s == "" {
		return nil
	}
	v := s
	return &v
}

func uuidPtrString(p *uuid.UUID) string {
	if p == nil {
		return ""
	}
	return p.String()
}
