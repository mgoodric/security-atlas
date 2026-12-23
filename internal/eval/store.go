// store.go — the database surface of the evaluation engine.
//
// The Store wraps the sqlc Queries with the tenancy plumbing required for
// RLS: every method opens a transaction, applies the tenant GUC via
// internal/tenancy, and runs queries inside that transaction so RLS policies
// see the tenant id.
//
// CONSTITUTIONAL INVARIANT #2 — structural enforcement. This package writes
// two tables, both its own: `control_evaluations` (appendEvaluation) and
// `control_evaluation_failures` (#3263, recordFailure and the clear on
// success). There is NO method that issues INSERT / UPDATE / DELETE against
// `evidence_records` or any other ingestion-side table. The read methods
// (loadEvidence, loadControl, ...) are pure SELECTs. The engine physically
// cannot mutate the evidence ledger because this package never
// generated the code to do so — and slice 013 additionally blocks it at the
// RLS layer (evidence_records has no UPDATE/DELETE policy under FORCE).
package eval

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/mgoodric/security-atlas/internal/db/dbx"
	"github.com/mgoodric/security-atlas/internal/evidence/routed"
	"github.com/mgoodric/security-atlas/internal/tenancy"
)

// ErrControlNotFound is returned when a control id does not resolve within
// the active tenant. The HTTP layer maps it to 404.
var ErrControlNotFound = errors.New("eval: control not found")

// Store is the evaluation engine's database access layer.
type Store struct {
	pool *pgxpool.Pool
}

// PoolSize is the most connections the engine's pool opens at once.
func (e *Engine) PoolSize() int32 { return e.store.pool.Config().MaxConns }

// NewStore wires a Store over the application pgx pool. The pool must be
// connected as the application role (NOSUPERUSER NOBYPASSRLS) so RLS is
// actually enforced.
func NewStore(pool *pgxpool.Pool) *Store { return &Store{pool: pool} }

// controlMeta is the slice of a control's bundle the engine needs to
// evaluate it: the freshness class, the implementation type, and every
// evidence query the bundle declares (slice 495 evaluates all three legal
// languages — rego, sql, jsonpath — not just rego).
type controlMeta struct {
	id                 uuid.UUID
	freshnessClass     string
	implementationType string
	queries            []evidenceQueryManifest // every declared evidence query, in bundle order
}

// evaluationRow is the computed state for one (control, scope_cell) that the
// engine appends to control_evaluations.
type evaluationRow struct {
	controlID             uuid.UUID
	scopeCellID           *uuid.UUID // nil = whole-tenant degenerate cell
	evalRunID             uuid.UUID
	result                string
	freshnessStatus       string
	evidenceCountInWindow int
	lastObservedAt        *time.Time
	freshnessClass        string
	trigger               string
	triggeredBy           string // "" = none; set only on a manual run (#2479)
}

// loadControl returns the control's evaluation-relevant metadata. Resolves
// the Rego evidence query from evidence_queries[] when present.
func (s *Store) loadControl(ctx context.Context, q *dbx.Queries, tenantID, controlID uuid.UUID) (controlMeta, error) {
	row, err := q.GetControlByID(ctx, dbx.GetControlByIDParams{
		TenantID: pgUUID(tenantID),
		ID:       pgUUID(controlID),
	})
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return controlMeta{}, ErrControlNotFound
		}
		return controlMeta{}, fmt.Errorf("get control: %w", err)
	}
	meta := controlMeta{
		id:                 controlID,
		implementationType: string(row.ImplementationType),
	}
	if row.FreshnessClass != nil {
		meta.freshnessClass = *row.FreshnessClass
	}
	queries, err := parseEvidenceQueries(row.EvidenceQueries)
	if err != nil {
		return controlMeta{}, err
	}
	meta.queries = queries
	return meta, nil
}

