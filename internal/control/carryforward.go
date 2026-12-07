package control

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"

	"github.com/mgoodric/security-atlas/internal/db/dbx"
	"github.com/mgoodric/security-atlas/internal/tenancy"
)

// Issue #3161 — carry a superseded control's links to its successor.
//
// A superseding upload mints a new control id; every row keyed on the old id
// stays on the superseded row (docs/audit-log/1908-*, and #3161's decisions
// log for the per-table keep/move call). CarryForward re-points the safe set
// in one tenant transaction.

// ErrNoSuccessor is returned when the control is itself the active version of
// its bundle, so there is nothing to carry forward to.
var ErrNoSuccessor = errors.New("control: has no successor (it is the active version)")

// CarryForwardTable is one table's outcome. Moved is the rows re-pointed (or,
// for an insert-only table, copied) by this call. LeftBehind is the rows still
// on the superseded id afterwards because the successor already holds the same
// key, or because the table is insert-only and the old row cannot be removed.
type CarryForwardTable struct {
	Table      string `json:"table"`
	Moved      int64  `json:"moved"`
	LeftBehind int64  `json:"left_behind"`
}

// CarryForwardResult is what CarryForward did, or with dryRun would do.
type CarryForwardResult struct {
	OldControlID uuid.UUID           `json:"old_control_id"`
	NewControlID uuid.UUID           `json:"new_control_id"`
	DryRun       bool                `json:"dry_run"`
	Tables       []CarryForwardTable `json:"tables"`
}

// carryForwardSpec is one movable table. keyCols are the columns, besides
// tenant_id and control_id, that form part of a unique key including the
// control column; a row whose key already exists on the successor is left
// behind rather than violating the key. An empty keyCols means no such key.
type carryForwardSpec struct {
	table      string
	controlCol string
	keyCols    []string
	// oneRowPerControl marks a table whose primary key is (tenant_id,
	// control_id) alone: if the successor already has a row, the old one is
	// left behind.
	oneRowPerControl bool
	// frozenFilter is a correlated subquery over the alias o, selecting a
	// row exactly when o belongs to a frozen audit period. Such a row is
	// left on the old control: the period's frozen control set names the old
	// id, and the record has to keep reading as it did when frozen.
	frozenFilter string
	// copyOnly marks a table the app role cannot UPDATE (INSERT and SELECT
	// policies only). Its rows are copied to the successor with
	// ON CONFLICT DO NOTHING and the old rows stay.
	copyOnly bool
	// copyCols is the full column list copied for a copyOnly table.
	copyCols []string
	// audit selects the per-record audit rows written for each moved row
	// (#3179). Empty for a table whose history lives elsewhere.
	audit carryAudit
}

// carryAudit names the per-record audit trail a moved table gets.
type carryAudit string

const (
	auditRiskLink  carryAudit = "risk_link"
	auditOwner     carryAudit = "owner"
	auditException carryAudit = "exception"
)

// carryActor is who a carry-forward is for. text is the principal recorded
// in the text actor columns; user is the users(id) behind the caller, or
// uuid.Nil when the caller is not a user. A dry run writes no audit rows and
// needs no user.
type carryActor struct {
	text   string
	user   uuid.UUID
	dryRun bool
}

// ErrActorNotUser is returned when a carry-forward would move a control's
// owner assignment but the caller is not a user. The owner audit ledger
// records a users.id as the actor, and owner assignment itself refuses a
// machine credential; carrying an owner is the same human action. A dry run
// does not return it.
var ErrActorNotUser = errors.New("control: carrying an owner assignment forward requires a user credential")

// ActionExceptionCarriedForward is the exception_audit_log action written
// for each exception a carry-forward re-points (migration 20261321000000).
const ActionExceptionCarriedForward = "control_carried_forward"

// Risk audit actions written for a moved risk link; the values match
// internal/risk (ActionControlLinked, ActionControlUnlinked).
const (
	riskActionControlLinked   = "control_linked"
	riskActionControlUnlinked = "control_unlinked"
)

