// Package sessions persists server-side opaque sessions.
//
// A session is a row in `sessions` keyed on a 256-bit random id; the same
// id string is the value of the `atlas_session` cookie. Sliding-window
// refresh extends a session whose remaining lifetime falls below
// RefreshThreshold. Logout sets revoked_at; subsequent reads return
// ErrRevoked.
package sessions

import (
	"context"
	"crypto/rand"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"slices"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/mgoodric/security-atlas/internal/auth/jwt"
	"github.com/mgoodric/security-atlas/internal/auth/revocation"
	"github.com/mgoodric/security-atlas/internal/auth/users"
	"github.com/mgoodric/security-atlas/internal/db/dbx"
	"github.com/mgoodric/security-atlas/internal/tenancy"
)

const (
	// CookieName is the session cookie. HttpOnly + Secure + SameSite=Lax.
	CookieName = "atlas_session"

	// DefaultTTL is the lifetime of a freshly-issued session.
	DefaultTTL = 7 * 24 * time.Hour

	// RefreshThreshold is how close to expires_at the session must be to
	// trigger a sliding-window refresh on Touch.
	RefreshThreshold = 24 * time.Hour

	// idBytes is the raw size of the random session id; base64-url makes
	// it 43 characters long. 256 bits is comfortably more entropy than
	// any practical attacker can search.
	idBytes = 32
)

// ErrNotFound is returned when no session exists for the supplied id.
var ErrNotFound = errors.New("sessions: not found")

// ErrRevoked is returned when the session row exists but revoked_at is set.
var ErrRevoked = errors.New("sessions: revoked")

// ErrExpired is returned when expires_at < now.
var ErrExpired = errors.New("sessions: expired")

// Session is the domain projection.
//
// Slice 162: UserAgent / IPAddress / GeoCountry / GeoCity are surfaced from
// the augmented columns added by migration 20260518100000. All four are
// nullable strings — pre-migration rows return empty values; geo enrichment
// is not populated by this slice (P0-162-3) and ships empty.
type Session struct {
	ID         string
	TenantID   uuid.UUID
	UserID     uuid.UUID
	IdpIssuer  string
	IdpSubject string
	IssuedAt   time.Time
	ExpiresAt  time.Time
	LastSeenAt time.Time
	RevokedAt  *time.Time
	UserAgent  string
	IPAddress  string
	GeoCountry string
	GeoCity    string
	// Version is the user's session version at sign-in (#3285).
	Version int64
	// SignIns are the sign-in IDs of the tokens minted from the session.
	SignIns []string
}

// Store wraps the sessions table with tenancy plumbing.
//
// Slice 371: the `clock` field is the injection point for the wall-clock
// source. Production wiring leaves it at its default — a `func() time.Time`
// closure that returns `time.Now().UTC()`. Tests override via WithClock so
// session-expiry boundary assertions are deterministic. This mirrors the
// established pattern in internal/board, internal/evidence/ingest,
// internal/drift, and internal/api/admintenants (positive baselines).
type Store struct {
	pool  *pgxpool.Pool
	ttl   time.Duration
	clock func() time.Time
}

// NewStore constructs a Store. ttl defaults to DefaultTTL when zero.
// The clock defaults to `time.Now().UTC()` and is overridable via WithClock
// for deterministic tests (slice 371).
func NewStore(pool *pgxpool.Pool, ttl time.Duration) *Store {
	if ttl == 0 {
		ttl = DefaultTTL
	}
	return &Store{
		pool:  pool,
		ttl:   ttl,
		clock: func() time.Time { return time.Now().UTC() },
	}
}

// WithClock overrides the wall-clock source. Test-only — production wiring
// leaves the default in place. Returns the Store for chain construction,
// mirroring internal/api/admintenants/handler.go:185.
func (s *Store) WithClock(fn func() time.Time) *Store {
	if fn == nil {
		return s
	}
	s.clock = fn
	return s
}

// NewID returns a fresh 256-bit random session id, URL-base64 encoded.
func NewID() (string, error) {
	b := make([]byte, idBytes)
	if _, err := rand.Read(b); err != nil {
		return "", fmt.Errorf("sessions: random: %w", err)
	}
	return base64.RawURLEncoding.EncodeToString(b), nil
}

