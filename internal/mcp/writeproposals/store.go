// Package writeproposals implements the slice-173 store layer for the
// MCP-write Pattern A (draft-then-confirm) HITL flow.
//
// Every AI-driven write that reaches the platform first lands here as a
// `mcp_write_proposals` row with state='ai_proposed' (alongside the AI-
// assist provenance — model name + version + the ai_assisted=true flag).
// A separate confirm step flips the row to state='applied' AND records
// the human approver in the same UPDATE; the schema-level CHECK
// `mcp_wp_ai_assist_invariant` guarantees that flip is impossible without
// human_approver set.
//
// The constitutional contract (CLAUDE.md §"AI-assist boundary (hard)")
// is satisfied by the conjunction of:
//
//   1. The store creates proposals only — it does NOT call the canonical
//      write paths. The Confirm() entrypoint dispatches to a typed
//      Applier supplied by the caller; the applier executes the
//      canonical platform write under the operator's tenant context.
//   2. The DB CHECK `mcp_wp_ai_assist_invariant` rejects any row that
//      claims human approval without a human_approver UUID.
//   3. The state CHECK rejects every state outside ai_proposed | applied
//      | rejected | withdrawn; no "edited" state exists, so the LLM cannot mutate
//      a proposal after the operator has reviewed it.
//
// This package is a pure DB layer. Tool-level concerns (which write tools
// exist, what their input schema is) live in internal/mcp/tools/. HTTP-
// level concerns (route wiring, auth gating) live in
// internal/api/mcpwriteproposals/.

package writeproposals

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"slices"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/mgoodric/security-atlas/internal/approval"
	"github.com/mgoodric/security-atlas/internal/db/advisorylock"
	"github.com/mgoodric/security-atlas/internal/db/dbx"
	"github.com/mgoodric/security-atlas/internal/evidence/ingest"
	"github.com/mgoodric/security-atlas/internal/evidence/redact"
	"github.com/mgoodric/security-atlas/internal/tenancy"
)

// State constants mirror the mcp_write_proposals.state CHECK enum.
const (
	StateAIProposed = "ai_proposed"
	StateApplied    = "applied"
	StateRejected   = "rejected"
	StateWithdrawn  = "withdrawn"
)

// ToolName enum — must mirror migrations/sql/20260520030000_mcp_write_proposals.sql
// CHECK (`mcp_wp_tool_name_check`). Add a value here AND in the migration
// when a new write tool ships.
const (
	ToolCreateRisk          = "create_risk"
	ToolUpdateControlState  = "update_control_state"
	ToolPushEvidence        = "push_evidence"
	ToolUpdateRiskTreatment = "update_risk_treatment"
	// #1748: hierarchy links between existing risks.
	ToolLinkChildRisks  = "link_child_risks"
	ToolUnlinkChildRisk = "unlink_child_risk"
)

// AllowedTools is the canonical set of MCP write tools allowed to file a
// proposal. The Store.Create entrypoint validates against this slice
// before round-tripping to the DB so a typo surfaces as a clean store
// error rather than a 23514 (check_violation).
var AllowedTools = map[string]bool{
	ToolCreateRisk:          true,
	ToolUpdateControlState:  true,
	ToolPushEvidence:        true,
	ToolUpdateRiskTreatment: true,
	ToolLinkChildRisks:      true,
	ToolUnlinkChildRisk:     true,
}

// Anti-criterion P0-A5: per-(tenant, user) cap on pending proposals.
// Default 5 — tighter than the read-tool cap (slice 145 concurrency cap).
// Configurable at construction time via WithPendingCap.
const DefaultPendingCap = 5

// Errors. ErrNotFound mirrors slice-021's exception.ErrNotFound shape so
// the HTTP layer can translate uniformly. ErrWrongState fires when a
// confirm/reject lands on a non-ai_proposed row (terminal idempotency).
// ErrPendingCapExceeded enforces P0-A5.
var (
	ErrNotFound           = errors.New("mcp write proposal not found")
	ErrWrongState         = errors.New("mcp write proposal not in expected state")
	ErrUnknownTool        = errors.New("unknown mcp write tool")
	ErrPendingCapExceeded = errors.New("pending mcp write proposal cap exceeded for caller")
	ErrInvalidInput       = errors.New("invalid mcp write proposal input")
	ErrReviewChanged      = errors.New("this changed since you opened it")
	ErrNotOwner           = errors.New("only the person who filed a proposal can withdraw it")
	ErrEvidenceRecorded   = errors.New("the evidence this proposal wrote is already recorded")
)

