// An answer's approval covers the content the approver saw. A save that
// changes it withdraws the approval; a save that repeats it writes nothing.
package questionnaire

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/mgoodric/security-atlas/internal/approvalreset"
	"github.com/mgoodric/security-atlas/internal/db/dbx"
)

// ErrUnapprovedDraft refuses a library copy of an AI draft no human approved.
var ErrUnapprovedDraft = errors.New("questionnaire: AI draft is not approved")

// lockQuestion row-locks the question, so that writers of its one answer
// take turns even before that answer exists. An absent question is left to
// the write to refuse.
func lockQuestion(ctx context.Context, tx pgx.Tx, tenantID, questionID string) error {
	if _, err := tx.Exec(ctx, `
		SELECT 1 FROM questionnaire_questions
		WHERE tenant_id = $1 AND id = $2
		FOR NO KEY UPDATE
	`, pgUUID(tenantID), pgUUID(questionID)); err != nil {
		return fmt.Errorf("questionnaire: lock question: %w", err)
	}
	return nil
}

// lockApprovedAnswer row-locks the question's answer and returns it when it
// is approved, else nil.
func lockApprovedAnswer(ctx context.Context, tx pgx.Tx, tenantID, questionID string) (*dbx.QuestionnaireAnswer, error) {
	var (
		id       string
		approved bool
	)
	err := tx.QueryRow(ctx, `
		SELECT id::text, human_approved FROM questionnaire_answers
		WHERE tenant_id = $1 AND question_id = $2
		FOR UPDATE
	`, pgUUID(tenantID), pgUUID(questionID)).Scan(&id, &approved)
	if errors.Is(err, pgx.ErrNoRows) || (err == nil && !approved) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("questionnaire: lock answer: %w", err)
	}
	row, err := dbx.New(tx).GetQuestionnaireAnswerByID(ctx, dbx.GetQuestionnaireAnswerByIDParams{
		TenantID: pgUUID(tenantID), ID: pgUUID(id),
	})
	if err != nil {
		return nil, fmt.Errorf("questionnaire: read approved answer: %w", err)
	}
	return &row, nil
}

// sameAnswer reports whether p repeats the stored answer. Citations compare
// as a set of type and id; titles are the server's. A stored AI-draft
// citation ({kind, id}) has no type: PATCH cannot express one, so its
// absence from p is not a change.
func sameAnswer(row dbx.QuestionnaireAnswer, p AnswerParams) (bool, error) {
	if row.AnswerValue != p.AnswerValue || row.Narrative != p.Narrative {
		return false, nil
	}
	var stored []Citation
	if len(row.Citations) > 0 {
		if err := json.Unmarshal(row.Citations, &stored); err != nil {
			return false, fmt.Errorf("questionnaire: read stored citations: %w", err)
		}
	}
	return slices.Equal(citationKeys(stored), citationKeys(p.Citations)), nil
}

func citationKeys(cites []Citation) []string {
	keys := make([]string, 0, len(cites))
	for _, c := range cites {
		if c.Type != "" {
			keys = append(keys, c.Type+"/"+c.ID)
		}
	}
	slices.Sort(keys)
	return slices.Compact(keys)
}

// withdrawApproval clears the approval on one answer, records it, and
// returns the row as it now stands. prior is the row that was approved.
func withdrawApproval(ctx context.Context, tx pgx.Tx, tenantID, actor string, prior dbx.QuestionnaireAnswer) (dbx.QuestionnaireAnswer, error) {
	var none dbx.QuestionnaireAnswer
	tenant, err := uuid.Parse(tenantID)
	if err != nil {
		return none, fmt.Errorf("questionnaire: parse tenant id: %w", err)
	}
	if _, err := tx.Exec(ctx, `
		UPDATE questionnaire_answers
		SET human_approved = FALSE, human_approver = NULL
		WHERE tenant_id = $1 AND id = $2
	`, tenant, prior.ID); err != nil {
		return none, fmt.Errorf("questionnaire: withdraw approval: %w", err)
	}
	if err := approvalreset.Answer(ctx, tx, tenant, actor, prior.ID.Bytes, prior.HumanApprover); err != nil {
		return none, err
	}
	row, err := dbx.New(tx).GetQuestionnaireAnswerByID(ctx, dbx.GetQuestionnaireAnswerByIDParams{
		TenantID: pgUUID(tenantID), ID: prior.ID,
	})
	if err != nil {
		return none, fmt.Errorf("questionnaire: read answer: %w", err)
	}
	return row, nil
}