// loadEvidence reads the evidence ledger for one control bounded by the
// point-in-time horizon `asOf`. Pure SELECT — the engine never mutates the
// ledger. `controlRef` is the free-form string form (slice 013 control_ref)
// so a control whose evidence was pushed under an SCF anchor string is also
// found, and so are the tenant's unbound records of the kinds the control's
// queries declare (#2817, internal/evidence/unbound).
func (s *Store) loadEvidence(ctx context.Context, q *dbx.Queries, tenantID, controlID uuid.UUID, controlRef string, asOf time.Time, bounds ...evidenceBound) ([]allRecord, error) {
	params := dbx.ListEvidenceForControlAsOfParams{
		TenantID:     pgUUID(tenantID),
		ControlID:    pgUUID(controlID),
		ControlRef:   controlRef,
		UnboundKinds: routed.ControlFreeKinds(),
		RoutedKinds:  routed.Kinds(),
		ObservedAt:   pgTimestamptz(asOf),
	}
	for _, bound := range bounds {
		bound(&params)
	}
	rows, err := q.ListEvidenceForControlAsOf(ctx, params)
	if err != nil {
		return nil, fmt.Errorf("list evidence for control: %w", err)
	}
	out := make([]allRecord, 0, len(rows))
	for _, r := range rows {
		rec := allRecord{result: string(r.Result), payload: r.Payload}
		if r.ObservedAt.Valid {
			rec.observedAt = r.ObservedAt.Time
		}
		if r.EvidenceKind != nil {
			rec.kind = *r.EvidenceKind
		}
		if r.IngestedAt.Valid {
			rec.ingestedAt = r.IngestedAt.Time
		}
		if r.ID.Valid {
			rec.id = uuid.UUID(r.ID.Bytes).String()
		}
		out = append(out, rec)
	}
	return out, nil
}

// evidenceBound narrows a ledger read. Evaluation reads with none.
type evidenceBound func(*dbx.ListEvidenceForControlAsOfParams)

// loadExplainEvidence reads what an explanation at instant needs, not the
// control's whole history (#3263): the rows observed since windowStart or,
// when there are none, the newest older one, which tells stale from no
// evidence. Both reads take only rows ingested by instant.
func (s *Store) loadExplainEvidence(ctx context.Context, q *dbx.Queries, tenantID, controlID uuid.UUID, windowStart, instant time.Time) ([]allRecord, error) {
	ingested := func(p *dbx.ListEvidenceForControlAsOfParams) { p.IngestedBy = pgTimestamptz(instant) }
	ref := controlID.String()
	records, err := s.loadEvidence(ctx, q, tenantID, controlID, ref, FarFuture, ingested,
		func(p *dbx.ListEvidenceForControlAsOfParams) { p.ObservedSince = pgTimestamptz(windowStart) })
	if err != nil || len(records) > 0 {
		return records, err
	}
	return s.loadEvidence(ctx, q, tenantID, controlID, ref, FarFuture, ingested,
		func(p *dbx.ListEvidenceForControlAsOfParams) { one := int32(1); p.MaxRows = &one })
}

// loadActiveExceptions reads the control's exceptions in status 'active'
// (#2112). Pure SELECT, run inside the caller's tenant-GUC transaction so RLS
// on `exceptions` binds the read. The in-force window and the scope-cell
// match are applied by exceptedIn.
func (s *Store) loadActiveExceptions(ctx context.Context, q *dbx.Queries, tenantID, controlID uuid.UUID) ([]activeException, error) {
	rows, err := q.ListExceptionsByControl(ctx, dbx.ListExceptionsByControlParams{
		TenantID:  pgUUID(tenantID),
		ControlID: pgUUID(controlID),
	})
	if err != nil {
		return nil, fmt.Errorf("list active exceptions: %w", err)
	}
	return toActiveExceptions(rows), nil
}

// loadExceptionsAsOf reads the control's exceptions as they stood at asOf
// (#3037): activated by then and not revoked by then, whatever their status
// is now. A replay of asOf applies these instead of today's active set, so
// an exception granted, revoked or expired after asOf does not change it.
func (s *Store) loadExceptionsAsOf(ctx context.Context, q *dbx.Queries, tenantID, controlID uuid.UUID, asOf time.Time) ([]activeException, error) {
	rows, err := q.ListExceptionsByControlAsOf(ctx, dbx.ListExceptionsByControlAsOfParams{
		TenantID:  pgUUID(tenantID),
		ControlID: pgUUID(controlID),
		AsOf:      pgTimestamptz(asOf),
	})
	if err != nil {
		return nil, fmt.Errorf("list exceptions as of %s: %w", asOf.Format(time.RFC3339Nano), err)
	}
	return toActiveExceptions(rows), nil
}

