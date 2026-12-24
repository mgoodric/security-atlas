//go:build integration

package eval_test

import (
	"context"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgtype"

	"github.com/mgoodric/security-atlas/internal/db/dbx"
	"github.com/mgoodric/security-atlas/internal/dbtest"
)

// #3385: the metric reads CountPolicyAcknowledgments, the policies list reads
// ListPoliciesWithAckRate. The two carry the same subqueries, so this holds
// them equal over a repeat, a stale and a disabled user's acknowledgment and
// an unpublished policy.
func TestCountPolicyAcknowledgments_MatchesThePoliciesList(t *testing.T) {
	admin := dbtest.NewMigratePool(t)
	app := dbtest.NewAppPool(t)
	tenant := freshTenant(t, admin)

	policyID := seedPolicyAck(t, admin, tenant)
	stale := seedMember(t, admin, tenant, "")
	seedAck(t, admin, tenant, policyID, stale, time.Now().Add(-400*24*time.Hour))
	gone := seedMember(t, admin, tenant, "disabled")
	seedAck(t, admin, tenant, policyID, gone, time.Now())
	var first uuid.UUID
	if err := admin.QueryRow(context.Background(),
		`SELECT user_id FROM policy_acknowledgments WHERE tenant_id = $1 AND user_id NOT IN ($2, $3)`,
		tenant, stale, gone).Scan(&first); err != nil {
		t.Fatalf("first acker: %v", err)
	}
	seedAck(t, admin, tenant, policyID, first, time.Now())
	exec(t, admin, `
		INSERT INTO policies (id, tenant_id, title, version, status, body_md, owner_role, approver_role, created_by, acknowledgment_required_roles)
		VALUES ($1, $2, 'draft 3385', '1.0.0', 'draft', '# body', 'security_lead', 'ciso', 'tester', '{viewer}')`,
		uuid.New(), tenant)

	ctx := context.Background()
	tx, err := app.Begin(ctx)
	if err != nil {
		t.Fatalf("begin: %v", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	if _, err := tx.Exec(ctx, `SELECT set_config('app.current_tenant', $1, true)`, tenant.String()); err != nil {
		t.Fatalf("set tenant: %v", err)
	}
	tid := pgtype.UUID{Bytes: tenant, Valid: true}
	cutoff := pgtype.Timestamptz{Time: time.Now().Add(-365 * 24 * time.Hour), Valid: true}
	q := dbx.New(tx)
	rows, err := q.ListPoliciesWithAckRate(ctx, dbx.ListPoliciesWithAckRateParams{TenantID: tid, FreshnessCutoff: cutoff})
	if err != nil {
		t.Fatalf("list: %v", err)
	}
	var expected, got int64
	for _, r := range rows {
		if r.AckDenominator != nil && r.AckNumerator != nil {
			expected += *r.AckDenominator
			got += *r.AckNumerator
		}
	}
	counts, err := q.CountPolicyAcknowledgments(ctx, dbx.CountPolicyAcknowledgmentsParams{TenantID: tid, FreshnessCutoff: cutoff})
	if err != nil {
		t.Fatalf("count: %v", err)
	}
	if counts.Expected != expected || counts.Got != got || expected != 2 || got != 1 {
		t.Errorf("count = %d/%d, list = %d/%d, want 1 of 2 from both", counts.Got, counts.Expected, got, expected)
	}
}
