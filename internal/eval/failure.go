// failure.go — what a live evaluation that did not complete leaves behind
// (#3263): one control_evaluation_failures row per control, next to the last
// good state, deleted by the next success.
package eval

import (
	"context"
	"errors"
	"log/slog"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/mgoodric/security-atlas/internal/db/advisorylock"
	"github.com/mgoodric/security-atlas/internal/db/dbx"
)

// Failure reasons mirror the control_evaluation_failures.reason CHECK.
const (
	FailureTimeout     = "timeout"
	FailureUnevaluable = "unevaluable"
	FailureQuery       = "query_failed"
	FailureInternal    = "internal"
)

// failureMessages is the plain reason shown for each code. The error text is
// never stored or shown: it can quote values from an evidence payload.
var failureMessages = map[string]string{
	FailureTimeout:     "The evaluation ran past its time limit.",
	FailureUnevaluable: "The control's evidence query or settings cannot be evaluated as stored.",
	FailureQuery:       "An evidence query returned an error.",
	FailureInternal:    "The evaluation could not be completed.",
}

// FailureMessage is the plain reason for a stored failure code.
func FailureMessage(reason string) string {
	if m, ok := failureMessages[reason]; ok {
		return m
	}
	return failureMessages[FailureInternal]
}

// ErrTimeout marks an evidence query that ran past its time limit, in any
// language.
var ErrTimeout = errors.New("eval: evaluation timed out")

// timeoutError marks err as ErrTimeout without changing its message.
type timeoutError struct{ err error }

func (e timeoutError) Error() string   { return e.err.Error() }
func (e timeoutError) Unwrap() []error { return []error{e.err, ErrTimeout} }

func timedOut(err error) error { return timeoutError{err: err} }

// recordFailureTimeout bounds the write of a failure row. The evaluation's own
// context may already be spent, so the write does not use its deadline.
const recordFailureTimeout = 5 * time.Second

func failureReason(err error) string {
	switch {
	case errors.Is(err, ErrTimeout), errors.Is(err, context.DeadlineExceeded):
		return FailureTimeout
	case errors.Is(err, ErrUnevaluable):
		return FailureUnevaluable
	case errors.Is(err, ErrRegoQuery), errors.Is(err, ErrSQLQuery), errors.Is(err, ErrJSONPathQuery):
		return FailureQuery
	}
	return FailureInternal
}

// recoveryHook runs after a live run that cleared a recorded failure.
var recoveryHook func(ctx context.Context, pool *pgxpool.Pool, controlID uuid.UUID)

// SetRecoveryHook registers what to redo when a control that was failing to
// evaluate succeeds again. It is called from an init function, before any
// engine runs; internal/risk registers the residual recalculation (#3263).
func SetRecoveryHook(hook func(ctx context.Context, pool *pgxpool.Pool, controlID uuid.UUID)) {
	recoveryHook = hook
}

// recoveryTimeout bounds the hook, which the caller's deadline does not.
const recoveryTimeout = 30 * time.Second

// recovered runs the hook once the run that cleared the failure has committed.
func (e *Engine) recovered(ctx context.Context, controlID uuid.UUID) {
	if recoveryHook == nil {
		return
	}
	hctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), recoveryTimeout)
	defer cancel()
	recoveryHook(hctx, e.store.pool, controlID)
}

// lockFailure serialises, until tx ends, the two writers of one control's
// failure row. Both take it before writing: the recorder's check for a newer
// run then sees any run whose clear went first.
func lockFailure(ctx context.Context, tx pgx.Tx, tenantID, controlID uuid.UUID) error {
	return advisorylock.LockText(ctx, tx, advisorylock.ControlEvaluationFailure, tenantID.String()+"|"+controlID.String())
}

// recordFailure marks the control as failing to evaluate. It records nothing
// for a control that does not exist, for a caller that gave up, or for a
// replay of a past instant, which says nothing about the control now, or for a
// run that a newer evaluation has overtaken. A failure to write is logged: the caller still gets the evaluation's error.
func (e *Engine) recordFailure(ctx context.Context, controlID uuid.UUID, trigger string, asOf, started time.Time, cause error) {
	if errors.Is(cause, ErrControlNotFound) || errors.Is(ctx.Err(), context.Canceled) || asOf.Before(time.Now()) {
		return
	}
	wctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), recordFailureTimeout)
	defer cancel()
	err := e.store.inTx(wctx, func(ctx context.Context, q *dbx.Queries, tx pgx.Tx, tenantID uuid.UUID) error {
		if err := lockFailure(ctx, tx, tenantID, controlID); err != nil {
			return err
		}
		return q.RecordControlEvaluationFailure(ctx, dbx.RecordControlEvaluationFailureParams{
			TenantID:  pgUUID(tenantID),
			ControlID: pgUUID(controlID),
			Reason:    failureReason(cause),
			Trigger:   trigger,
			// Read here, so the wait for the transaction counts.
			RunSeconds: time.Since(started).Seconds(),
		})
	})
	if err != nil {
		slog.WarnContext(ctx, "eval: record evaluation failure", "control_id", controlID, "err", err.Error())
	}
}

// Failure is a control's latest live evaluation not completing.
type Failure struct {
	Reason  string `json:"reason"`
	Message string `json:"message"`
	// FailedAt is the latest failed run; Since is the first since the last
	// success.
	FailedAt time.Time `json:"failed_at"`
	Since    time.Time `json:"failing_since"`
}

// NewFailure builds the Failure a stored row describes.
func NewFailure(reason string, failedAt, since time.Time) *Failure {
	return &Failure{Reason: reason, Message: FailureMessage(reason), FailedAt: failedAt.UTC(), Since: since.UTC()}
}

// loadFailure returns the control's failure, or nil when its latest live
// evaluation completed.
func loadFailure(ctx context.Context, q *dbx.Queries, tenantID, controlID uuid.UUID) (*Failure, error) {
	row, err := q.GetControlEvaluationFailure(ctx, dbx.GetControlEvaluationFailureParams{
		TenantID:  pgUUID(tenantID),
		ControlID: pgUUID(controlID),
	})
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return NewFailure(row.Reason, row.FailedAt.Time, row.FirstFailedAt.Time), nil
}

// EvaluationFailure returns the control's failure, or nil when its latest live
// evaluation completed.
func (e *Engine) EvaluationFailure(ctx context.Context, controlID uuid.UUID) (*Failure, error) {
	var out *Failure
	err := e.store.inTx(ctx, func(ctx context.Context, q *dbx.Queries, _ pgx.Tx, tenantID uuid.UUID) error {
		f, err := loadFailure(ctx, q, tenantID, controlID)
		out = f
		return err
	})
	if err != nil {
		return nil, err
	}
	return out, nil
}

// expireFreshness turns 'fresh' to 'stale' on states whose newest evidence is
// past the window, the rule control_current_freshness applies in SQL. A live
// read needs it because nothing rewrites the stored value until an evaluation
// succeeds.
func expireFreshness(states []State, now time.Time) {
	for i := range states {
		s := &states[i]
		maxAge, _ := freshnessMaxAge(s.FreshnessClass)
		if s.FreshnessStatus == FreshnessFresh && s.LastObservedAt != nil && s.LastObservedAt.Before(now.Add(-maxAge)) {
			s.FreshnessStatus = FreshnessStale
		}
	}
}
