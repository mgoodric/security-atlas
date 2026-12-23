package eval

import (
	"context"
	"fmt"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"

	"github.com/mgoodric/security-atlas/internal/db/dbx"
	"github.com/mgoodric/security-atlas/internal/policy"
	"github.com/mgoodric/security-atlas/internal/tenancy"
)

// policyAttestationRateEvaluator computes acknowledgments received over
// acknowledgments required, across the published policy versions: the
// policies list's own rule and query, so the two pages agree. A version
// requires one from each distinct active user holding a role its audience
// names, and one counts when that user acknowledged the version inside
// policy.AcknowledgmentFreshness.
type policyAttestationRateEvaluator struct {
	db tenantDB
	// asOf fixes the window's reference time for tests; nil is the current
	// time. The window is a fixed duration, so no session TimeZone moves it
	// across a daylight saving change (#3278).
	asOf *time.Time
}

func (e *policyAttestationRateEvaluator) Name() string { return "policy_attestation_rate" }

func (e *policyAttestationRateEvaluator) Compute(ctx context.Context) (Result, error) {
	tenant, err := tenancy.TenantFromContext(ctx)
	if err != nil {
		return Result{}, fmt.Errorf("policy_attestation_rate: %w", err)
	}
	tenantID, err := uuid.Parse(tenant)
	if err != nil {
		return Result{}, fmt.Errorf("policy_attestation_rate: tenant id: %w", err)
	}
	now := time.Now()
	if e.asOf != nil {
		now = *e.asOf
	}
	var expected, got int
	if err := e.db.read(ctx, func(tx pgx.Tx) error {
		rows, err := dbx.New(tx).ListPoliciesWithAckRate(ctx, dbx.ListPoliciesWithAckRateParams{
			TenantID:        pgtype.UUID{Bytes: tenantID, Valid: true},
			FreshnessCutoff: pgtype.Timestamptz{Time: now.Add(-policy.AcknowledgmentFreshness), Valid: true},
		})
		if err != nil {
			return err
		}
		for _, r := range rows {
			// nil on a version that is not published.
			if r.AckDenominator != nil && r.AckNumerator != nil {
				expected += int(*r.AckDenominator)
				got += int(*r.AckNumerator)
			}
		}
		return nil
	}); err != nil {
		return Result{}, fmt.Errorf("policy_attestation_rate: query: %w", err)
	}
	return policyAttestationRateResult(expected, got), nil
}

func policyAttestationRateResult(expected, got int) Result {
	if expected == 0 {
		return noData("No published policy requires an acknowledgment from an active user", nil)
	}
	return Result{
		Value: float64(got) / float64(expected),
		Dimensions: map[string]string{
			"expected_acks": fmt.Sprintf("%d", expected),
			"got_acks":      fmt.Sprintf("%d", got),
		},
	}
}
