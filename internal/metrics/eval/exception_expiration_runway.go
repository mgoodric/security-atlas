package eval

import (
	"context"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
)

// exceptionExpirationRunwayEvaluator counts active exceptions whose
// expires_at falls inside the next 30 days. Canvas §6.3's
// "Auto-renewal forbidden" means every one of these is a forced human
// re-decision — a stacked runway predicts the next quarter's
// compliance-pause workload.
//
// No empty marker (#2064): this is a count, and zero exceptions expiring
// in the window is a measured answer, not an absent one.
type exceptionExpirationRunwayEvaluator struct {
	pool *pgxpool.Pool
	// asOf fixes the window's reference time for tests; nil is the database
	// clock. Windows are written in hours so the session TimeZone cannot move
	// them across a daylight saving change (#3278).
	asOf *time.Time
}

func (e *exceptionExpirationRunwayEvaluator) Name() string {
	return "exception_expiration_runway"
}

func (e *exceptionExpirationRunwayEvaluator) Compute(ctx context.Context) (Result, error) {
	const query = `
		SELECT COUNT(*)
		FROM exceptions
		WHERE status = 'active'
		  AND expires_at >= COALESCE($1::timestamptz, now())
		  AND expires_at <= COALESCE($1::timestamptz, now()) + INTERVAL '720 hours'
	`
	var count int
	if err := e.pool.QueryRow(ctx, query, e.asOf).Scan(&count); err != nil {
		return Result{}, fmt.Errorf("exception_expiration_runway: query: %w", err)
	}
	return Result{
		Value: float64(count),
		Dimensions: map[string]string{
			"window_days": "30",
		},
	}, nil
}
