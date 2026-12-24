package writeproposals

import (
	"context"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
)

// #3297: a review's time limit is on the context before anything is loaded,
// so it covers the wait for a connection.
func TestReview_LimitCoversTheWholeRun(t *testing.T) {
	t.Parallel()
	s := NewStore(nil)
	s.trials[ToolPushEvidence] = func(context.Context, pgx.Tx, Proposal) (string, error) { return "", nil }
	var left time.Duration
	s.warm[ToolPushEvidence] = func(ctx context.Context, _ Proposal) {
		if d, ok := ctx.Deadline(); ok {
			left = time.Until(d)
		}
	}
	// No tenant in the context, so the run stops before it needs the pool.
	if _, err := s.Review(context.Background(), Proposal{ToolName: ToolPushEvidence}, Confirmer{}); err == nil {
		t.Fatal("Review without a tenant: want an error")
	}
	if left <= 0 || left > 8*time.Second {
		t.Fatalf("time limit while loading = %v, want at most 8s", left)
	}
}