// carryForwardSpecs is the keep/move decision, mirrored in
// docs/audit-log/3161-control-carry-forward-decisions.md. A table not listed
// here is deliberately left on the superseded id.
var carryForwardSpecs = []carryForwardSpec{
	{table: "control_owner_assignments", controlCol: "control_id", oneRowPerControl: true, audit: auditOwner},
	{table: "risk_control_links", controlCol: "control_id", keyCols: []string{"risk_id"}, audit: auditRiskLink},
	{table: "decision_controls", controlCol: "target_id", keyCols: []string{"decision_id"}},
	{
		table: "action_plan_controls", controlCol: "control_id", keyCols: []string{"action_plan_id"},
		frozenFilter: `SELECT 1 FROM action_plans pl JOIN audit_periods ap ON ap.tenant_id = pl.tenant_id AND ap.id = pl.audit_period_id
		    WHERE pl.id = o.action_plan_id AND ap.status = 'frozen'`,
	},
	{table: "change_controls", controlCol: "control_id", keyCols: []string{"change_id"}},
	{table: "exceptions", controlCol: "control_id", audit: auditException},
	// walkthroughs and checklist_items are kept on the old id on purpose: a
	// walkthrough's canonical_hash covers control_id, so moving it reads as
	// tampering, and checklist items are immutable with citations naming the
	// control (decisions log D1).
	{table: "personnel_security_checklists", controlCol: "control_id"},
	{
		table: "incident_controls", controlCol: "control_id", keyCols: []string{"incident_id"},
		copyOnly: true, copyCols: []string{"incident_id", "linked_at", "linked_by"},
	},
}

// CarryForwardTables lists the tables CarryForward moves, for tests and docs.
func CarryForwardTables() []string {
	out := make([]string, len(carryForwardSpecs))
	for i, s := range carryForwardSpecs {
		out[i] = s.table
	}
	return out
}