// Proposal is the canonical row shape. Mirrors the DB column set 1:1.
//
// CreatedBy and HumanApprover are TEXT in the DB because v1's
// credstore.Credential.ID is a token-shaped string ("key_..."), not
// a UUID. Slice 034 (OIDC RP + local users) will populate these from
// the IdP's user id; the column type stays TEXT to absorb both shapes
// without another migration.
type Proposal struct {
	ID             uuid.UUID
	TenantID       uuid.UUID
	ToolName       string
	ToolInput      json.RawMessage
	State          string
	AIAssisted     bool
	AIModelName    string
	AIModelVersion string
	HumanApproved  bool
	HumanApprover  *string
	AppliedAt      *time.Time
	AppliedSubject *string
	RejectedAt     *time.Time
	RejectReason   *string
	CreatedBy      string
	CreatedAt      time.Time
	UpdatedAt      time.Time
	// CreatedByPrincipal is nil on rows filed before #3228.
	CreatedByPrincipal *string
	WithdrawnAt        *time.Time
	// Confirmer is the person confirming the proposal, set only on the
	// Proposal Confirm hands an Applier (not stored). An applier whose
	// write is an approval applies the approval rule to it (#2105).
	Confirmer Confirmer
}

// Confirmer names who confirms a proposal. Approver is what the approval
// rule checks. Principal is who the confirmer is, recorded as the actor of
// the write (and the proposer of a proposed acceptance): REST computes it
// with credstore.PrincipalOf, and the confirm handler passes the same
// value, so a write's actor does not depend on which surface made it
// (#2371).
type Confirmer struct {
	approval.Approver
	Principal string
	// ReviewVersion, when set, is the Review.Version the person was shown:
	// confirm refuses with ErrReviewChanged if the review now differs.
	ReviewVersion string
}

// Actor is the confirmer's principal, falling back to the credential id
// for a caller that named none (Store.Confirm).
func (c Confirmer) Actor() string {
	if c.Principal != "" {
		return c.Principal
	}
	return c.CredentialID
}

// CreateInput captures the tool-handler-supplied fields. The store fills
// in id, state, ai_assisted, created_at, updated_at.
type CreateInput struct {
	ToolName       string
	ToolInput      json.RawMessage
	AIModelName    string
	AIModelVersion string
	CreatedBy      string
	// Principal is credstore.PrincipalOf the filer, the same across that
	// person's tokens. Empty falls back to CreatedBy.
	Principal string
}

// Owner names the caller for the rules about a proposal being their own.
type Owner struct {
	CredentialID string
	Principal    string
	// UserID is the users(id) behind the credential, uuid.Nil for a machine.
	UserID uuid.UUID
}

// owns reports whether o filed p: the same principal, or, for a row filed
// before principals were recorded, the same credential.
func (o Owner) owns(p Proposal) bool {
	if p.CreatedByPrincipal != nil {
		return *p.CreatedByPrincipal == o.Principal
	}
	return p.CreatedBy == o.CredentialID
}

// userUUID is the confirmer's users(id), uuid.Nil for a machine.
func (c Confirmer) userUUID() uuid.UUID {
	id, _ := uuid.Parse(c.UserID)
	return id
}

// WrongStateError is the ErrWrongState of a proposal already decided or
// withdrawn: State is what it is now.
type WrongStateError struct{ State string }

func (e *WrongStateError) Error() string { return ErrWrongState.Error() + ": " + e.State }

// Unwrap lets errors.Is match ErrWrongState.
func (e *WrongStateError) Unwrap() error { return ErrWrongState }

func wrongState(state string) error { return &WrongStateError{State: state} }

// Applier executes the canonical platform write that a confirmed proposal
// implies. Implementations live alongside their respective domain stores;
// the HTTP handler wires them up via Store.WithApplier.
//
// Apply MUST be idempotent: a second invocation with the same proposal
// argument should produce the same outcome (no duplicate rows, no error
// distinct from the first call). The store enforces single-shot apply at
// the state-machine layer (state=applied is terminal); idempotency here
// is defense-in-depth against a race between two confirm requests landing
// at the same time (e.g., operator double-click).
//
// Apply receives the proposal AFTER the state has been flipped to applied
// in the same transaction. Returning an error rolls the transaction back,
// so the proposal stays at state=ai_proposed and the caller can retry.
//
// The string return is the canonical-row id that the write produced
// (e.g., the created risk's UUID, the inserted evidence record's id).
// Stored in mcp_write_proposals.applied_subject for forensic traceback.
type Applier func(ctx context.Context, tx pgx.Tx, p Proposal) (string, error)

