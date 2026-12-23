// query.go — the read-side API the HTTP handler consumes.
//
// These are pure SELECTs over control_evaluations: "what is the current
// state of this control?" (AC-1). They never trigger evaluation — the
// engine's EvaluateControl / consumer / scheduler own that. A GET is cheap
// and never has a write side-effect.
package eval

import (
	"context"
	"errors"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"

	"github.com/mgoodric/security-atlas/internal/db/dbx"
	"github.com/mgoodric/security-atlas/internal/scope"
)

// ErrBadScopePredicate wraps a malformed ?scope= JSON-AST predicate so the
// HTTP layer can map it to 400 rather than 500.
var ErrBadScopePredicate = errors.New("eval: scope predicate is malformed")

// State is the AC-1 wire shape: the current evaluated state of a control for
// one scope cell.
type State struct {
	ControlID             uuid.UUID
	ScopeCellID           *uuid.UUID // nil = whole-tenant cell
	Result                string
	FreshnessStatus       string
	EvidenceCountInWindow int
	LastObservedAt        *time.Time
	EvaluatedAt           time.Time
	FreshnessClass        string
	Trigger               string
	// InconclusiveSince is set when Result is inconclusive: the first
	// evaluation of the cell's current unbroken inconclusive run (#2915).
	InconclusiveSince *time.Time
}

// ControlState returns the current evaluated state of a control.
//
//   - asOf bounds the point-in-time horizon (AC-1 `?as-of=`). Pass FarFuture
//     for live state.
//   - scopePredicate, when non-empty, is a slice-017 JSON-AST predicate; the
//     result is filtered to the scope cells that predicate resolves to
//     (AC-1 `?scope=`). When empty, every cell's latest state is returned.
//
// Returns ErrControlNotFound when the control id does not resolve in-tenant.
func (e *Engine) ControlState(ctx context.Context, controlID uuid.UUID, scopePredicate string, asOf time.Time) ([]State, error) {
	// Resolve the scope filter to a cell-id allowlist BEFORE the read
	// transaction. An empty predicate means "all cells" (nil allowlist).
	var allow map[uuid.UUID]struct{}
	if scopePredicate != "" {
		cells, err := scope.Evaluate([]byte(scopePredicate), mustListCells(ctx, e))
		if err != nil {
			// A malformed predicate is a client error, not a 500.
			return nil, errors.Join(ErrBadScopePredicate, err)
		}
		allow = make(map[uuid.UUID]struct{}, len(cells))
		for _, c := range cells {
			allow[c.ID] = struct{}{}
		}
	}

	var out []State
	err := e.store.inTx(ctx, func(ctx context.Context, q *dbx.Queries, _ pgx.Tx, tenantID uuid.UUID) error {
		meta, err := e.store.loadControl(ctx, q, tenantID, controlID)
		if err != nil {
			return err
		}
		rows, err := q.ListLatestControlEvaluations(ctx, dbx.ListLatestControlEvaluationsParams{
			TenantID:    pgUUID(tenantID),
			ControlID:   pgUUID(controlID),
			EvaluatedAt: pgTimestamptz(asOf),
		})
		if err != nil {
			return err
		}
		for _, r := range rows {
			st := stateFromRow(r)
			if allow != nil && st.ScopeCellID != nil {
				if _, ok := allow[*st.ScopeCellID]; !ok {
					continue
				}
			}
			out = append(out, st)
		}
		// #3263: while evaluation fails nothing rewrites freshness_status.
		if now := time.Now(); !asOf.Before(now) {
			f, err := loadFailure(ctx, q, tenantID, controlID)
			if err != nil {
				return err
			}
			if f != nil {
				expireFreshness(out, meta.freshnessClass, now)
			}
		}
		return attachInconclusiveSince(ctx, q, tenantID, controlID, asOf, out)
	})
	if err != nil {
		return nil, err
	}
	return out, nil
}

