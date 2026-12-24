package boardnarrative

// #3440 — the read and reject halves of the narrative page. The page loads the
// stored sections instead of regenerating them (regeneration removes an
// approval), and a reject removes an unapproved draft. The draft text stays in
// the append-only ai_generations ledger.

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/mgoodric/security-atlas/internal/db/dbx"
	"github.com/mgoodric/security-atlas/internal/llm"
)

var (
	// ErrSectionApproved refuses a reject of an approved section.
	ErrSectionApproved = errors.New("boardnarrative: section is approved")
	// ErrNoGeneration refuses a reject whose draft text is not in the
	// ai_generations ledger: deleting it would lose the only copy.
	ErrNoGeneration = errors.New("boardnarrative: no generation record holds this draft")
)

// ErrSectionChanged refuses a reject of a section whose content is no longer
// what the caller read.
var ErrSectionChanged = errors.New("boardnarrative: section changed since it was read")

// ContentHash identifies what a reader saw of a stored section: SHA-256 over
// the draft, the final text and the stored citations JSON.
func ContentHash(draft, finalText string, citations []byte) string {
	// Marshalling strings cannot fail; the array keeps the parts apart.
	b, _ := json.Marshal([]string{draft, finalText, string(citations)})
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:])
}

// SectionRecord is one stored section as the page reads it.
type SectionRecord struct {
	RecordID      string     `json:"record_id"`
	Section       SectionKey `json:"section"`
	PeriodEnd     string     `json:"period_end"`
	Draft         string     `json:"draft,omitempty"`
	FinalText     string     `json:"final_text"`
	Citations     []Citation `json:"citations"`
	HumanApproved bool       `json:"human_approved"`
	HumanApprover string     `json:"human_approver,omitempty"`
	ModelName     string     `json:"model_name"`
	ModelVersion  string     `json:"model_version"`
	ModelProvider string     `json:"model_provider"`
	CloudRouted   bool       `json:"cloud_routed"`
	UpdatedAt     time.Time  `json:"updated_at"`
	ContentHash   string     `json:"content_hash,omitempty"`
}

// Sections returns the period's stored sections in canonical order. With
// approvedOnly, unapproved sections are left out, and neither the model draft
// nor the content hash (which covers it) is returned: that caller cannot
// approve or reject.
func (s *Store) Sections(ctx context.Context, periodEnd string, approvedOnly bool) ([]SectionRecord, error) {
	out := []SectionRecord{}
	err := s.inTx(ctx, func(ctx context.Context, _ pgx.Tx, q *dbx.Queries, tenantID uuid.UUID) error {
		rows, err := q.ListBoardNarrativeSections(ctx, dbx.ListBoardNarrativeSectionsParams{
			TenantID:     pgUUID(tenantID),
			PeriodEnd:    periodEnd,
			ApprovedOnly: approvedOnly,
		})
		if err != nil {
			return fmt.Errorf("boardnarrative: list sections: %w", err)
		}
		for _, row := range rows {
			approved := approvedFromRow(row)
			r := SectionRecord{
				RecordID:      approved.RecordID,
				Section:       approved.Section,
				PeriodEnd:     row.PeriodEnd,
				FinalText:     approved.FinalText,
				HumanApproved: approved.HumanApproved,
				HumanApprover: approved.HumanApprover,
				ModelName:     row.ModelName,
				ModelVersion:  row.ModelVersion,
				ModelProvider: row.ModelProvider,
				CloudRouted:   isCloudProvider(row.ModelProvider),
				UpdatedAt:     row.UpdatedAt.Time,
			}
			if err := json.Unmarshal(row.Citations, &r.Citations); err != nil {
				return fmt.Errorf("boardnarrative: decode citations: %w", err)
			}
			if !approvedOnly {
				r.Draft = row.RawDraft
				r.ContentHash = ContentHash(row.RawDraft, row.FinalText, row.Citations)
			}
			out = append(out, r)
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	slices.SortStableFunc(out, func(a, b SectionRecord) int {
		return sectionOrder(a.Section) - sectionOrder(b.Section)
	})
	return out, nil
}

// Reject deletes an unapproved draft and records who did it, in one
// transaction. The row is locked before its state is checked. contentHash is
// what the caller read; a section that has changed since is kept. The audit row
// names the section, the period and the generation the draft came from.
func (s *Store) Reject(ctx context.Context, recordID uuid.UUID, contentHash, actor string) error {
	return s.inTx(ctx, func(ctx context.Context, _ pgx.Tx, q *dbx.Queries, tenantID uuid.UUID) error {
		row, err := q.LockBoardNarrativeSection(ctx, dbx.LockBoardNarrativeSectionParams{
			TenantID: pgUUID(tenantID), ID: pgUUID(recordID),
		})
		if errors.Is(err, pgx.ErrNoRows) {
			return ErrRecordNotFound
		}
		if err != nil {
			return fmt.Errorf("boardnarrative: read section: %w", err)
		}
		if row.HumanApproved {
			return ErrSectionApproved
		}
		if ContentHash(row.RawDraft, row.FinalText, row.Citations) != contentHash {
			return ErrSectionChanged
		}

		generation, err := q.FindBoardNarrativeGeneration(ctx, dbx.FindBoardNarrativeGenerationParams{
			TenantID:       pgUUID(tenantID),
			Surface:        string(llm.SurfaceBoardNarrative),
			SurfaceSubject: row.PeriodEnd + ":" + row.SectionKey,
			RawDraft:       row.RawDraft,
		})
		if errors.Is(err, pgx.ErrNoRows) {
			return ErrNoGeneration
		}
		if err != nil {
			return fmt.Errorf("boardnarrative: find generation: %w", err)
		}

		if err := q.InsertBoardNarrativeRejectAudit(ctx, dbx.InsertBoardNarrativeRejectAuditParams{
			TenantID:   pgUUID(tenantID),
			UserID:     actor,
			Action:     ActionReject,
			ResourceID: recordID.String(),
			Reason: fmt.Sprintf("section %s, period %s, generation %s",
				row.SectionKey, row.PeriodEnd, uuid.UUID(generation.Bytes)),
		}); err != nil {
			return fmt.Errorf("boardnarrative: audit reject: %w", err)
		}
		if err := q.DeleteBoardNarrativeSection(ctx, dbx.DeleteBoardNarrativeSectionParams{
			TenantID: pgUUID(tenantID), ID: pgUUID(recordID),
		}); err != nil {
			return fmt.Errorf("boardnarrative: delete draft: %w", err)
		}
		return nil
	})
}

// ActionReject is the audit-log action a rejected draft is recorded under.
const ActionReject = "board_narrative.reject"
