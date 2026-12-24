// Package revocation is the DB-backed token revocation list + audit
// log for the slice 190 OAuth AS cutover.
//
// The store owns two tables (created by slice 190's migration
// 20260521000050_oauth_revoked_tokens.sql):
//
//   - `oauth_revoked_tokens` — hot-path PK lookup on `jti TEXT`. The
//     slice 190 JWT validation middleware consults this on every
//     authenticated `/v1/*` request AFTER signature verification
//     (P0-190-2). One primary-key query covers the token and its sign-in.
//   - `oauth_revocation_events` — append-only audit log. Mirrors
//     slice 188's `oauth_token_exchanges` shape.
//
// Tenancy: neither table is tenant-scoped (see migration header for
// the rationale). The store opens connections via the atlas_app pool
// but does NOT apply a tenant GUC.
//
// Anti-criteria honored:
//
//   - P0-190-4 (RFC 7009 §2.2): Revoke is idempotent. Re-revocation
//     of an existing jti is a silent no-op on the hot-path table
//     (ON CONFLICT DO NOTHING) but the audit log still receives a
//     fresh row.
//   - P0-190-8 (sweeper integrity): Sweep deletes rows where
//     `expires_at < now()` using the (expires_at) index; the
//     revocation list cannot grow unbounded.
//
// GRANT shape: the revocation list grants SELECT + INSERT + DELETE
// only — no UPDATE. The application role cannot mutate revocation
// rows in place; the ON CONFLICT DO NOTHING idempotency relies on
// this. The audit table grants SELECT + INSERT only (append-only).
package revocation

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/mgoodric/security-atlas/internal/auth/jwt"
)

// ErrNoPool is returned when Store methods are called on a nil-pool
// store. Construction-time validation prevents this in production;
// tests that intentionally pass nil get a clean error rather than a
// panic.
var ErrNoPool = errors.New("revocation: store has no pgxpool")

// Store is the DB-backed revocation list + audit writer.
//
// All methods are safe for concurrent use; pgxpool handles its own
// connection serialization.
type Store struct {
	pool *pgxpool.Pool
}

// New constructs a Store bound to pool. The pool must already be
// pointed at a database where the slice 190 migration has run.
func New(pool *pgxpool.Pool) *Store {
	return &Store{pool: pool}
}

// signInKey is the denylist entry that ends every token of one sign-in. A jti
// is a bare UUID, so the prefix keeps the two apart.
func signInKey(signInID string) string { return "signin:" + signInID }

// Ended reports whether claims may no longer be used: the token is revoked,
// its sign-in was signed out, or a password change cut it off. Every place
// that accepts a token asks this. current is as CheckSession returns it.
func (s *Store) Ended(ctx context.Context, claims jwt.AtlasClaims) (current int64, ended bool, err error) {
	var keys []string
	if claims.ID != "" {
		keys = append(keys, claims.ID)
	}
	if id := claims.SignIn(); id != "" {
		keys = append(keys, signInKey(id))
	}
	ended, err = s.anyListed(ctx, keys...)
	if err != nil || ended {
		return 0, ended, err
	}
	return s.CheckSession(ctx, claims.Subject, claims.ID, claims.SessionVersion)
}

// Revoke inserts (or refreshes) a revocation row for jti and appends
// one row to oauth_revocation_events.
//
// Behavior is idempotent: re-revoking an already-revoked jti updates
// revoked_at to the latest call's time but does NOT error. This
// matches RFC 7009 §2.2's "200 for unknown tokens" spirit — the
// handler's response shape doesn't depend on prior state.
//
// expiresAt MUST be the original token's `exp` claim. The sweeper
// uses this column to garbage-collect rows after natural expiry.
//
// revokedBy is a free-text identifier of the revoker — formatted by
// the application layer as either `oauth_client:<client_id>` or
// `user:<user_id>` (decision D2 in the slice's decisions log).
//
// ipAddress is best-effort; pass an empty string when the source IP
// is unknown (unit tests, internal calls).
func (s *Store) Revoke(ctx context.Context, jti string, expiresAt time.Time, revokedBy, ipAddress string) error {
	return s.revoke(ctx, jti, "", expiresAt, time.Time{}, revokedBy, ipAddress)
}

