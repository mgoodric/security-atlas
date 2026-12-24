//go:build integration

// #3393 added two conditions to ListEvidenceForControlAsOf so that indexes can
// narrow it. This compares it with the query as it was before, which must
// return the same rows: replay depends on them.

package eval_test

import (
	"context"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgtype"

	"github.com/mgoodric/security-atlas/internal/db/dbx"
	"github.com/mgoodric/security-atlas/internal/dbtest"
	"github.com/mgoodric/security-atlas/internal/evidence/routed"
	"github.com/mgoodric/security-atlas/internal/evidence/unbound"
	"github.com/mgoodric/security-atlas/internal/tenancy"
)

const ledgerReadBefore3393 = `
SELECT id FROM evidence_records
WHERE evidence_records.tenant_id = $1
  AND (control_id = $2
       OR (control_ref = $3 AND (evidence_kind IS NULL OR evidence_kind <> ALL($4::text[])))
       OR (control_id IS NULL
           AND evidence_kind = ANY($5::text[])
           AND EXISTS (SELECT 1 FROM controls uc
                       WHERE uc.tenant_id = evidence_records.tenant_id AND uc.id = $2
                         AND uc.evidence_queries @> jsonb_build_array(
                               jsonb_build_object('evidence_kind', evidence_records.evidence_kind)))))
  AND observed_at <= $6
  AND ingested_at <= $6
  AND observed_at >= COALESCE(NULL::timestamptz, '-infinity')
  AND ingested_at <= COALESCE(NULL::timestamptz, 'infinity')
ORDER BY observed_at DESC, ingested_at DESC, id DESC`

func TestLedgerRead_SameRowsAsBefore3393(t *testing.T) {
	admin := dbtest.NewMigratePool(t)
	app := dbtest.NewAppPool(t)
	tenant := freshTenant(t, admin)
	declared, routedKind := unbound.Kinds()[0], routed.Kinds()[0]
	other := routed.Kinds()[1] // control-free, and not declared

	ctrl := seedControl(t, admin, tenant, "automated", "monthly",
		`[{"evidence_kind":"`+declared+`"},{"evidence_kind":"`+routedKind+`"},{"language":"rego"}]`)
	noKinds := seedControl(t, admin, tenant, "automated", "monthly", "[]")

	ref := ctrl.String()
	for _, row := range []struct {
		control *uuid.UUID
		ref     string
		kind    any
	}{
		{&ctrl, ref, nil},
		{&ctrl, ref, declared},
		{&noKinds, noKinds.String(), nil},
		{&noKinds, ref, nil},
		{nil, ref, nil},
		{nil, ref, "custom.kind.v1"},
		{nil, ref, routedKind},
		{nil, ref + strings.Repeat("x", 100), nil},
		{nil, "scf:IAC-06", nil},
		{nil, "", nil},
		{nil, "", declared},
		{nil, "", routedKind},
		{nil, "", other},
	} {
		if _, err := admin.Exec(context.Background(), `
			INSERT INTO evidence_records (id, tenant_id, control_id, control_ref, evidence_kind, observed_at, provenance, result, hash)
			VALUES ($1, $2, $3, $4, $5, now() - interval '1 hour', '{}', 'pass', 'h')`,
			uuid.New(), tenant, row.control, row.ref, row.kind); err != nil {
			t.Fatalf("seed %q %v: %v", row.ref, row.kind, err)
		}
	}

	ctx := ctxFor(t, tenant)
	tx, err := app.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	if err := tenancy.ApplyTenant(ctx, tx); err != nil {
		t.Fatal(err)
	}
	asOf := time.Now().Add(time.Hour)
	for name, control := range map[string]uuid.UUID{"declares kinds": ctrl, "declares none": noKinds} {
		rows, err := tx.Query(ctx, ledgerReadBefore3393,
			tenant, control, control.String(), routed.Kinds(), routed.ControlFreeKinds(), asOf)
		if err != nil {
			t.Fatal(err)
		}
		var before []uuid.UUID
		for rows.Next() {
			var id uuid.UUID
			if err := rows.Scan(&id); err != nil {
				t.Fatal(err)
			}
			before = append(before, id)
		}
		if err := rows.Err(); err != nil {
			t.Fatal(err)
		}
		got, err := dbx.New(tx).ListEvidenceForControlAsOf(ctx, dbx.ListEvidenceForControlAsOfParams{
			TenantID:     pgtype.UUID{Bytes: uuid.MustParse(tenant), Valid: true},
			ControlID:    pgtype.UUID{Bytes: control, Valid: true},
			ControlRef:   control.String(),
			RoutedKinds:  routed.Kinds(),
			UnboundKinds: routed.ControlFreeKinds(),
			ObservedAt:   pgtype.Timestamptz{Time: asOf, Valid: true},
		})
		if err != nil {
			t.Fatal(err)
		}
		after := make([]uuid.UUID, len(got))
		for i, r := range got {
			after[i] = uuid.UUID(r.ID.Bytes)
		}
		if len(before) == 0 || !slices.Equal(before, after) {
			t.Errorf("%s: %d rows before, %d after", name, len(before), len(after))
		}
	}
}