// MaxUserAgentBytes caps the User-Agent string we persist. RFC 7231 sets no
// upper bound on header length, but real browsers stay well under 512 bytes;
// the cap is a cheap DoS guard against pathological clients that send a
// megabyte UA string and force the DB to bloat. Truncation happens at the
// boundary so the persisted value remains a valid prefix of the original.
const MaxUserAgentBytes = 512

// CreateInput captures what the login handlers know after authenticating.
//
// Slice 162: UserAgent + IPAddress are now optional — callers that have an
// http.Request in scope (the auth http handler at session-issue time) pass
// them; background flows that don't (e.g. admin-credential issuance, tests
// seeding sessions directly) leave them empty. Empty strings are persisted
// as SQL NULL by the store layer.
type CreateInput struct {
	TenantID   uuid.UUID
	UserID     uuid.UUID
	IdpIssuer  string
	IdpSubject string
	UserAgent  string
	IPAddress  string
	// Version is the user's session version, read with or before the check
	// the sign-in passed (#3285).
	Version int64
	// SignIn, when set, is a token minted along with the session.
	SignIn *SignIn
}

// SignIn is one token minted from a session: its sign-in ID (its jti) and
// when it expires. Ending the session ends it.
type SignIn struct {
	ID        string
	ExpiresAt time.Time
}

// Create persists a new session and returns its id (cookie value).
func (s *Store) Create(ctx context.Context, in CreateInput) (Session, error) {
	id, err := NewID()
	if err != nil {
		return Session{}, err
	}
	tx, err := s.pool.BeginTx(ctx, pgx.TxOptions{})
	if err != nil {
		return Session{}, err
	}
	defer func() { _ = tx.Rollback(ctx) }()
	if err := tenancy.ApplyTenant(ctx, tx); err != nil {
		return Session{}, err
	}
	q := dbx.New(tx)
	expiresAt := s.clock().Add(s.ttl)
	ua := truncateUserAgent(in.UserAgent)
	signIns := []byte("{}")
	if in.SignIn != nil {
		if signIns, err = json.Marshal(map[string]int64{in.SignIn.ID: in.SignIn.ExpiresAt.Unix()}); err != nil {
			return Session{}, fmt.Errorf("sessions: create: %w", err)
		}
	}
	row, err := q.CreateSession(ctx, dbx.CreateSessionParams{
		ID:         id,
		TenantID:   pgtype.UUID{Bytes: in.TenantID, Valid: true},
		UserID:     pgtype.UUID{Bytes: in.UserID, Valid: true},
		IdpIssuer:  in.IdpIssuer,
		IdpSubject: in.IdpSubject,
		ExpiresAt:  pgtype.Timestamptz{Time: expiresAt, Valid: true},
		UserAgent:  nullable(ua),
		IpAddress:  nullable(in.IPAddress),

		SessionVersion: in.Version,
		SignIns:        signIns,
	})
	if err != nil {
		return Session{}, fmt.Errorf("sessions: create: %w", err)
	}
	if err := tx.Commit(ctx); err != nil {
		return Session{}, err
	}
	return sessionFromRow(row), nil
}