// proposalColumns is the column list scanProposal reads, in its order.
const proposalColumns = `id, tenant_id, tool_name, tool_input, state,
	ai_assisted, ai_model_name, ai_model_version,
	human_approved, human_approver,
	applied_at, applied_subject,
	rejected_at, reject_reason,
	created_by, created_at, updated_at,
	created_by_principal, withdrawn_at`

// Check refuses, when a proposal is filed, input its Applier would refuse.
// It runs in a transaction that is always rolled back (#3228).
type Check func(ctx context.Context, tx pgx.Tx, p Proposal) error

// dryRun is the Check that runs apply itself, so filing and confirming
// cannot disagree. Only for an applier whose every write is on tx. The
// confirmer is not known when a proposal is filed, so a stand-in person
// takes its place; rules about who confirms are applied at confirm.
func dryRun(apply Applier) Check {
	return func(ctx context.Context, tx pgx.Tx, p Proposal) error {
		someone := uuid.NewString()
		p.Confirmer = Confirmer{
			Approver:  approval.Approver{UserID: someone, CredentialID: someone},
			Principal: someone,
		}
		_, err := apply(ctx, tx, p)
		return err
	}
}

// Store is the DB layer for mcp_write_proposals.
type Store struct {
	pool     *pgxpool.Pool
	appliers map[string]Applier
	// trials run an applier in a transaction that is rolled back, to show
	// what it would store (#3229). Unlike the applier, a trial has no
	// effect outside that transaction.
	trials map[string]Applier
	// recorded redacts a proposed record to compare it with a stored one.
	recorded EvidenceProcessor
	// warm loads what a trial or a confirm would otherwise look up on a second
	// connection while it holds its own.
	warm   map[string]func(context.Context, Proposal)
	checks map[string]Check
	// rules redacts the payload a reader is shown (Shown).
	rules      redact.Lookup
	pendingCap int
	switches   Switches
}

// NewStore constructs a Store wired against the given pool. Use
// Store.WithApplier to register the per-tool apply func, and
// Store.WithPendingCap to override the default per-user cap.
func NewStore(pool *pgxpool.Pool) *Store {
	return &Store{
		pool:       pool,
		appliers:   make(map[string]Applier),
		trials:     make(map[string]Applier),
		warm:       make(map[string]func(context.Context, Proposal)),
		checks:     make(map[string]Check),
		pendingCap: DefaultPendingCap,
	}
}

// WithApplier registers an Applier for a given tool_name. Returns the
// store for chaining. Calling WithApplier twice for the same tool_name
// replaces the prior applier and drops its Check.
func (s *Store) WithApplier(toolName string, fn Applier) *Store {
	s.appliers[toolName] = fn
	delete(s.checks, toolName)
	delete(s.trials, toolName)
	return s
}

// WithCheck registers the filing check of a tool_name.
func (s *Store) WithCheck(toolName string, fn Check) *Store {
	s.checks[toolName] = fn
	return s
}

// WithPendingCap overrides the per-(tenant, person) pending-proposal
// cap (default 5). Pass 0 or negative to disable the cap entirely
// (NOT recommended outside test fixtures).
func (s *Store) WithPendingCap(n int) *Store {
	s.pendingCap = n
	return s
}

// PendingCap returns the configured per-user pending cap.
func (s *Store) PendingCap() int { return s.pendingCap }

