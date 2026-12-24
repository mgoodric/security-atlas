package notes

// Audit findings (#3385). A finding is a shared root note with scope_type
// 'finding'. Its severity and close are append-only audit_finding_events rows;
// the current severity is the latest rating.

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"

	"github.com/mgoodric/security-atlas/internal/db/advisorylock"
	"github.com/mgoodric/security-atlas/internal/db/dbx"
	"github.com/mgoodric/security-atlas/internal/identity"
)

// Finding event kinds, mirroring audit_finding_events_kind_chk.
const (
	KindSeverity = "severity"
	KindClosed   = "closed"
)

// MaxReasonRunes mirrors audit_finding_events_reason_chk.
const MaxReasonRunes = 500

// Errors returned by RecordFindingEvent.
var (
	ErrNotFinding      = errors.New("auditnotes: note is not a finding")
	ErrFindingDenied   = errors.New("auditnotes: not allowed to rate or close this finding")
	ErrAlreadyClosed   = errors.New("auditnotes: finding is already closed")
	ErrSeverityFixed   = errors.New("auditnotes: a closed finding's severity is fixed")
	ErrInvalidKind     = errors.New("auditnotes: invalid finding event kind")
	ErrInvalidSeverity = errors.New("auditnotes: invalid severity")
	ErrReasonRequired  = errors.New("auditnotes: a reason is required")
	ErrReasonTooLong   = errors.New("auditnotes: reason is too long")
)

// severityRank orders the bands; a higher number is less severe.
var severityRank = map[string]int{"P0": 0, "P1": 1, "P2": 2, "P3": 3}

// FindingEvent is one rating or close.
type FindingEvent struct {
	Kind      string
	Severity  string // empty on a close
	Reason    string
	Actor     string
	CreatedAt time.Time
}

// FindingState is what a finding's events add up to.
type FindingState struct {
	Severity string     // empty until rated
	ClosedAt *time.Time // nil while open
	History  []FindingEvent
}

// FindingActor is who is recording an event. The caller decides IsAdmin and
// which periods the user is an assigned auditor of; the finding's author is
// read from the note.
type FindingActor struct {
	UserID          string
	IsAdmin         bool
	AssignedPeriods map[uuid.UUID]bool
}

// MayRecord reports whether a may rate or close the finding n: an admin, the
// finding's author, or an auditor assigned to its audit period.
func (a FindingActor) MayRecord(n Note) bool {
	return a.IsAdmin || samePrincipal(a.UserID, n.AuthorUserID) || a.AssignedPeriods[n.AuditPeriodID]
}

// samePrincipal matches a user stored as "user:<uuid>" with the same user
// stored as "<uuid>". Other principals match exactly.
func samePrincipal(a, b string) bool {
	if a == b {
		return a != ""
	}
	ua, okA := identity.UserID(a)
	ub, okB := identity.UserID(b)
	return okA && okB && ua == ub
}

// IsFinding reports whether n can carry a severity and a close.
func IsFinding(n Note) bool {
	return n.ScopeType == "finding" && n.ParentNoteID == nil && n.Visibility == VisibilityShared
}

// FindingEventInput is one event to record.
type FindingEventInput struct {
	Kind     string
	Severity string
	Reason   string
}

func (in FindingEventInput) validate() error {
	switch in.Kind {
	case KindSeverity:
		if _, ok := severityRank[in.Severity]; !ok {
			return ErrInvalidSeverity
		}
	case KindClosed:
		if in.Severity != "" {
			return ErrInvalidSeverity
		}
		if in.Reason == "" {
			return ErrReasonRequired
		}
	default:
		return ErrInvalidKind
	}
	if utf8.RuneCountInString(in.Reason) > MaxReasonRunes {
		return ErrReasonTooLong
	}
	return nil
}

// checkAgainst applies the rules that depend on what is already recorded: one
// close, one rating after it for a finding closed unrated, and a reason for
// lowering a severity (it can take the finding out of
// the SLA metric).
func (in FindingEventInput) checkAgainst(state FindingState) error {
	if in.Kind == KindClosed && state.ClosedAt != nil {
		return ErrAlreadyClosed
	}
	if in.Kind == KindSeverity && state.ClosedAt != nil && state.Severity != "" {
		return ErrSeverityFixed
	}
	if in.Kind == KindSeverity && state.Severity != "" &&
		severityRank[in.Severity] > severityRank[state.Severity] && in.Reason == "" {
		return ErrReasonRequired
	}
	return nil
}

