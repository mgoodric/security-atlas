package controlimport

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/mgoodric/security-atlas/internal/control"
)

// #1783: approve-clear approves several clear rows of a batch in one action.
// A clear row is pending, with a top candidate that is crosswalk-derived and
// reaches all of the row's tested criteria. #3319: the person answers per row
// how well that candidate fits, so the action takes one answer per row and
// approves only the answered rows. There is no answer for "all of them".
// Each row goes through ApproveRow in its own transaction, so it gets the
// same approver check, control creation, duplicate handling and audit row as
// a single approval, and a collision on one row never rolls back another's
// control. The batch row is locked NOWAIT for the whole run: a second
// approve-clear of the batch is refused at once (ErrApproveClearRunning)
// rather than holding a connection while it waits. A concurrent single
// approval of a row is serialised by the row lock and counted here as
// skipped. Each audit row carries reason BulkAuditReason.

// ErrApproveClearRunning is an approve-clear of a batch another
// approve-clear is still running on.
var ErrApproveClearRunning = errors.New("controlimport: approve-clear already running for this batch")

// BulkAuditReason is the reason on the audit row of every decision an
// approve-clear makes.
const BulkAuditReason = "approve-clear"

// pgLockNotAvailable is SQLSTATE 55P03, raised by FOR UPDATE NOWAIT when the
// row is locked.
const pgLockNotAvailable = "55P03"

// MaxClearAnswers caps the answers of one approve-clear. A body of that many,
// each with a full note, fits the API's size limit.
const MaxClearAnswers = 1000

// ApproveClearInput approves the answered clear rows of one batch.
type ApproveClearInput struct {
	BatchID string
	// Approver is the users(id) of the person approving, as for ApproveRow.
	Approver string
	Answers  []ClearAnswer
}

// ClearAnswer is what the approver said about one clear row: the anchor they
// were shown (SCFID, the row's top candidate) and how well it fits.
type ClearAnswer struct {
	RowID         string `json:"row_id"`
	SCFID         string `json:"scf_id"`
	AnchorFit     string `json:"anchor_fit"`
	AnchorFitNote string `json:"anchor_fit_note,omitempty"`
}

// validate refuses the whole request before anything is approved, and writes
// each row_id in its canonical form (uuid.Parse also takes urn:, braced and
// unhyphenated forms).
func (in ApproveClearInput) validate() error {
	if len(in.Answers) == 0 {
		return fmt.Errorf("%w: answers is required: for each row to approve, its row_id, the scf_id shown and anchor_fit (exact, or partial with anchor_fit_note)", ErrInvalidApproval)
	}
	if len(in.Answers) > MaxClearAnswers {
		return fmt.Errorf("%w: at most %d answers in one request; send the rest in another", ErrInvalidApproval, MaxClearAnswers)
	}
	seen := make(map[string]bool, len(in.Answers))
	for i, a := range in.Answers {
		parsed, err := uuid.Parse(a.RowID)
		if err != nil || strings.TrimSpace(a.SCFID) == "" {
			return fmt.Errorf("%w: every answer needs a row_id and the scf_id shown", ErrInvalidApproval)
		}
		id := parsed.String()
		in.Answers[i].RowID = id
		if seen[id] {
			return fmt.Errorf("%w: row %s is answered twice", ErrInvalidApproval, a.RowID)
		}
		seen[id] = true
		if _, err := control.StatedFit(a.AnchorFit, a.AnchorFitNote); err != nil {
			return fmt.Errorf("%w (row %s)", invalidFit(err), a.RowID)
		}
	}
	return nil
}

// ApproveClearSkip is an answered row that was not approved, with why. It
// stays as it was: pending, or decided by someone else meanwhile.
type ApproveClearSkip struct {
	RowID      string `json:"row_id"`
	RowNumber  int    `json:"row_number"`
	ExternalID string `json:"external_id"`
	Reason     string `json:"reason"`
}

// ApproveClearResult reports an approve-clear. Qualifying counts the batch's
// clear rows when it ran. Approved and Duplicates are the rows' recorded
// decisions; Skipped are answered rows left as they were. Every row with no
// answer is untouched and not listed.
type ApproveClearResult struct {
	BatchID       string             `json:"batch_id"`
	Qualifying    int                `json:"qualifying"`
	ApprovedCount int                `json:"approved_count"`
	Approved      []RowDecision      `json:"approved"`
	Duplicates    []RowDecision      `json:"duplicates"`
	Skipped       []ApproveClearSkip `json:"skipped"`
}

// clearRow is a pending row that qualifies for approve-clear.
type clearRow struct {
	ID         string
	RowNumber  int
	ExternalID string
	SCFID      string
}

