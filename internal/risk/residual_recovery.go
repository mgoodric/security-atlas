// residual_recovery.go — recalculate stored residual scores when a control
// that was failing to evaluate succeeds again (#3263). While it failed, the
// score was derived from its old rows and ingest skipped or acked the control,
// so nothing else brings the stored score up to date.
package risk

import (
	"context"
	"errors"
	"log/slog"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/mgoodric/security-atlas/internal/eval"
	"github.com/mgoodric/security-atlas/internal/tenancy"
)

// Registered here so that every binary that holds residual scores also
// recalculates them, whichever engine saw the recovery.
func init() { eval.SetRecoveryHook(recalculateLinked) }

// recalculateLinked derives and stores the residual of every risk linked to
// the control. It reads the evaluation that just committed (no recompute). A
// failure is logged: the evaluation itself succeeded.
func recalculateLinked(ctx context.Context, pool *pgxpool.Pool, controlID uuid.UUID) {
	warn := func(err error) {
		slog.WarnContext(ctx, "risk: residual after control recovery", "control_id", controlID, "err", err.Error())
	}
	tenant, err := tenancy.TenantFromContext(ctx)
	if err != nil {
		warn(err)
		return
	}
	tenantID, err := uuid.Parse(tenant)
	if err != nil {
		warn(err)
		return
	}
	riskIDs, err := linkedRiskIDs(ctx, pool, tenantID, controlID)
	if err != nil {
		warn(err)
		return
	}
	if len(riskIDs) == 0 {
		return
	}
	deriver := NewDeriverFactory(pool)()
	for _, id := range riskIDs {
		if _, err := deriver.DeriveAndPersist(ctx, id, false); err != nil && !errors.Is(err, ErrNotFound) {
			warn(err)
		}
	}
}