// Create inserts a new proposal in state=ai_proposed.
//
// Errors:
//   - ErrUnknownTool when tool_name is not in AllowedTools (defense-in-depth
//     ahead of the DB CHECK).
//   - ErrInvalidInput when required fields are zero-valued.
//   - ErrPendingCapExceeded when the caller already has pendingCap pending
//     proposals on this tenant.
func (s *Store) Create(ctx context.Context, in CreateInput) (Proposal, error) {
	if !AllowedTools[in.ToolName] {
		return Proposal{}, fmt.Errorf("%w: %s", ErrUnknownTool, in.ToolName)
	}
	if len(in.ToolInput) == 0 || strings.TrimSpace(string(in.ToolInput)) == "" {
		return Proposal{}, fmt.Errorf("%w: tool_input is required", ErrInvalidInput)
	}
	if in.AIModelName == "" {
		return Proposal{}, fmt.Errorf("%w: ai_model_name is required", ErrInvalidInput)
	}
	if in.AIModelVersion == "" {
		return Proposal{}, fmt.Errorf("%w: ai_model_version is required", ErrInvalidInput)
	}
	if in.CreatedBy == "" {
		return Proposal{}, fmt.Errorf("%w: created_by is required", ErrInvalidInput)
	}
	// Reject malformed JSON early so the DB never sees it.
	if !json.Valid(in.ToolInput) {
		return Proposal{}, fmt.Errorf("%w: tool_input is not valid JSON", ErrInvalidInput)
	}
	if err := validateToolInput(in.ToolName, in.ToolInput); err != nil {
		return Proposal{}, err
	}

	principal := in.Principal
	if principal == "" {
		principal = in.CreatedBy
	}
	if err := s.check(ctx, in); err != nil {
		return Proposal{}, err
	}

	var out Proposal
	err := s.inTx(ctx, func(ctx context.Context, tx pgx.Tx, tenantUUID uuid.UUID) error {
		// The cap is per (tenant_id, person), so a renewed token does
		// not reset it (#3228): one operator hammering a tenant can't
		// drown the approval queue. P0-A5. The lock is held to commit,
		// so one person's filings count and insert one at a time.
		if s.pendingCap > 0 {
			if err := advisorylock.LockText(ctx, tx, advisorylock.MCPProposalCap,
				tenantUUID.String()+":"+principal); err != nil {
				return fmt.Errorf("lock pending cap: %w", err)
			}
			var count int
			if err := tx.QueryRow(ctx, `
				SELECT COUNT(*) FROM mcp_write_proposals
				WHERE tenant_id = $1 AND state = 'ai_proposed'
					AND (created_by_principal = $2 OR (created_by_principal IS NULL AND created_by = $3))
			`, tenantUUID, principal, in.CreatedBy).Scan(&count); err != nil {
				return fmt.Errorf("count pending: %w", err)
			}
			if count >= s.pendingCap {
				return ErrPendingCapExceeded
			}
		}
		row := tx.QueryRow(ctx, `
			INSERT INTO mcp_write_proposals (
				tenant_id, tool_name, tool_input,
				ai_model_name, ai_model_version,
				created_by, created_by_principal
			)
			VALUES ($1, $2, $3, $4, $5, $6, $7)
			RETURNING `+proposalColumns+`
		`, tenantUUID, in.ToolName, []byte(in.ToolInput),
			in.AIModelName, in.AIModelVersion,
			in.CreatedBy, principal)
		return scanProposal(row, &out)
	})
	if err != nil {
		return Proposal{}, refusedValue(ctx, in.ToolInput, err)
	}
	return out, nil
}

// check runs the tool's filing check and rolls back whatever it wrote.
func (s *Store) check(ctx context.Context, in CreateInput) error {
	check, ok := s.checks[in.ToolName]
	if !ok {
		return nil
	}
	rollback := errors.New("filing check: roll back")
	err := s.inTx(ctx, func(ctx context.Context, tx pgx.Tx, tenantUUID uuid.UUID) error {
		if err := check(ctx, tx, Proposal{
			ID:        uuid.New(),
			TenantID:  tenantUUID,
			ToolName:  in.ToolName,
			ToolInput: in.ToolInput,
			CreatedBy: in.CreatedBy,
		}); err != nil {
			return err
		}
		return rollback
	})
	if errors.Is(err, rollback) {
		return nil
	}
	return refusedValue(ctx, in.ToolInput, err)
}

// refusedValue reports a value the database refused (SQLSTATE class 22,
// data exception, or 23, integrity constraint) as bad input rather than a
// server fault. The database's own message goes to the log, not to the
// caller, who is told the tool_input field where it is known.
func refusedValue(ctx context.Context, input json.RawMessage, err error) error {
	var pgErr *pgconn.PgError
	if !errors.As(err, &pgErr) || (!strings.HasPrefix(pgErr.Code, "22") && !strings.HasPrefix(pgErr.Code, "23")) {
		return err
	}
	slog.WarnContext(ctx, "mcp proposal: the database refused a value",
		"sqlstate", pgErr.Code, "constraint", pgErr.ConstraintName, "column", pgErr.ColumnName,
		"error", err.Error())
	what := pgErr.ConstraintName
	if what == "" {
		what = "SQLSTATE " + pgErr.Code
	}
	where := "tool_input"
	if field := refusedField(pgErr, input); field != "" {
		where += "." + field
	}
	return fmt.Errorf("%w: the database refused a value in %s (%s)", ErrInvalidInput, where, what)
}

