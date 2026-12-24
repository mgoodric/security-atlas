// Package approvalreset records that a change to approved content withdrew
// its approval. The row goes to decision_audit_log, so it shows in the
// unified audit log, and is written inside the caller's transaction: the
// reset and its record commit together or not at all.
package approvalreset

import (
	"context"
	"fmt"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
)

// Action is the audit action of a withdrawn approval.
const Action = "approval_reset"

// Record writes one audit row. tx must already carry the tenant GUC.
func Record(ctx context.Context, tx pgx.Tx, tenantID uuid.UUID, actor, resourceType, resourceID, reason string) error {
	if a, _ := ctx.Value(actorKey{}).(string); a != "" {
		actor = a
	}
	if actor == "" {
		actor = "anonymous" // user_id is CHECKed non-empty
	}
	if _, err := tx.Exec(ctx, `
		INSERT INTO decision_audit_log
			(tenant_id, user_id, action, resource_type, resource_id, result, reason)
		VALUES ($1, $2, $3, $4, $5, 'allow', $6)
	`, tenantID, actor, Action, resourceType, resourceID, reason); err != nil {
		return fmt.Errorf("approvalreset: record: %w", err)
	}
	return nil
}

// Answer records a questionnaire answer whose approval was withdrawn.
// approver is who had approved it.
func Answer(ctx context.Context, tx pgx.Tx, tenantID uuid.UUID, actor string, answerID uuid.UUID, approver *string) error {
	reason := "approved content changed"
	if approver != nil {
		reason += "; previous approver " + *approver
	}
	return Record(ctx, tx, tenantID, actor, "questionnaire_answer", answerID.String(), reason)
}

type actorKey struct{}

// WithActor names the person behind the request for audit rows written where
// only a credential id is in hand (a signed-in session's credential id is
// per token). Record prefers it to its actor argument.
func WithActor(ctx context.Context, actor string) context.Context {
	return context.WithValue(ctx, actorKey{}, actor)
}
