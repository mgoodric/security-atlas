package eval

import (
	"context"
	"fmt"
)

type trainingCompletionRateEvaluator struct{ db tenantDB }

func (e *trainingCompletionRateEvaluator) Name() string { return "training_completion_rate" }

func (e *trainingCompletionRateEvaluator) Compute(ctx context.Context) (Result, error) {
	// Inactive people are left out, as the overdue reminders leave them out: a
	// leaver's unfinished training would lower the rate for good.
	const query = `
SELECT COUNT(*)::bigint,
       COUNT(*) FILTER (WHERE a.completed_at IS NOT NULL)::bigint
FROM security_training_assignments a
JOIN security_training_people p ON p.tenant_id = a.tenant_id AND p.id = a.person_id
WHERE p.active`
	var assigned, completed int64
	if err := e.db.scanRow(ctx, []any{&assigned, &completed}, query); err != nil {
		return Result{}, fmt.Errorf("training_completion_rate: query: %w", err)
	}
	return trainingCompletionRateResult(assigned, completed), nil
}

func trainingCompletionRateResult(assigned, completed int64) Result {
	if assigned == 0 {
		return noData("No security training assigned to an active person", nil)
	}
	return Result{
		Value: float64(completed) / float64(assigned),
		Dimensions: map[string]string{
			"assigned":  fmt.Sprintf("%d", assigned),
			"completed": fmt.Sprintf("%d", completed),
		},
	}
}