// refusedField is the tool_input field pgErr is about, "" when unknown. The
// database names a column only for some refusals, and none for text holding
// a NUL character, which it cannot store (22021 in a text column, 22P05 in
// jsonb).
func refusedField(pgErr *pgconn.PgError, input json.RawMessage) string {
	var v any
	if err := json.Unmarshal(input, &v); err != nil {
		return ""
	}
	if fields, ok := v.(map[string]any); ok {
		if _, named := fields[pgErr.ColumnName]; named {
			return pgErr.ColumnName
		}
	}
	if pgErr.Code != "22021" && pgErr.Code != "22P05" {
		return ""
	}
	return nulField(v)
}

// nulField is the dotted path of the first string in v holding a NUL.
func nulField(v any) string {
	switch t := v.(type) {
	case map[string]any:
		for _, k := range slices.Sorted(maps.Keys(t)) {
			if s, ok := t[k].(string); ok && strings.ContainsRune(s, 0) {
				return k
			}
			if inner := nulField(t[k]); inner != "" {
				return k + "." + inner
			}
		}
	case []any:
		for _, e := range t {
			if s, ok := e.(string); ok && strings.ContainsRune(s, 0) {
				return "[]"
			}
			if inner := nulField(e); inner != "" {
				return inner
			}
		}
	}
	return ""
}

// Get fetches one proposal by id. RLS scopes the lookup to the caller's
// tenant; cross-tenant access returns ErrNotFound (RLS hides the row).
func (s *Store) Get(ctx context.Context, id uuid.UUID) (Proposal, error) {
	var out Proposal
	err := s.inTx(ctx, func(ctx context.Context, tx pgx.Tx, _ uuid.UUID) error {
		row := tx.QueryRow(ctx, `
			SELECT `+proposalColumns+`
			FROM mcp_write_proposals
			WHERE id = $1
		`, id)
		if err := scanProposal(row, &out); err != nil {
			if errors.Is(err, pgx.ErrNoRows) {
				return ErrNotFound
			}
			return err
		}
		return nil
	})
	return out, err
}

// ListFilter captures the optional filters supported by Store.List.
type ListFilter struct {
	State    string // optional; empty returns all states
	ToolName string // optional; empty returns all tool names
	Owner    *Owner // optional; nil returns everyone's
}

// List returns proposals scoped to the caller's tenant (via RLS), filtered
// by the supplied criteria. Ordering: newest-first (created_at DESC).
func (s *Store) List(ctx context.Context, f ListFilter) ([]Proposal, error) {
	var out []Proposal
	err := s.inTx(ctx, func(ctx context.Context, tx pgx.Tx, _ uuid.UUID) error {
		args := []any{}
		var sb strings.Builder
		sb.WriteString(`
			SELECT ` + proposalColumns + `
			FROM mcp_write_proposals
			WHERE 1=1`)
		if f.State != "" {
			args = append(args, f.State)
			fmt.Fprintf(&sb, " AND state = $%d", len(args))
		}
		if f.ToolName != "" {
			args = append(args, f.ToolName)
			fmt.Fprintf(&sb, " AND tool_name = $%d", len(args))
		}
		if f.Owner != nil {
			args = append(args, f.Owner.Principal, f.Owner.CredentialID)
			fmt.Fprintf(&sb, " AND (created_by_principal = $%d OR (created_by_principal IS NULL AND created_by = $%d))",
				len(args)-1, len(args))
		}
		sb.WriteString(" ORDER BY created_at DESC LIMIT 500")
		rows, err := tx.Query(ctx, sb.String(), args...)
		if err != nil {
			return fmt.Errorf("list: %w", err)
		}
		defer rows.Close()
		for rows.Next() {
			var p Proposal
			if err := scanProposal(rows, &p); err != nil {
				return err
			}
			out = append(out, p)
		}
		return rows.Err()
	})
	return out, err
}