// attachInconclusiveSince sets InconclusiveSince on the inconclusive
// states. It reads the ledger only when at least one state is
// inconclusive.
func attachInconclusiveSince(ctx context.Context, q *dbx.Queries, tenantID, controlID uuid.UUID, asOf time.Time, states []State) error {
	inconclusive := false
	for _, st := range states {
		inconclusive = inconclusive || st.Result == string(dbx.EvidenceResultInconclusive)
	}
	if !inconclusive {
		return nil
	}
	rows, err := q.ListInconclusiveStreaks(ctx, dbx.ListInconclusiveStreaksParams{
		TenantID:   pgUUID(tenantID),
		ControlIds: []pgtype.UUID{pgUUID(controlID)},
		AsOf:       pgTimestamptz(asOf),
	})
	if err != nil {
		return err
	}
	since := InconclusiveSinceByCell(rows)
	for i := range states {
		if states[i].Result != string(dbx.EvidenceResultInconclusive) {
			continue
		}
		key := uuid.Nil
		if states[i].ScopeCellID != nil {
			key = *states[i].ScopeCellID
		}
		if t, ok := since[key]; ok {
			states[i].InconclusiveSince = &t
		}
	}
	return nil
}

// InconclusiveSinceByCell keys ListInconclusiveStreaks rows by scope cell,
// uuid.Nil standing for the whole-tenant cell.
func InconclusiveSinceByCell(rows []dbx.ListInconclusiveStreaksRow) map[uuid.UUID]time.Time {
	out := make(map[uuid.UUID]time.Time, len(rows))
	for _, r := range rows {
		if !r.InconclusiveSince.Valid {
			continue
		}
		key := uuid.Nil
		if r.ScopeCellID.Valid {
			key = r.ScopeCellID.Bytes
		}
		out[key] = r.InconclusiveSince.Time
	}
	return out
}

// mustListCells reads the tenant's scope-cell universe via the resolver.
// Falls back to an empty universe when the resolver cannot enumerate (a
// malformed predicate over an empty universe simply matches nothing, which
// is the correct shape).
func mustListCells(ctx context.Context, e *Engine) []scope.Cell {
	type lister interface {
		ListCells(ctx context.Context) ([]scope.Cell, error)
	}
	if l, ok := e.cells.(lister); ok {
		cells, err := l.ListCells(ctx)
		if err == nil {
			return cells
		}
	}
	return nil
}

// stateFromRow converts a dbx.ControlEvaluation into the wire State.
func stateFromRow(r dbx.ControlEvaluation) State {
	st := State{
		ControlID:             uuid.UUID(r.ControlID.Bytes),
		Result:                string(r.Result),
		FreshnessStatus:       r.FreshnessStatus,
		EvidenceCountInWindow: int(r.EvidenceCountInWindow),
		Trigger:               r.Trigger,
	}
	if r.ScopeCellID.Valid {
		id := uuid.UUID(r.ScopeCellID.Bytes)
		st.ScopeCellID = &id
	}
	if r.LastObservedAt.Valid {
		t := r.LastObservedAt.Time
		st.LastObservedAt = &t
	}
	if r.EvaluatedAt.Valid {
		st.EvaluatedAt = r.EvaluatedAt.Time
	}
	if r.FreshnessClass != nil {
		st.FreshnessClass = *r.FreshnessClass
	}
	return st
}

// IsNotFound reports whether err is a not-found condition the HTTP layer
// should map to 404.
func IsNotFound(err error) bool {
	return errors.Is(err, ErrControlNotFound) || errors.Is(err, pgx.ErrNoRows)
}

// IsBadScopePredicate reports whether err is a malformed-?scope= condition
// the HTTP layer should map to 400.
func IsBadScopePredicate(err error) bool {
	if errors.Is(err, ErrBadScopePredicate) {
		return true
	}
	// scope.Evaluate returns plain fmt.Errorf("scope: ...") values without a
	// sentinel; match the prefix as a fallback so a predicate error never
	// surfaces as a 500.
	return err != nil && strings.HasPrefix(err.Error(), "scope: ")
}