// Read loads a session by id under a known tenant context. Returns
// ErrNotFound / ErrRevoked / ErrExpired as appropriate.
func (s *Store) Read(ctx context.Context, tenantID uuid.UUID, id string) (Session, error) {
	tx, err := s.pool.BeginTx(ctx, pgx.TxOptions{})
	if err != nil {
		return Session{}, err
	}
	defer func() { _ = tx.Rollback(ctx) }()
	if err := tenancy.ApplyTenant(ctx, tx); err != nil {
		return Session{}, err
	}
	q := dbx.New(tx)
	row, err := q.GetSessionByID(ctx, dbx.GetSessionByIDParams{
		TenantID: pgtype.UUID{Bytes: tenantID, Valid: true},
		ID:       id,
	})
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return Session{}, ErrNotFound
		}
		return Session{}, err
	}
	if row.RevokedAt.Valid {
		return Session{}, ErrRevoked
	}
	// Defence in depth (#1915): deactivation revokes the user's sessions, but
	// a session whose owner can no longer sign in is refused regardless.
	owner, err := q.GetUserByID(ctx, dbx.GetUserByIDParams{TenantID: row.TenantID, ID: row.UserID})
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return Session{}, ErrRevoked
		}
		return Session{}, err
	}
	if !users.SignInAllowed(owner.Status, owner.Active) {
		return Session{}, ErrRevoked
	}
	// #3285: a sign-in that was still being made when the password was reset
	// leaves a row the reset could not revoke.
	current, err := revocation.SessionVersion(ctx, tx, uuid.UUID(row.UserID.Bytes))
	if err != nil {
		return Session{}, err
	}
	if row.SessionVersion < current {
		return Session{}, ErrRevoked
	}
	now := s.clock()
	if !row.ExpiresAt.Valid || now.After(row.ExpiresAt.Time) {
		return Session{}, ErrExpired
	}
	// Sliding-window refresh: if close to expiry, extend in-tx. The
	// "close to expiry" predicate uses the same injected clock as the
	// expiry check above so tests can pin it deterministically (slice
	// 371). Pre-371 this branch used time.Until which silently re-read
	// the wall clock — the injected clock substitutes cleanly.
	if row.ExpiresAt.Time.Sub(now) < RefreshThreshold {
		newExpiry := now.Add(s.ttl)
		if err := q.TouchSession(ctx, dbx.TouchSessionParams{
			TenantID:  pgtype.UUID{Bytes: tenantID, Valid: true},
			ID:        id,
			ExpiresAt: pgtype.Timestamptz{Time: newExpiry, Valid: true},
		}); err != nil {
			return Session{}, err
		}
		row.ExpiresAt = pgtype.Timestamptz{Time: newExpiry, Valid: true}
	}
	if err := tx.Commit(ctx); err != nil {
		return Session{}, err
	}
	return sessionFromRow(row), nil
}

// ListForUser returns every currently-valid session belonging to userID under
// tenantID. "Currently-valid" means revoked_at IS NULL AND expires_at > now().
// Slice 108: backs GET /v1/me/sessions.
func (s *Store) ListForUser(ctx context.Context, tenantID, userID uuid.UUID) ([]Session, error) {
	tx, err := s.pool.BeginTx(ctx, pgx.TxOptions{AccessMode: pgx.ReadOnly})
	if err != nil {
		return nil, err
	}
	defer func() { _ = tx.Rollback(ctx) }()
	if err := tenancy.ApplyTenant(ctx, tx); err != nil {
		return nil, err
	}
	q := dbx.New(tx)
	rows, err := q.ListSessionsForUser(ctx, dbx.ListSessionsForUserParams{
		TenantID: pgtype.UUID{Bytes: tenantID, Valid: true},
		UserID:   pgtype.UUID{Bytes: userID, Valid: true},
	})
	if err != nil {
		return nil, fmt.Errorf("sessions: list for user: %w", err)
	}
	if err := tx.Commit(ctx); err != nil {
		return nil, err
	}
	out := make([]Session, len(rows))
	for i, r := range rows {
		out[i] = sessionFromRow(r)
	}
	return out, nil
}

// UnexpiredIDs returns the IDs of userID's sessions that have not expired,
// revoked ones included: the ones RevokeForUser may be asked to end.
func (s *Store) UnexpiredIDs(ctx context.Context, tenantID, userID uuid.UUID) ([]string, error) {
	tx, err := s.pool.BeginTx(ctx, pgx.TxOptions{AccessMode: pgx.ReadOnly})
	if err != nil {
		return nil, err
	}
	defer func() { _ = tx.Rollback(ctx) }()
	if err := tenancy.ApplyTenant(ctx, tx); err != nil {
		return nil, err
	}
	ids, err := dbx.New(tx).ListUnexpiredSessionIDsForUser(ctx, dbx.ListUnexpiredSessionIDsForUserParams{
		TenantID: pgtype.UUID{Bytes: tenantID, Valid: true},
		UserID:   pgtype.UUID{Bytes: userID, Valid: true},
	})
	if err != nil {
		return nil, fmt.Errorf("sessions: list ids for user: %w", err)
	}
	return ids, tx.Commit(ctx)
}