// Confirm flips a proposal from ai_proposed to applied. The supplied
// Applier executes inside the same transaction as the state flip; if
// Applier returns an error the proposal stays at ai_proposed and the
// caller can retry.
//
// `approver` is the credential or user id the operator is acting as
// (TEXT in the DB; v1 = credstore.Credential.ID; post-slice-034 = OIDC
// user id). Empty string is rejected so the schema-level invariant
// `(ai_assisted=true AND human_approved=true) → human_approver IS NOT
// NULL` is honored.
//
// Errors:
//   - ErrNotFound when the proposal does not exist (or RLS hides it).
//   - ErrWrongState when the proposal is already applied or rejected.
//   - ErrUnknownTool when no Applier is registered for the proposal's
//     tool_name (caller mis-wired the store).
func (s *Store) Confirm(ctx context.Context, id uuid.UUID, approver string) (Proposal, error) {
	return s.ConfirmAs(ctx, id, approver, Confirmer{Approver: approval.Approver{CredentialID: approver}})
}

// ConfirmAs is Confirm with the confirming person named: by.UserID is the
// users(id) behind the confirming credential, empty for a machine, and
// by.Principal its credstore.PrincipalOf. The Applier sees it as
// Proposal.Confirmer (#2105). approver is still what human_approver
// records.
func (s *Store) ConfirmAs(ctx context.Context, id uuid.UUID, approver string, by Confirmer) (Proposal, error) {
	if approver == "" {
		return Proposal{}, fmt.Errorf("%w: approver is required", ErrInvalidInput)
	}
	p, err := s.Get(ctx, id)
	if err != nil {
		return Proposal{}, err
	}
	// A proposal into a switched-off module stays pending (#2175).
	if s.switches != nil {
		if err := s.moduleOff(ctx, p); err != nil {
			return Proposal{}, err
		}
	}
	// As a review does: load the evidence kind before the transaction. When
	// the load succeeds, looking it up needs no second connection while this
	// holds one.
	if warm, ok := s.warm[p.ToolName]; ok {
		warm(ctx, p)
	}
	var out Proposal
	// Evidence events wait here until the record is committed.
	ctx, evidence := ingest.WithAuditOutbox(ctx)
	err = s.inTx(ctx, func(ctx context.Context, tx pgx.Tx, tenantUUID uuid.UUID) error {
		// Lock the row for update so concurrent confirms don't both
		// claim the apply slot. The state machine + Applier idempotency
		// guarantee final consistency, but locking eliminates the
		// rare double-apply window.
		var current Proposal
		row := tx.QueryRow(ctx, `
			SELECT `+proposalColumns+`
			FROM mcp_write_proposals
			WHERE id = $1
			FOR UPDATE
		`, id)
		if err := scanProposal(row, &current); err != nil {
			if errors.Is(err, pgx.ErrNoRows) {
				return ErrNotFound
			}
			return err
		}
		if current.State != StateAIProposed {
			return wrongState(current.State)
		}
		applier, ok := s.appliers[current.ToolName]
		if !ok {
			return fmt.Errorf("%w: no applier registered for %s", ErrUnknownTool, current.ToolName)
		}
		// Stage the human-approval fields BEFORE running the applier
		// so the apply step sees a fully-approved row. We re-fetch
		// post-update for the return shape.
		now := time.Now().UTC()
		current.Confirmer = by
		var (
			subject  string
			applyErr error
		)
		if by.ReviewVersion == "" {
			subject, applyErr = applier(ctx, tx, current)
		} else {
			// The same run a review shows, on the records as they are now,
			// held until the commit.
			var got outcome
			got, err := effect(ctx, tx, tenantUUID, current, applier)
			if err != nil {
				return err
			}
			if got.refused == nil && got.review.Version != by.ReviewVersion {
				return ErrReviewChanged
			}
			subject, applyErr = got.subject, got.refused
		}
		if applyErr != nil {
			return fmt.Errorf("apply: %w", refusedValue(ctx, current.ToolInput, applyErr))
		}
		row = tx.QueryRow(ctx, `
			UPDATE mcp_write_proposals
			SET
				state = 'applied',
				human_approved = TRUE,
				human_approver = $2,
				applied_at = $3,
				applied_subject = $4,
				updated_at = $3
			WHERE id = $1
			RETURNING `+proposalColumns+`
		`, id, approver, now, nullableSubject(subject))
		if err := scanProposal(row, &out); err != nil {
			return err
		}
		return auditDecision(ctx, tx, tenantUUID, AuditActionApprove, by.userUUID(), by.Actor(), out, "")
	})
	if err == nil {
		evidence.Flush(ctx)
	}
	return out, err
}

