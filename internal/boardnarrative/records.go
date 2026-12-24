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
	ContentHash   string     `json:"content_hash"`
}

// Sections returns the period's stored sections in canonical order. With
// approvedOnly, unapproved sections are left out and no model draft is
// returned: a draft is not shown to anyone who cannot approve it.
func (s *Store) Sections(ctx context.Context, periodEnd string, approvedOnly bool) ([]SectionRecord, error) {
	out := []SectionRecord{}
	err := s.inTx(ctx, func(ctx context.Context, tx pgx.Tx, _ *dbx.Queries, tenantID uuid.UUID) error {
		rows, err := tx.Query(ctx, `
			SELECT id::text, section_key, period_end, raw_draft, final_text, citations,
			       human_approved, COALESCE(human_approver, ''),
			       model_name, model_version, model_provider, updated_at
			FROM board_narrative_sections
			WHERE tenant_id = $1 AND period_end = $2 AND (human_approved OR NOT $3)`,
			pgUUID(tenantID), periodEnd, approvedOnly)
		if err != nil {
			return fmt.Errorf("boardnarrative: list sections: %w", err)
		}
		defer rows.Close()
		for rows.Next() {
			var r SectionRecord
			var key string
			var citations []byte
			if err := rows.Scan(&r.RecordID, &key, &r.PeriodEnd, &r.Draft, &r.FinalText, &citations,
				&r.HumanApproved, &r.HumanApprover,
				&r.ModelName, &r.ModelVersion, &r.ModelProvider, &r.UpdatedAt); err != nil {
				return fmt.Errorf("boardnarrative: scan section: %w", err)
			}
			if err := json.Unmarshal(citations, &r.Citations); err != nil {
				return fmt.Errorf("boardnarrative: decode citations: %w", err)
			}
			r.Section = SectionKey(key)
			r.ContentHash = ContentHash(r.Draft, r.FinalText, citations)
			r.CloudRouted = isCloudProvider(r.ModelProvider)
			if approvedOnly {
				r.Draft = ""
			}
			out = append(out, r)
		}
		return rows.Err()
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
	return s.inTx(ctx, func(ctx context.Context, tx pgx.Tx, _ *dbx.Queries, tenantID uuid.UUID) error {
		var section, periodEnd, draft, finalText string
		var citations []byte
		var approved bool
		err := tx.QueryRow(ctx, `
			SELECT section_key, period_end, raw_draft, final_text, citations, human_approved
			FROM board_narrative_sections
			WHERE tenant_id = $1 AND id = $2
			FOR UPDATE`, pgUUID(tenantID), pgUUID(recordID)).Scan(&section, &periodEnd, &draft, &finalText, &citations, &approved)
		if errors.Is(err, pgx.ErrNoRows) {
			return ErrRecordNotFound
		}
		if err != nil {
			return fmt.Errorf("boardnarrative: read section: %w", err)
		}
		if approved {
			return ErrSectionApproved
		}
		if ContentHash(draft, finalText, citations) != contentHash {
			return ErrSectionChanged
		}

		var generationID string
		err = tx.QueryRow(ctx, `
			SELECT id::text FROM ai_generations
			WHERE tenant_id = $1 AND surface = $2 AND surface_subject = $3 AND raw_draft = $4
			ORDER BY created_at DESC, id DESC
			LIMIT 1`,
			pgUUID(tenantID), string(llm.SurfaceBoardNarrative), periodEnd+":"+section, draft).Scan(&generationID)
		if errors.Is(err, pgx.ErrNoRows) {
			return ErrNoGeneration
		}
		if err != nil {
			return fmt.Errorf("boardnarrative: find generation: %w", err)
		}

		reason := fmt.Sprintf("section %s, period %s, generation %s", section, periodEnd, generationID)
		if _, err := tx.Exec(ctx, `
			INSERT INTO decision_audit_log
				(tenant_id, user_id, action, resource_type, resource_id, result, reason, subject_module)
			VALUES ($1, $2, $3, 'board_narrative_section', $4, 'allow', $5, 'core')`,
			pgUUID(tenantID), actor, ActionReject, recordID.String(), reason); err != nil {
			return fmt.Errorf("boardnarrative: audit reject: %w", err)
		}
		if _, err := tx.Exec(ctx,
			`DELETE FROM board_narrative_sections WHERE tenant_id = $1 AND id = $2`,
			pgUUID(tenantID), pgUUID(recordID)); err != nil {
			return fmt.Errorf("boardnarrative: delete draft: %w", err)
		}
		return nil
	})
}

// ActionReject is the audit-log action a rejected draft is recorded under.
const ActionReject = "board_narrative.reject"