// CarryForward re-points the links of the superseded control oldID to the
// active version of its bundle, in one transaction under the caller's tenant
// RLS context. It writes one control_carry_forward_audit_log row unless
// dryRun, in which case the transaction is rolled back and the counts are
// what a real call would move. A second call finds nothing to move.
//
// Errors: ErrControlNotFound (no such control in the tenant, which is also
// what another tenant's id looks like), ErrNoSuccessor (the control is the
// active version).
func (s *Store) CarryForward(ctx context.Context, oldID uuid.UUID, actor string, ownerActor uuid.UUID, dryRun bool) (CarryForwardResult, error) {
	res := CarryForwardResult{OldControlID: oldID, DryRun: dryRun}
	tenantStr, err := tenancy.TenantFromContext(ctx)
	if err != nil {
		return res, err
	}
	tenantID, err := uuid.Parse(tenantStr)
	if err != nil {
		return res, fmt.Errorf("control: parse tenant id: %w", err)
	}
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return res, fmt.Errorf("control: begin tx: %w", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	if err := tenancy.ApplyTenant(ctx, tx); err != nil {
		return res, err
	}

	var bundleID string
	var supersededBy *uuid.UUID
	err = tx.QueryRow(ctx,
		`SELECT bundle_id, superseded_by FROM controls WHERE tenant_id = $1 AND id = $2`,
		tenantID, oldID).Scan(&bundleID, &supersededBy)
	if errors.Is(err, pgx.ErrNoRows) {
		return res, ErrControlNotFound
	}
	if err != nil {
		return res, fmt.Errorf("control: read control: %w", err)
	}
	if supersededBy == nil {
		return res, ErrNoSuccessor
	}
	// The successor is the active version of the bundle, so a chain A->B->C
	// lands on C. FOR UPDATE blocks a concurrent supersede of C until this
	// transaction ends, so rows are never moved onto a control that is
	// superseded a moment later.
	err = tx.QueryRow(ctx,
		`SELECT id FROM controls
		  WHERE tenant_id = $1 AND bundle_id = $2 AND superseded_by IS NULL
		    FOR UPDATE`,
		tenantID, bundleID).Scan(&res.NewControlID)
	if errors.Is(err, pgx.ErrNoRows) {
		return res, ErrNoSuccessor
	}
	if err != nil {
		return res, fmt.Errorf("control: read successor: %w", err)
	}

	for _, spec := range carryForwardSpecs {
		t, err := carryForwardOne(ctx, tx, spec, tenantID, oldID, res.NewControlID, carryActor{text: actor, user: ownerActor, dryRun: dryRun})
		if err != nil {
			return res, err
		}
		res.Tables = append(res.Tables, t)
	}

	if dryRun {
		return res, nil // deferred Rollback discards everything
	}
	counts := make(map[string]CarryForwardTable, len(res.Tables))
	for _, t := range res.Tables {
		counts[t.Table] = t
	}
	payload, err := json.Marshal(counts)
	if err != nil {
		return res, fmt.Errorf("control: encode counts: %w", err)
	}
	if _, err := tx.Exec(ctx,
		`INSERT INTO control_carry_forward_audit_log
		   (tenant_id, actor, old_control_id, new_control_id, counts)
		 VALUES ($1, $2, $3, $4, $5)`,
		tenantID, actor, oldID, res.NewControlID, payload); err != nil {
		return res, fmt.Errorf("control: write carry-forward audit row: %w", err)
	}
	if err := tx.Commit(ctx); err != nil {
		return res, fmt.Errorf("control: commit: %w", err)
	}
	return res, nil
}

// carryForwardSQL returns the count statement and the move statement for one
// table. Both take the same three arguments ($1 tenant, $2 old control id, $3
// new control id), so the caller never has to match an argument list to the
// text of a statement. The row set is the same in both: rows on the old id
// that the successor does not already hold under the same key, and that do
// not belong to a frozen audit period.
func carryForwardSQL(spec carryForwardSpec) (countSQL, moveSQL string) {
	where := fmt.Sprintf("o.tenant_id = $1 AND o.%s = $2 AND o.%s <> $3", spec.controlCol, spec.controlCol)
	if len(spec.keyCols) > 0 || spec.oneRowPerControl {
		join := ""
		for _, c := range spec.keyCols {
			join += fmt.Sprintf(" AND n.%s = o.%s", c, c)
		}
		where += fmt.Sprintf(
			" AND NOT EXISTS (SELECT 1 FROM %s n WHERE n.tenant_id = o.tenant_id AND n.%s = $3%s)",
			spec.table, spec.controlCol, join)
	}
	if spec.frozenFilter != "" {
		where += " AND NOT EXISTS (" + spec.frozenFilter + ")"
	}
	countSQL = fmt.Sprintf("SELECT count(*) FROM %s o WHERE %s", spec.table, where)
	if spec.copyOnly {
		cols, sel := "", ""
		for _, c := range spec.copyCols {
			cols += ", " + c
			sel += ", o." + c
		}
		moveSQL = fmt.Sprintf(
			"INSERT INTO %[1]s (tenant_id, %[2]s%[3]s) SELECT o.tenant_id, $3::uuid%[4]s FROM %[1]s o WHERE %[5]s ON CONFLICT DO NOTHING",
			spec.table, spec.controlCol, cols, sel, where)
	} else {
		moveSQL = fmt.Sprintf("UPDATE %[1]s o SET %[2]s = $3 WHERE %[3]s", spec.table, spec.controlCol, where)
	}
	return countSQL, moveSQL
}

// carryForwardOne moves one table. It counts the rows it should move first,
// then checks the statement affected exactly that many: an UPDATE that RLS or
// a missing grant filters out changes zero rows without an error, and that
// must not read as success.
func carryForwardOne(ctx context.Context, tx pgx.Tx, spec carryForwardSpec, tenantID, oldID, newID uuid.UUID, actor carryActor) (CarryForwardTable, error) {
	out := CarryForwardTable{Table: spec.table}
	countSQL, moveSQL := carryForwardSQL(spec)
	var expect int64
	if err := tx.QueryRow(ctx, countSQL, tenantID, oldID, newID).Scan(&expect); err != nil {
		return out, fmt.Errorf("control: count %s: %w", spec.table, err)
	}
	if expect > 0 {
		var changed int64
		if spec.audit != "" && !actor.dryRun {
			n, err := moveAndAudit(ctx, tx, spec, moveSQL, tenantID, oldID, newID, actor)
			if err != nil {
				return out, err
			}
			changed = n
		} else {
			tag, err := tx.Exec(ctx, moveSQL, tenantID, oldID, newID)
			if err != nil {
				return out, fmt.Errorf("control: carry forward %s: %w", spec.table, err)
			}
			changed = tag.RowsAffected()
		}
		if changed != expect {
			return out, fmt.Errorf("control: carry forward %s: expected %d rows, changed %d (a policy or grant filtered the write)",
				spec.table, expect, changed)
		}
		out.Moved = expect
	}

	// LeftBehind is everything still on the old id: key collisions, frozen
	// periods and, for a copy-only table, the old rows themselves. A second
	// call still moves nothing: Moved comes from the count above, which is
	// zero once nothing is left to move.
	if err := tx.QueryRow(ctx,
		fmt.Sprintf(`SELECT count(*) FROM %s WHERE tenant_id = $1 AND %s = $2`, spec.table, spec.controlCol),
		tenantID, oldID).Scan(&out.LeftBehind); err != nil {
		return out, fmt.Errorf("control: count left behind %s: %w", spec.table, err)
	}
	return out, nil
}

// movedRow is one row the move statement re-pointed: the column that tells
// the audit writer which record it was.
type movedRow struct {
	id     uuid.UUID // risk_id, owner_user_id or exception id
	status string    // exceptions only
}

// moveAndAudit runs the move statement for a table with a per-record audit
// trail (#3179) and writes that trail in the same transaction. RETURNING
// names exactly the rows this call moved, not rows the successor already
// held, so a key collision left behind gets no audit row. It returns the
// number of rows moved.
func moveAndAudit(ctx context.Context, tx pgx.Tx, spec carryForwardSpec, moveSQL string, tenantID, oldID, newID uuid.UUID, actor carryActor) (int64, error) {
	returning := map[carryAudit]string{
		auditRiskLink:  "risk_id",
		auditOwner:     "owner_user_id",
		auditException: "id, status",
	}[spec.audit]
	if spec.audit == auditOwner && actor.user == uuid.Nil {
		return 0, ErrActorNotUser
	}
	rows, err := tx.Query(ctx, moveSQL+" RETURNING "+returning, tenantID, oldID, newID)
	if err != nil {
		return 0, fmt.Errorf("control: carry forward %s: %w", spec.table, err)
	}
	var moved []movedRow
	for rows.Next() {
		var m movedRow
		if spec.audit == auditException {
			err = rows.Scan(&m.id, &m.status)
		} else {
			err = rows.Scan(&m.id)
		}
		if err != nil {
			rows.Close()
			return 0, fmt.Errorf("control: carry forward %s: scan: %w", spec.table, err)
		}
		moved = append(moved, m)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return 0, fmt.Errorf("control: carry forward %s: %w", spec.table, err)
	}

	for _, m := range moved {
		if err := writeMovedAudit(ctx, tx, spec.audit, m, tenantID, oldID, newID, actor); err != nil {
			return 0, fmt.Errorf("control: audit %s: %w", spec.table, err)
		}
	}
	return int64(len(moved)), nil
}

// writeMovedAudit writes the per-record audit rows for one moved row through
// the sqlc writers the owning handlers use, so there is one write path per
// ledger.
func writeMovedAudit(ctx context.Context, tx pgx.Tx, kind carryAudit, m movedRow, tenantID, oldID, newID uuid.UUID, actor carryActor) error {
	q := dbx.New(tx)
	pg := func(u uuid.UUID) pgtype.UUID { return pgtype.UUID{Bytes: u, Valid: true} }
	switch kind {
	case auditRiskLink:
		// The same before/after shape as risk.Store.LinkControl and
		// UnlinkControl, so the risk's History renders them unchanged.
		for _, r := range []struct {
			action        string
			before, after map[string]any
		}{
			{riskActionControlUnlinked, map[string]any{"control_id": oldID}, map[string]any{"control_id": nil}},
			{riskActionControlLinked, map[string]any{"control_id": nil}, map[string]any{"control_id": newID}},
		} {
			before, err := json.Marshal(r.before)
			if err != nil {
				return err
			}
			after, err := json.Marshal(r.after)
			if err != nil {
				return err
			}
			if err := q.InsertRiskAuditLog(ctx, dbx.InsertRiskAuditLogParams{
				TenantID: pg(tenantID), RiskID: pg(m.id), Actor: actor.text,
				ActionType: r.action, BeforeState: before, AfterState: after,
			}); err != nil {
				return err
			}
		}
		return nil
	case auditOwner:
		// One row on the successor, as an assignment would write.
		_, err := q.InsertOwnerAssignmentAudit(ctx, dbx.InsertOwnerAssignmentAuditParams{
			TenantID: pg(tenantID), ActorUserID: pg(actor.user), OwnerUserID: pg(m.id),
			ControlIds: []pgtype.UUID{pg(newID)}, IsBulk: false,
		})
		return err
	case auditException:
		// The state does not change; from and to both carry it.
		from := m.status
		_, err := q.WriteExceptionAuditLog(ctx, dbx.WriteExceptionAuditLogParams{
			ID: pg(uuid.New()), TenantID: pg(tenantID), ExceptionID: pg(m.id),
			Action: ActionExceptionCarriedForward, Actor: actor.text,
			FromState: &from, ToState: m.status,
			Reason: fmt.Sprintf("control carried forward: %s -> %s", oldID, newID),
		})
		return err
	}
	return fmt.Errorf("unknown audit kind %q", kind)
}