// Reject is RejectAs with no person named.
func (s *Store) Reject(ctx context.Context, id uuid.UUID, reason string) (Proposal, error) {
	return s.RejectAs(ctx, id, reason, Owner{})
}

// RejectAs flips a proposal from ai_proposed to rejected and writes by's
// me_audit_log row in the same transaction. Terminal; the LLM must file a
// fresh proposal to retry. ErrEvidenceRecorded when the ledger holds the
// evidence this proposal wrote.
func (s *Store) RejectAs(ctx context.Context, id uuid.UUID, reason string, by Owner) (Proposal, error) {
	var out Proposal
	err := s.inTx(ctx, func(ctx context.Context, tx pgx.Tx, tenantUUID uuid.UUID) error {
		var current Proposal
		row := tx.QueryRow(ctx, `
			SELECT `+proposalColumns+`
			FROM mcp_write_proposals
			WHERE id = $1
			FOR UPDATE
		`, id)
		if err := scanProposal(row, &current); err != nil {
			if errors.Is(err, pgx.ErrNoRows) {
				return ErrNotFound
			}
			return err
		}
		if current.State != StateAIProposed {
			return wrongState(current.State)
		}
		unchecked, err := refuseRecorded(ctx, s.recorded, tx, current)
		if err != nil {
			return err
		}
		now := time.Now().UTC()
		row = tx.QueryRow(ctx, `
			UPDATE mcp_write_proposals
			SET
				state = 'rejected',
				rejected_at = $2,
				reject_reason = $3,
				updated_at = $2
			WHERE id = $1
			RETURNING `+proposalColumns+`
		`, id, now, nullableString(reason))
		if err := scanProposal(row, &out); err != nil {
			return err
		}
		return auditDecision(ctx, tx, tenantUUID, AuditActionReject, by.UserID, by.Principal, out, unchecked)
	})
	return out, err
}

// The me_audit_log actions a proposal's end writes.
const (
	AuditActionWithdraw = "mcp_proposal_withdraw"
	AuditActionApprove  = "mcp_proposal_approve"
	AuditActionReject   = "mcp_proposal_reject"
)

// Withdraw flips the caller's own pending proposal to withdrawn and writes
// the me_audit_log row in the same transaction. ErrNotOwner for someone
// else's proposal, ErrWrongState for one no longer pending,
// ErrEvidenceRecorded when the ledger holds the evidence this proposal wrote.
func (s *Store) Withdraw(ctx context.Context, id uuid.UUID, by Owner) (Proposal, error) {
	var out Proposal
	err := s.inTx(ctx, func(ctx context.Context, tx pgx.Tx, tenantUUID uuid.UUID) error {
		var current Proposal
		row := tx.QueryRow(ctx, `
			SELECT `+proposalColumns+`
			FROM mcp_write_proposals
			WHERE id = $1
			FOR UPDATE
		`, id)
		if err := scanProposal(row, &current); err != nil {
			if errors.Is(err, pgx.ErrNoRows) {
				return ErrNotFound
			}
			return err
		}
		if !by.owns(current) {
			return ErrNotOwner
		}
		if current.State != StateAIProposed {
			return wrongState(current.State)
		}
		unchecked, err := refuseRecorded(ctx, s.recorded, tx, current)
		if err != nil {
			return err
		}
		row = tx.QueryRow(ctx, `
			UPDATE mcp_write_proposals
			SET state = 'withdrawn', withdrawn_at = now(), updated_at = now()
			WHERE id = $1
			RETURNING `+proposalColumns+`
		`, id)
		if err := scanProposal(row, &out); err != nil {
			return err
		}
		return auditDecision(ctx, tx, tenantUUID, AuditActionWithdraw, by.UserID, by.Principal, out, unchecked)
	})
	return out, err
}