// RevokeForUser revokes a single session iff it belongs to userID, and returns
// the sign-in IDs of the tokens minted from it, which the caller must end.
// found is false when no session matched. The ownership guard lives in the SQL
// WHERE clause so a cross-user id never updates the wrong row. Idempotent.
// Slice 108: backs DELETE /v1/me/sessions/{id}.
func (s *Store) RevokeForUser(ctx context.Context, tenantID, userID uuid.UUID, id string) (signIns []string, found bool, err error) {
	tx, err := s.pool.BeginTx(ctx, pgx.TxOptions{})
	if err != nil {
		return nil, false, err
	}
	defer func() { _ = tx.Rollback(ctx) }()
	if err := tenancy.ApplyTenant(ctx, tx); err != nil {
		return nil, false, err
	}
	raw, err := dbx.New(tx).RevokeSessionForUser(ctx, dbx.RevokeSessionForUserParams{
		TenantID: pgtype.UUID{Bytes: tenantID, Valid: true},
		ID:       id,
		UserID:   pgtype.UUID{Bytes: userID, Valid: true},
	})
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, false, nil
	}
	if err != nil {
		return nil, false, fmt.Errorf("sessions: revoke for user: %w", err)
	}
	signIns, err = signInIDs(raw)
	if err != nil {
		return nil, false, err
	}
	return signIns, true, tx.Commit(ctx)
}

func signInIDs(raw []byte) ([]string, error) {
	var m map[string]int64
	if err := json.Unmarshal(raw, &m); err != nil {
		return nil, fmt.Errorf("sessions: read sign-ins: %w", err)
	}
	return slices.Collect(maps.Keys(m)), nil
}

// RevokeOthersForUser revokes every valid session for userID EXCEPT keepID. Pass
// "" for keepID to revoke every session including the current one. Returns the
// count of revoked rows. Slice 108: backs DELETE /v1/me/sessions ("sign out other
// devices").
func (s *Store) RevokeOthersForUser(ctx context.Context, tenantID, userID uuid.UUID, keepID string) (int64, error) {
	tx, err := s.pool.BeginTx(ctx, pgx.TxOptions{})
	if err != nil {
		return 0, err
	}
	defer func() { _ = tx.Rollback(ctx) }()
	if err := tenancy.ApplyTenant(ctx, tx); err != nil {
		return 0, err
	}
	q := dbx.New(tx)
	n, err := q.RevokeOtherSessionsForUser(ctx, dbx.RevokeOtherSessionsForUserParams{
		TenantID: pgtype.UUID{Bytes: tenantID, Valid: true},
		UserID:   pgtype.UUID{Bytes: userID, Valid: true},
		ID:       keepID,
	})
	if err != nil {
		return 0, fmt.Errorf("sessions: revoke others: %w", err)
	}
	if err := tx.Commit(ctx); err != nil {
		return 0, err
	}
	return n, nil
}

// Revoke flags a session as logged-out, and returns its owner and the sign-in
// IDs of the tokens minted from it, which the caller must end (EndSignIns).
// found is false when no session matched. Idempotent. ctx carries tenantID.
func (s *Store) Revoke(ctx context.Context, tenantID uuid.UUID, id string) (userID uuid.UUID, signIns []string, found bool, err error) {
	tx, err := s.pool.BeginTx(ctx, pgx.TxOptions{})
	if err != nil {
		return uuid.Nil, nil, false, err
	}
	defer func() { _ = tx.Rollback(ctx) }()
	if err := tenancy.ApplyTenant(ctx, tx); err != nil {
		return uuid.Nil, nil, false, err
	}
	row, err := dbx.New(tx).RevokeSession(ctx, dbx.RevokeSessionParams{
		TenantID: pgtype.UUID{Bytes: tenantID, Valid: true},
		ID:       id,
	})
	if errors.Is(err, pgx.ErrNoRows) {
		return uuid.Nil, nil, false, nil
	}
	if err != nil {
		return uuid.Nil, nil, false, fmt.Errorf("sessions: revoke: %w", err)
	}
	signIns, err = signInIDs(row.SignIns)
	if err != nil {
		return uuid.Nil, nil, false, err
	}
	return uuid.UUID(row.UserID.Bytes), signIns, true, tx.Commit(ctx)
}