func toActiveExceptions(rows []dbx.Exception) []activeException {
	out := make([]activeException, 0, len(rows))
	for _, r := range rows {
		x := activeException{predicate: r.ScopeCellPredicate, expiresAt: r.ExpiresAt.Time}
		if r.EffectiveFrom.Valid {
			from := r.EffectiveFrom.Time
			x.effectiveFrom = &from
		}
		out = append(out, x)
	}
	return out
}

// appendEvaluation writes ONE row to control_evaluations. This is the
// engine's only write of results. No sibling method touches
// evidence_records — invariant #2 is enforced by the absence of that code.
//
// instant is the horizon the row was judged at. When it is earlier than
// evaluatedAt (a replay) it is stored as evaluated_as_of, so a reader that
// rebuilds the row's inputs (the OSCAL AR's waiving exception, #3056) reads
// them at the instant the row judged, not at the clock that wrote it.
func (s *Store) appendEvaluation(ctx context.Context, q *dbx.Queries, tenantID uuid.UUID, row evaluationRow, evaluatedAt, instant time.Time) error {
	var scopeCell pgtype.UUID
	if row.scopeCellID != nil {
		scopeCell = pgUUID(*row.scopeCellID)
	}
	var lastObserved pgtype.Timestamptz
	if row.lastObservedAt != nil {
		lastObserved = pgTimestamptz(*row.lastObservedAt)
	}
	var freshnessClass *string
	if row.freshnessClass != "" {
		fc := row.freshnessClass
		freshnessClass = &fc
	}
	var triggeredBy *string
	if row.triggeredBy != "" {
		tb := row.triggeredBy
		triggeredBy = &tb
	}
	var asOf pgtype.Timestamptz
	if instant.Before(evaluatedAt) {
		asOf = pgTimestamptz(instant)
	}
	_, err := q.InsertControlEvaluation(ctx, dbx.InsertControlEvaluationParams{
		ID:                    pgUUID(uuid.New()),
		TenantID:              pgUUID(tenantID),
		ControlID:             pgUUID(row.controlID),
		ScopeCellID:           scopeCell,
		EvalRunID:             pgUUID(row.evalRunID),
		EvaluatedAt:           pgTimestamptz(evaluatedAt),
		Result:                dbx.EvidenceResult(row.result),
		FreshnessStatus:       row.freshnessStatus,
		EvidenceCountInWindow: int32(row.evidenceCountInWindow),
		LastObservedAt:        lastObserved,
		FreshnessClass:        freshnessClass,
		Trigger:               row.trigger,
		TriggeredBy:           triggeredBy,
		EvaluatedAsOf:         asOf,
	})
	if err != nil {
		return fmt.Errorf("append control evaluation: %w", err)
	}
	return nil
}

// inTx opens a transaction, applies the tenant GUC, runs fn, commits on
// success. Mirrors scope.Store.inTx / period.Store.inTx. The raw pgx.Tx is
// passed to fn (alongside the sqlc Queries) so the SQL evidence-query
// evaluator (slice 495) can open a read-only subtransaction on the SAME
// tenant-GUC-scoped connection — the SQL sandbox must run under the same RLS
// context as the rest of the evaluation, never a fresh handle.
func (s *Store) inTx(ctx context.Context, fn func(context.Context, *dbx.Queries, pgx.Tx, uuid.UUID) error) error {
	tenantStr, err := tenancy.TenantFromContext(ctx)
	if err != nil {
		return err
	}
	tenantID, err := uuid.Parse(tenantStr)
	if err != nil {
		return fmt.Errorf("eval: parse tenant id: %w", err)
	}
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return fmt.Errorf("eval: begin tx: %w", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()

	if err := tenancy.ApplyTenant(ctx, tx); err != nil {
		return err
	}
	q := dbx.New(tx)
	if err := fn(ctx, q, tx, tenantID); err != nil {
		return err
	}
	if err := tx.Commit(ctx); err != nil {
		return fmt.Errorf("eval: commit: %w", err)
	}
	return nil
}

func pgUUID(u uuid.UUID) pgtype.UUID {
	return pgtype.UUID{Bytes: u, Valid: true}
}

func pgTimestamptz(t time.Time) pgtype.Timestamptz {
	if t.IsZero() {
		return pgtype.Timestamptz{}
	}
	return pgtype.Timestamptz{Time: t.UTC(), Valid: true}
}