// auditDecision writes the me_audit_log row of a proposal leaving
// ai_proposed. p is the row as it now is; userID is uuid.Nil for a machine.
// recordedEvidence, when set, names a ledger record that stays under p's key.
func auditDecision(ctx context.Context, tx pgx.Tx, tenantID uuid.UUID, action string,
	userID uuid.UUID, principal string, p Proposal, recordedEvidence string) error {
	blob := func(state string, subject *string, recorded string) ([]byte, error) {
		m := map[string]any{"proposal_id": p.ID, "tool_name": p.ToolName, "state": state}
		if subject != nil {
			m["applied_subject"] = *subject
		}
		if recorded != "" {
			m["recorded_evidence_id"] = recorded
		}
		return json.Marshal(m)
	}
	before, err := blob(StateAIProposed, nil, "")
	if err != nil {
		return fmt.Errorf("audit before: %w", err)
	}
	after, err := blob(p.State, p.AppliedSubject, recordedEvidence)
	if err != nil {
		return fmt.Errorf("audit after: %w", err)
	}
	var actor *string
	if principal != "" {
		actor = &principal
	}
	if err := dbx.New(tx).InsertMeAuditLog(ctx, dbx.InsertMeAuditLogParams{
		TenantID:       pgtype.UUID{Bytes: tenantID, Valid: true},
		UserID:         pgtype.UUID{Bytes: userID, Valid: true},
		Action:         action,
		Before:         before,
		After:          after,
		ActorPrincipal: actor,
	}); err != nil {
		return fmt.Errorf("audit %s: %w", action, err)
	}
	return nil
}

// inTx mirrors the slice-021 / slice-019 store pattern. Opens a tx, sets
// the tenant GUC, runs fn, commits / rolls back.
func (s *Store) inTx(ctx context.Context, fn func(context.Context, pgx.Tx, uuid.UUID) error) error {
	tenantID, err := tenancy.TenantFromContext(ctx)
	if err != nil {
		return fmt.Errorf("tenancy: %w", err)
	}
	tenantUUID, err := uuid.Parse(tenantID)
	if err != nil {
		return fmt.Errorf("tenant id must be uuid: %w", err)
	}
	tx, err := s.pool.BeginTx(ctx, pgx.TxOptions{})
	if err != nil {
		return fmt.Errorf("begin: %w", err)
	}
	committed := false
	defer func() {
		if !committed {
			_ = tx.Rollback(ctx)
		}
	}()
	if err := tenancy.ApplyTenant(ctx, tx); err != nil {
		return fmt.Errorf("apply tenant: %w", err)
	}
	if err := fn(ctx, tx, tenantUUID); err != nil {
		return err
	}
	if err := tx.Commit(ctx); err != nil {
		return fmt.Errorf("commit: %w", err)
	}
	committed = true
	return nil
}

// rowScanner is the minimal contract pgx.Row + pgx.Rows both satisfy.
type rowScanner interface {
	Scan(dest ...any) error
}

// scanProposal materializes one row into a Proposal. The column order
// MUST match the SELECT list every caller uses; centralising here keeps
// the columns in lockstep.
func scanProposal(row rowScanner, out *Proposal) error {
	var (
		humanApprover  *string
		appliedAt      *time.Time
		appliedSubject *string
		rejectedAt     *time.Time
		rejectReason   *string
		toolInput      []byte
	)
	if err := row.Scan(
		&out.ID,
		&out.TenantID,
		&out.ToolName,
		&toolInput,
		&out.State,
		&out.AIAssisted,
		&out.AIModelName,
		&out.AIModelVersion,
		&out.HumanApproved,
		&humanApprover,
		&appliedAt,
		&appliedSubject,
		&rejectedAt,
		&rejectReason,
		&out.CreatedBy,
		&out.CreatedAt,
		&out.UpdatedAt,
		&out.CreatedByPrincipal,
		&out.WithdrawnAt,
	); err != nil {
		return err
	}
	out.ToolInput = json.RawMessage(toolInput)
	out.HumanApprover = humanApprover
	out.AppliedAt = appliedAt
	out.AppliedSubject = appliedSubject
	out.RejectedAt = rejectedAt
	out.RejectReason = rejectReason
	return nil
}

// nullableString returns nil when s is empty, otherwise a pointer to s.
// Lets the UPDATE store NULL in reject_reason rather than empty string.
func nullableString(s string) any {
	if s == "" {
		return nil
	}
	return s
}

// nullableSubject is the same shape as nullableString but explicit so
// the call site reads cleanly.
func nullableSubject(s string) any {
	if s == "" {
		return nil
	}
	return s
}