// ApproveClear approves each answered clear row with the anchor and fit of
// its answer. An invalid answer refuses the whole request with nothing
// approved. A row that is no longer clear, whose top candidate is no longer
// the anchor answered about, or that fails for its own reason (bundle ID
// taken, decided meanwhile, anchor not in the release, an invalid bundle) is
// skipped and stays as it was; any other error stops the run and is returned,
// with the rows already approved left approved.
func (s *Store) ApproveClear(ctx context.Context, in ApproveClearInput) (ApproveClearResult, error) {
	if strings.TrimSpace(in.Approver) == "" {
		return ApproveClearResult{}, ErrApproverRequired
	}
	if _, err := uuid.Parse(in.BatchID); err != nil {
		return ApproveClearResult{}, ErrBatchNotFound
	}
	in.Answers = slices.Clone(in.Answers)
	if err := in.validate(); err != nil {
		return ApproveClearResult{}, err
	}
	out := ApproveClearResult{
		BatchID:    in.BatchID,
		Approved:   []RowDecision{},
		Duplicates: []RowDecision{},
		Skipped:    []ApproveClearSkip{},
	}
	err := s.inTx(ctx, func(ctx context.Context, tx pgx.Tx, _ string) error {
		var id string
		err := tx.QueryRow(ctx, `
			SELECT id::text FROM control_import_batches WHERE id = $1::uuid FOR UPDATE NOWAIT
		`, in.BatchID).Scan(&id)
		if errors.Is(err, pgx.ErrNoRows) {
			return ErrBatchNotFound
		}
		var pgErr *pgconn.PgError
		if errors.As(err, &pgErr) && pgErr.Code == pgLockNotAvailable {
			return ErrApproveClearRunning
		}
		if err != nil {
			return fmt.Errorf("controlimport: lock batch: %w", err)
		}
		rows, err := clearRows(ctx, tx, in.BatchID)
		if err != nil {
			return err
		}
		out.Qualifying = len(rows)
		qualifying := make(map[string]clearRow, len(rows))
		for _, r := range rows {
			qualifying[r.ID] = r
		}
		// Each approval runs in its own transaction, on another connection.
		// It never touches the batch row, so the lock held here cannot
		// block it.
		for _, a := range in.Answers {
			rowID := a.RowID
			r, ok := qualifying[rowID]
			if !ok {
				skip, err := notClearSkip(ctx, tx, in.BatchID, rowID)
				if err != nil {
					return err
				}
				out.Skipped = append(out.Skipped, skip)
				continue
			}
			skip := func(reason string) {
				out.Skipped = append(out.Skipped, ApproveClearSkip{
					RowID: r.ID, RowNumber: r.RowNumber, ExternalID: r.ExternalID, Reason: reason,
				})
			}
			scfID := strings.TrimSpace(a.SCFID)
			if scfID != r.SCFID {
				skip(fmt.Sprintf("the top candidate is now %s, not %s; answer the row again", r.SCFID, scfID))
				continue
			}
			d, err := s.ApproveRow(ctx, ApproveRowInput{
				BatchID: in.BatchID, RowID: r.ID, Approver: in.Approver, SCFID: scfID,
				AnchorFit: a.AnchorFit, AnchorFitNote: a.AnchorFitNote,
				auditReason: BulkAuditReason,
			})
			switch {
			case err == nil && d.Status == RowStatusDuplicate:
				out.Duplicates = append(out.Duplicates, d)
			case err == nil:
				out.Approved = append(out.Approved, d)
			case errors.Is(err, ErrRowDecided), errors.Is(err, ErrRowNotFound),
				errors.Is(err, ErrBundleIDTaken), errors.Is(err, ErrAnchorNotInRelease),
				errors.Is(err, ErrNoBatchRelease), errors.Is(err, ErrInvalidApproval):
				skip(strings.TrimPrefix(err.Error(), "controlimport: "))
			default:
				return err
			}
		}
		return nil
	})
	out.ApprovedCount = len(out.Approved)
	if err != nil {
		return out, err
	}
	return out, nil
}

// notClearSkip explains an answered row that is not a pending clear row.
func notClearSkip(ctx context.Context, tx pgx.Tx, batchID, rowID string) (ApproveClearSkip, error) {
	skip := ApproveClearSkip{RowID: rowID, Reason: "the batch has no such row"}
	var status string
	err := tx.QueryRow(ctx, `
		SELECT row_number, org_control_id, status FROM control_import_rows
		WHERE id = $1::uuid AND batch_id = $2::uuid
	`, rowID, batchID).Scan(&skip.RowNumber, &skip.ExternalID, &status)
	if errors.Is(err, pgx.ErrNoRows) {
		return skip, nil
	}
	if err != nil {
		return skip, fmt.Errorf("controlimport: read answered row: %w", err)
	}
	if status == RowStatusPending {
		skip.Reason = "the row is no longer clear: review it on its own"
	} else {
		skip.Reason = fmt.Sprintf("%s (status %s)", strings.TrimPrefix(ErrRowDecided.Error(), "controlimport: "), status)
	}
	return skip, nil
}

// clearRows reads the batch's pending rows that have tested criteria and
// whose rank-1 candidate is crosswalk-derived and reaches every one of them,
// in row order.
func clearRows(ctx context.Context, tx pgx.Tx, batchID string) ([]clearRow, error) {
	rows, err := tx.Query(ctx, `
		SELECT r.id::text, r.row_number, r.org_control_id, c.scf_id
		FROM control_import_rows r
		JOIN control_import_candidates c ON c.row_id = r.id AND c.rank = 1
		WHERE r.batch_id = $1::uuid
		  AND r.status = 'pending'
		  AND c.source = 'crosswalk'
		  AND jsonb_array_length(r.tested_under) > 0
		  AND NOT EXISTS (
		      SELECT 1 FROM jsonb_array_elements(r.tested_under) t
		      WHERE NOT EXISTS (
		          SELECT 1 FROM jsonb_array_elements(c.reaches) x
		          WHERE x->>'requirement_id' = t->>'requirement_id'))
		ORDER BY r.row_number
	`, batchID)
	if err != nil {
		return nil, fmt.Errorf("controlimport: read clear rows: %w", err)
	}
	defer rows.Close()
	var out []clearRow
	for rows.Next() {
		var r clearRow
		if err := rows.Scan(&r.ID, &r.RowNumber, &r.ExternalID, &r.SCFID); err != nil {
			return nil, fmt.Errorf("controlimport: scan clear row: %w", err)
		}
		out = append(out, r)
	}
	return out, rows.Err()
}