func foldFindingEvents(events []FindingEvent) FindingState {
	state := FindingState{History: events}
	for _, e := range events {
		switch e.Kind {
		case KindSeverity:
			state.Severity = e.Severity
		case KindClosed:
			at := e.CreatedAt
			state.ClosedAt = &at
		}
	}
	return state
}

// RecordFindingEvent rates or closes a finding and returns its new state. A
// note the actor cannot read, or one of another tenant, is ErrNotFound.
func (s *Store) RecordFindingEvent(ctx context.Context, noteID uuid.UUID, actor FindingActor, in FindingEventInput) (FindingState, error) {
	in.Reason = strings.TrimSpace(in.Reason)
	if err := in.validate(); err != nil {
		return FindingState{}, err
	}
	var out FindingState
	err := s.inTx(ctx, func(ctx context.Context, tx pgx.Tx, tenantID uuid.UUID) error {
		q := dbx.New(tx)
		row, err := q.GetAuditNoteByIDForReader(ctx, dbx.GetAuditNoteByIDForReaderParams{
			TenantID:     pgUUID(tenantID),
			ID:           pgUUID(noteID),
			AuthorUserID: actor.UserID,
		})
		if errors.Is(err, pgx.ErrNoRows) {
			return ErrNotFound
		}
		if err != nil {
			return fmt.Errorf("auditnotes: finding lookup: %w", err)
		}
		note := noteFromRow(row)
		if !IsFinding(note) {
			return ErrNotFinding
		}
		if !actor.MayRecord(note) {
			return ErrFindingDenied
		}
		// Two ratings at once must not both read the old severity, or a
		// lowering could be recorded without its reason.
		if err := advisorylock.LockText(ctx, tx, advisorylock.AuditFinding, noteID.String()); err != nil {
			return fmt.Errorf("auditnotes: finding lock: %w", err)
		}
		states, err := findingStates(ctx, q, tenantID, []uuid.UUID{noteID})
		if err != nil {
			return err
		}
		if err := in.checkAgainst(states[noteID]); err != nil {
			return err
		}
		params := dbx.InsertFindingEventParams{
			ID:       pgUUID(uuid.New()),
			TenantID: pgUUID(tenantID),
			NoteID:   pgUUID(noteID),
			Kind:     in.Kind,
			Actor:    actor.UserID,
		}
		if in.Severity != "" {
			params.Severity = &in.Severity
		}
		if in.Reason != "" {
			params.Reason = &in.Reason
		}
		if err := q.InsertFindingEvent(ctx, params); err != nil {
			return fmt.Errorf("auditnotes: record finding event: %w", err)
		}
		states, err = findingStates(ctx, q, tenantID, []uuid.UUID{noteID})
		if err != nil {
			return err
		}
		out = states[noteID]
		return nil
	})
	return out, err
}

// FindingStates returns the state of each id that has any event. Ids with
// none are absent: unrated and open.
func (s *Store) FindingStates(ctx context.Context, noteIDs []uuid.UUID) (map[uuid.UUID]FindingState, error) {
	var out map[uuid.UUID]FindingState
	err := s.inTx(ctx, func(ctx context.Context, tx pgx.Tx, tenantID uuid.UUID) error {
		var err error
		out, err = findingStates(ctx, dbx.New(tx), tenantID, noteIDs)
		return err
	})
	return out, err
}

func findingStates(ctx context.Context, q *dbx.Queries, tenantID uuid.UUID, noteIDs []uuid.UUID) (map[uuid.UUID]FindingState, error) {
	ids := make([]pgtype.UUID, len(noteIDs))
	for i, id := range noteIDs {
		ids[i] = pgUUID(id)
	}
	rows, err := q.ListFindingEvents(ctx, dbx.ListFindingEventsParams{TenantID: pgUUID(tenantID), NoteIds: ids})
	if err != nil {
		return nil, fmt.Errorf("auditnotes: finding events: %w", err)
	}
	events := map[uuid.UUID][]FindingEvent{}
	for _, r := range rows {
		e := FindingEvent{Kind: r.Kind, Actor: r.Actor, CreatedAt: r.CreatedAt.Time}
		if r.Severity != nil {
			e.Severity = *r.Severity
		}
		if r.Reason != nil {
			e.Reason = *r.Reason
		}
		id := uuid.UUID(r.NoteID.Bytes)
		events[id] = append(events[id], e)
	}
	out := make(map[uuid.UUID]FindingState, len(events))
	for id, ev := range events {
		out[id] = foldFindingEvents(ev)
	}
	return out, nil
}