// signInMargin is how long a sign-in's denylist entry outlives the newest
// token it can cover, for a tenant switch in flight.
const signInMargin = 5 * time.Minute

// EndSignIns ends the tokens of the sign-ins a revoked session issued, which
// outlive its row. No token of one lives longer than tokenLifetime.
func (s *Store) EndSignIns(ctx context.Context, signIns []string, tokenLifetime time.Duration, revokedBy, ipAddress string) error {
	until := time.Now().Add(tokenLifetime + signInMargin)
	revoked := revocation.New(s.pool)
	for _, signIn := range signIns {
		claims := jwt.AtlasClaims{RegisteredClaims: jwt.RegisteredClaims{ID: signIn}}
		if err := revoked.RevokeSignIn(ctx, claims, until, until, revokedBy, ipAddress); err != nil {
			return err
		}
	}
	return nil
}

// SetCookie sets the atlas_session cookie. HttpOnly + Secure + SameSite=Lax
// + Path=/. The Secure flag is honored when the request is HTTPS; tests
// that mount under http://localhost can pass secureOverride=false.
func SetCookie(w http.ResponseWriter, id string, expiresAt time.Time, secure bool) {
	http.SetCookie(w, &http.Cookie{
		Name:     CookieName,
		Value:    id,
		Path:     "/",
		Expires:  expiresAt,
		HttpOnly: true,
		Secure:   secure,
		SameSite: http.SameSiteLaxMode,
	})
}

// ClearCookie deletes the atlas_session cookie by setting MaxAge=-1.
func ClearCookie(w http.ResponseWriter, secure bool) {
	http.SetCookie(w, &http.Cookie{
		Name:     CookieName,
		Value:    "",
		Path:     "/",
		MaxAge:   -1,
		HttpOnly: true,
		Secure:   secure,
		SameSite: http.SameSiteLaxMode,
	})
}

func sessionFromRow(row dbx.Session) Session {
	s := Session{
		ID:         row.ID,
		TenantID:   uuid.UUID(row.TenantID.Bytes),
		UserID:     uuid.UUID(row.UserID.Bytes),
		IdpIssuer:  row.IdpIssuer,
		IdpSubject: row.IdpSubject,
		Version:    row.SessionVersion,
	}
	// An unreadable value leaves the session matching no token.
	s.SignIns, _ = signInIDs(row.SignIns)
	if row.IssuedAt.Valid {
		s.IssuedAt = row.IssuedAt.Time
	}
	if row.ExpiresAt.Valid {
		s.ExpiresAt = row.ExpiresAt.Time
	}
	if row.LastSeenAt.Valid {
		s.LastSeenAt = row.LastSeenAt.Time
	}
	if row.RevokedAt.Valid {
		t := row.RevokedAt.Time
		s.RevokedAt = &t
	}
	// Slice 162: surface the augmented columns. sqlc emits *string for nullable
	// TEXT/CHAR(2) columns; an unset value is nil → empty string in the domain
	// projection, which `sessionWireFrom` then omits via omitempty on the wire.
	if row.UserAgent != nil {
		s.UserAgent = *row.UserAgent
	}
	if row.IpAddress != nil {
		s.IPAddress = *row.IpAddress
	}
	if row.GeoCountry != nil {
		s.GeoCountry = *row.GeoCountry
	}
	if row.GeoCity != nil {
		s.GeoCity = *row.GeoCity
	}
	return s
}

// truncateUserAgent caps the User-Agent at MaxUserAgentBytes. Empty strings
// pass through unchanged so the nullable helper can convert them to SQL NULL.
func truncateUserAgent(ua string) string {
	if len(ua) <= MaxUserAgentBytes {
		return ua
	}
	return ua[:MaxUserAgentBytes]
}

// nullable returns nil for the empty string, otherwise a pointer to v. Used to
// convert the CreateInput's empty-string sentinel into SQL NULL for the
// nullable slice 162 columns.
func nullable(v string) *string {
	if v == "" {
		return nil
	}
	return &v
}