// RevokeSignIn revokes the token claims came from and, with it, the sign-in
// it belongs to, and records both in the audit log. signInUntil must not be earlier than the expiry of any token
// of that sign-in.
func (s *Store) RevokeSignIn(ctx context.Context, claims jwt.AtlasClaims, expiresAt, signInUntil time.Time, revokedBy, ipAddress string) error {
	return s.revoke(ctx, claims.ID, claims.SignIn(), expiresAt, signInUntil, revokedBy, ipAddress)
}

func (s *Store) revoke(ctx context.Context, jti, signInID string, expiresAt, signInUntil time.Time, revokedBy, ipAddress string) error {
	if s.pool == nil {
		return ErrNoPool
	}
	if jti == "" {
		return errors.New("revocation: jti is empty")
	}
	if revokedBy == "" {
		return errors.New("revocation: revoked_by is empty")
	}

	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return fmt.Errorf("revocation: begin: %w", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()

	// Insert the revocation list row. ON CONFLICT (jti) DO NOTHING
	// keeps the call idempotent — re-revocation of an already-
	// revoked jti is a silent no-op on the hot-path table. The
	// first revocation wins; subsequent calls do not refresh the
	// timestamp. Rationale: the JWT validator only cares whether
	// the jti is revoked, not when; storing only the first
	// revocation simplifies forensics (one row per jti) and lets
	// the GRANT exclude UPDATE (defense in depth — the application
	// role cannot mutate the revocation list, only append + delete).
	// The audit table below still receives one row per call, so the
	// forensic trail is preserved.
	const ins = `
		INSERT INTO oauth_revoked_tokens (jti, revoked_at, expires_at, revoked_by)
		VALUES ($1, now(), $2, $3)
		ON CONFLICT (jti) DO NOTHING
	`
	if _, err := tx.Exec(ctx, ins, jti, expiresAt, revokedBy); err != nil {
		return fmt.Errorf("revocation: insert revoked_tokens: %w", err)
	}

	if signInID != "" {
		if _, err := tx.Exec(ctx, ins, signInKey(signInID), signInUntil, revokedBy); err != nil {
			return fmt.Errorf("revocation: insert sign-in: %w", err)
		}
	}

	// Append-only audit. Every Revoke call writes one row for the
	// token even on idempotent re-revocation — this is by design; the
	// audit log answers "how many revocation attempts have we seen for
	// this jti" which is forensically valuable. Ending a sign-in writes
	// a second row under its signin: key; both carry the same
	// revoked_at.
	const insertAudit = `
		INSERT INTO oauth_revocation_events (jti, revoked_at, revoked_by, ip_address)
		VALUES ($1, now(), $2, $3)
	`
	var ip any
	if ipAddress != "" {
		ip = ipAddress
	}
	if _, err := tx.Exec(ctx, insertAudit, jti, revokedBy, ip); err != nil {
		return fmt.Errorf("revocation: insert audit: %w", err)
	}
	if signInID != "" {
		if _, err := tx.Exec(ctx, insertAudit, signInKey(signInID), revokedBy, ip); err != nil {
			return fmt.Errorf("revocation: insert sign-in audit: %w", err)
		}
	}

	if err := tx.Commit(ctx); err != nil {
		return fmt.Errorf("revocation: commit: %w", err)
	}
	return nil
}

// IsRevoked reports whether jti has a revocation row whose
// expires_at is still in the future. Sweeper-deleted rows naturally
// return false; the JWT validator's `exp` check rejects them anyway.
//
// PK lookup; expected cost is one index probe. Tested for index-only
// scan in the integration suite.
func (s *Store) IsRevoked(ctx context.Context, jti string) (bool, error) {
	// Empty jti is not revoked — defensive default. The middleware
	// should never call us with empty jti, but a false here is safer
	// than an error.
	if jti == "" {
		return s.anyListed(ctx)
	}
	return s.anyListed(ctx, jti)
}

// anyListed reports whether any of keys has an unexpired denylist entry.
func (s *Store) anyListed(ctx context.Context, keys ...string) (bool, error) {
	if s.pool == nil {
		return false, ErrNoPool
	}
	if len(keys) == 0 {
		return false, nil
	}
	const q = `SELECT 1 FROM oauth_revoked_tokens WHERE jti = ANY($1) AND expires_at > now() LIMIT 1`
	row := s.pool.QueryRow(ctx, q, keys)
	var one int
	switch err := row.Scan(&one); {
	case err == nil:
		return true, nil
	case errors.Is(err, pgxNoRows()):
		return false, nil
	default:
		return false, fmt.Errorf("revocation: query: %w", err)
	}
}

// CheckSession reports whether a password change or reset has ended a token
// (#3226, #3285): the subject is a user whose session version has moved past
// the token's, and the token is not the one the change kept. A subject that is
// not "user:<uuid>" is never cut off.
//
// current is the user's version in the same read that judged the token. A
// caller that derives a credential from a live token must stamp it with
// current, never with a later read: a reset that commits in between has to
// leave the derived credential behind. It also carries the kept token, whose
// own version is old, forward.
func (s *Store) CheckSession(ctx context.Context, subject, jti string, version int64) (current int64, cut bool, err error) {
	userID, isUser := subjectUser(subject)
	if s.pool == nil {
		return 0, false, ErrNoPool
	}
	if !isUser {
		return 0, false, nil
	}
	var kept *string
	err = s.pool.QueryRow(ctx,
		`SELECT version, keep_jti FROM user_session_cutoffs WHERE user_id = $1`,
		userID).Scan(&current, &kept)
	if errors.Is(err, pgxNoRows()) {
		return 0, false, nil
	}
	if err != nil {
		return 0, false, fmt.Errorf("revocation: query cutoff: %w", err)
	}
	cut = version < current && (kept == nil || *kept != jti)
	return current, cut, nil
}

// SessionVersion is the user's current session version, for a mint whose
// authority a password change does not end (an API key).
func (s *Store) SessionVersion(ctx context.Context, userID uuid.UUID) (int64, error) {
	if s.pool == nil {
		return 0, ErrNoPool
	}
	return SessionVersion(ctx, s.pool, userID)
}

// Querier is a pool or a transaction.
type Querier interface {
	QueryRow(ctx context.Context, sql string, args ...any) pgx.Row
}

// SessionVersion reads the user's current session version through q; 0 when
// they have never changed or reset a password. A sign-in reads it before, or
// with, the check it is about to pass, so a reset that commits after the
// check leaves the sign-in behind.
func SessionVersion(ctx context.Context, q Querier, userID uuid.UUID) (int64, error) {
	var v int64
	err := q.QueryRow(ctx, `SELECT version FROM user_session_cutoffs WHERE user_id = $1`, userID).Scan(&v)
	if errors.Is(err, pgx.ErrNoRows) {
		return 0, nil
	}
	if err != nil {
		return 0, fmt.Errorf("revocation: read session version: %w", err)
	}
	return v, nil
}

func subjectUser(subject string) (uuid.UUID, bool) {
	raw, isUser := strings.CutPrefix(subject, "user:")
	if !isUser {
		return uuid.Nil, false
	}
	id, err := uuid.Parse(raw)
	return id, err == nil
}

// Sweep deletes oauth_revoked_tokens rows whose expires_at is in the
// past. Returns the number of rows deleted. The audit-log rows in
// oauth_revocation_events are NOT swept — the forensic trail outlives
// the hot-path lookup table.
//
// Called by the cmd/atlas sweeper goroutine on a 5-minute interval
// (decision D4). The DELETE uses the (expires_at) index for an
// index-range scan rather than a seq scan.
func (s *Store) Sweep(ctx context.Context) (int64, error) {
	if s.pool == nil {
		return 0, ErrNoPool
	}
	const q = `DELETE FROM oauth_revoked_tokens WHERE expires_at < now()`
	tag, err := s.pool.Exec(ctx, q)
	if err != nil {
		return 0, fmt.Errorf("revocation: sweep: %w", err)
	}
	return tag.RowsAffected(), nil
}

// pgxNoRows wraps the pgx5 ErrNoRows constant so callers can use
// errors.Is without depending on the pgx package directly. Keeping
// the wrapper local lets us swap the driver later without touching
// every Is() call site.
func pgxNoRows() error {
	return errPgxNoRows
}

// errPgxNoRows is the sentinel scanned when QueryRow.Scan returns
// "no rows". Imported via a thin indirection to keep the public
// surface clean.
var errPgxNoRows = pgxNoRowsValue()
