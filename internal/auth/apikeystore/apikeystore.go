// Package apikeystore is the DB-backed bearer-credential store.
//
// It persists api_keys rows (slice 034) and authenticates inbound bearer
// tokens by HMAC-SHA256 hash lookup. Plaintext bearer tokens are returned
// exactly once at Issue or Rotate and never persisted.
//
// The store mirrors the surface of internal/api/credstore (the slice-014/018/011
// in-memory store) so HTTP/gRPC middleware can stack the two: DB-backed keys
// authenticate via this store, bootstrap keys via the in-memory one.
//
// Authentication path: Authenticate uses a dedicated pool — `authPool` — that
// is wired with a BYPASSRLS role at platform startup so lookup-by-hash works
// without a tenant context (the request hasn't yet resolved its tenant — the
// row's tenant_id is what authentication RETURNS). All other paths run under
// the tenant-RLS pool with `tenancy.ApplyTenant`.
//
// See docs/adr/0002-bearer-token-storage.md for the hashing rationale.
package apikeystore

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/mgoodric/security-atlas/internal/api/credstore"
	"github.com/mgoodric/security-atlas/internal/auth/bearer"
	"github.com/mgoodric/security-atlas/internal/auth/users"
	"github.com/mgoodric/security-atlas/internal/db/dbx"
	"github.com/mgoodric/security-atlas/internal/tenancy"
)

// ErrUnknownKey is the sentinel for "no such key, revoked, retired, or expired."
// Mirrors credstore.ErrUnknownKey so the HTTP/gRPC layer can collapse both into
// the same 401 path.
var ErrUnknownKey = errors.New("apikeystore: unknown key")

// Store persists api_keys via sqlc + pgx, hashing bearer tokens with the
// supplied bearer.Hasher (HMAC-SHA256 keyed with BEARER_HASH_KEY).
//
// Slice 371: the `clock` field is the injection point for the wall-clock
// source used by every TTL/expiry/rotation-grace computation. Production
// wiring leaves it at its default — a `func() time.Time` closure that
// returns `time.Now().UTC()`. Tests override via WithClock so rotation-
// grace boundary assertions are deterministic. Mirrors the established
// pattern in internal/board, internal/evidence/ingest, internal/drift, and
// internal/api/admintenants (positive baselines).
type Store struct {
	pool          *pgxpool.Pool
	authPool      *pgxpool.Pool
	hasher        *bearer.Hasher
	rotationGrace time.Duration
	prefix        string
	clock         func() time.Time
}

// NewStore constructs a Store. `pool` is the RLS-enforced application pool
// (atlas_app), used for issue/rotate/revoke/list. `authPool` is a BYPASSRLS
// pool used ONLY for the single lookup-by-hash in Authenticate (necessary
// because the request hasn't resolved its tenant yet). If authPool is nil
// it falls back to pool — fine for tests that pre-set the tenant context.
// `hasher` carries the server's BEARER_HASH_KEY. rotationGrace defaults to
// 7 days when zero. The clock defaults to `time.Now().UTC()` and is
// overridable via WithClock for deterministic tests (slice 371).
func NewStore(pool, authPool *pgxpool.Pool, hasher *bearer.Hasher, rotationGrace time.Duration) *Store {
	if rotationGrace == 0 {
		rotationGrace = 7 * 24 * time.Hour
	}
	if authPool == nil {
		authPool = pool
	}
	return &Store{
		pool:          pool,
		authPool:      authPool,
		hasher:        hasher,
		rotationGrace: rotationGrace,
		prefix:        bearer.PrefixProd,
		clock:         func() time.Time { return time.Now().UTC() },
	}
}

// SetPrefix overrides the bearer prefix (defaults to bearer.PrefixProd).
// Tests set bearer.PrefixTest to keep generated tokens out of secret-scanner
// flag patterns.
func (s *Store) SetPrefix(p string) { s.prefix = p }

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

// IssueInput captures the optional knobs at Issue time. Zero values are valid:
// no scope predicate, no kind restriction, no TTL, no admin/approver flag.
type IssueInput struct {
	ScopePredicate string
	AllowedKinds   []string
	TTL            time.Duration
	IsAdmin        bool
	IsApprover     bool
	OwnerRoles     []string
	IssuedBy       *uuid.UUID
	// MintedBy is the users(id) of the admin who minted the key, recorded
	// in api_keys.minted_by for attribution only (#1947). It is not the
	// key's owner (IssuedBy is) and nothing authorizes on it: an
	// admin-minted machine key outlives the admin who minted it.
	MintedBy *uuid.UUID
	// Label is the admin-chosen name for the key (api_keys.label, #2384),
	// shown in place of its id. Empty is an unlabelled key.
	Label string
	// Purpose is api_keys.purpose (credstore.PurposePolicySync, #2849).
	// Empty is an ordinary key. The column's CHECK refuses any other value.
	Purpose string
	// MaxOwnedLive, with IssuedBy, refuses the issue (ErrTooManyKeys) when
	// that user already holds this many live keys of the same purpose.
	// Zero is no limit.
	MaxOwnedLive int
}

// Issue creates a new api_keys row and returns the bearer plaintext exactly
// once. The plaintext is hashed before persistence — nothing in the DB can
// recover it. The api_key_issue audit row naming by is written in the same
// transaction (#2609).
func (s *Store) Issue(ctx context.Context, tenantID string, in IssueInput, by Actor) (credstore.Credential, string, error) {
	plain, err := bearer.Generate(s.prefix)
	if err != nil {
		return credstore.Credential{}, "", err
	}
	tx, err := s.pool.BeginTx(ctx, pgx.TxOptions{})
	if err != nil {
		return credstore.Credential{}, "", err
	}
	defer func() { _ = tx.Rollback(ctx) }()
	if err := tenancy.ApplyTenant(ctx, tx); err != nil {
		return credstore.Credential{}, "", err
	}
	q := dbx.New(tx)
	if err := checkOwnedLimit(ctx, tx, tenantID, in, s.clock()); err != nil {
		return credstore.Credential{}, "", err
	}
	row, err := s.insert(ctx, q, tenantID, plain, in, uuid.Nil)
	if err != nil {
		return credstore.Credential{}, "", err
	}
	issued := credentialFromRow(row)
	if err := writeAudit(ctx, q, row.TenantID, by, AuditActionKeyIssue,
		map[string]any{}, keyAuditOf(issued)); err != nil {
		return credstore.Credential{}, "", err
	}
	if err := tx.Commit(ctx); err != nil {
		return credstore.Credential{}, "", err
	}
	return issued, plain, nil
}

// Rotate mints a successor with the same scope/kinds/flags and owner
// (issued_by) as the predecessor and sets the predecessor's `retires_at` to
// now()+rotationGrace. The api_key_rotate audit row naming by is written in
// the same transaction (#2609): before is the predecessor, after is the
// successor and the predecessor's retirement.
func (s *Store) Rotate(ctx context.Context, tenantID string, predecessorID uuid.UUID, by Actor) (credstore.Credential, string, time.Time, error) {
	return s.RotateWithGrace(ctx, tenantID, predecessorID, by, s.rotationGrace, nil)
}

// ErrOtherUsersKey is the refusal of RotationAllowed.
var ErrOtherUsersKey = errors.New("this key belongs to another user and cannot be rotated; revoke it instead")

// RotationAllowed refuses a rotation whose successor caller must not get, for
// every caller, admins included. A rotate returns the new plaintext, so
// another user's key is refused: holding it would be acting as that user. It
// can still be revoked.
func RotationAllowed(caller credstore.Credential) func(credstore.Credential) error {
	return func(key credstore.Credential) error {
		if credstore.OwnedByUser(key) {
			owner, _ := credstore.CallerUserID(key)
			if self, isUser := credstore.CallerUserID(caller); !isUser || self != owner {
				return ErrOtherUsersKey
			}
		}
		return nil
	}
}

// RotateIf is Rotate with a check on the locked predecessor.
func (s *Store) RotateIf(ctx context.Context, tenantID string, predecessorID uuid.UUID, by Actor, allow func(credstore.Credential) error) (credstore.Credential, string, time.Time, error) {
	return s.RotateWithGrace(ctx, tenantID, predecessorID, by, s.rotationGrace, allow)
}

// RotateWithGrace is Rotate with the caller's grace window: the gRPC admin
// service rotates with the credstore's, not this store's (#3245). allow, when
// not nil, sees the locked predecessor and its error refuses the rotation.
func (s *Store) RotateWithGrace(ctx context.Context, tenantID string, predecessorID uuid.UUID, by Actor, grace time.Duration, allow func(credstore.Credential) error) (credstore.Credential, string, time.Time, error) {
	tx, err := s.pool.BeginTx(ctx, pgx.TxOptions{})
	if err != nil {
		return credstore.Credential{}, "", time.Time{}, err
	}
	defer func() { _ = tx.Rollback(ctx) }()
	if err := tenancy.ApplyTenant(ctx, tx); err != nil {
		return credstore.Credential{}, "", time.Time{}, err
	}
	q := dbx.New(tx)

	tIDU, err := uuidToPg(tenantID)
	if err != nil {
		return credstore.Credential{}, "", time.Time{}, err
	}
	// Locked, so a second rotate or a revoke of this key waits and then sees
	// this one's outcome (#3245).
	pred, err := q.GetAPIKeyByIDForUpdate(ctx, dbx.GetAPIKeyByIDForUpdateParams{TenantID: tIDU, ID: pgtype.UUID{Bytes: predecessorID, Valid: true}})
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return credstore.Credential{}, "", time.Time{}, ErrUnknownKey
		}
		return credstore.Credential{}, "", time.Time{}, err
	}
	// An expired key is as dead as a retired one: a successor gets a fresh TTL.
	if pred.RevokedAt.Valid || pred.RetiresAt.Valid ||
		(pred.ExpiresAt.Valid && s.clock().After(pred.ExpiresAt.Time)) {
		return credstore.Credential{}, "", time.Time{}, ErrUnknownKey
	}
	// #3223: a successor's secret would go to whoever rotates, who could
	// exchange it and act as the owner. It would also restart the expiry.
	if pred.Purpose != nil && *pred.Purpose == credstore.PurposeAPIAccess {
		return credstore.Credential{}, "", time.Time{}, ErrPersonalKeyNotRotatable
	}
	if allow != nil {
		if err := allow(credentialFromRow(pred)); err != nil {
			return credstore.Credential{}, "", time.Time{}, err
		}
	}
	// #3336: after allow, so the caller's own refusal wins.
	if slices.Contains(pred.AllowedKinds, credstore.KindCalendarRead) {
		return credstore.Credential{}, "", time.Time{}, ErrCalendarTokenNotRotatable
	}

	in := IssueInput{
		ScopePredicate: string(pred.ScopePredicate),
		AllowedKinds:   pred.AllowedKinds,
		TTL:            time.Duration(pred.TtlSeconds) * time.Second,
		IsAdmin:        pred.IsAdmin,
		IsApprover:     pred.IsApprover,
		OwnerRoles:     pred.OwnerRoles,
	}
	// A successor keeps its predecessor's name (#2384) and purpose
	// (#2849): rotating a policy-sync key must not mint a general one.
	if pred.Label != nil {
		in.Label = *pred.Label
	}
	if pred.Purpose != nil {
		in.Purpose = *pred.Purpose
	}
	if pred.MintedBy.Valid {
		if u, uerr := uuidFromPg(pred.MintedBy); uerr == nil {
			in.MintedBy = &u
		}
	}
	// #2503: the successor stays bound to the predecessor's owner. Dropping
	// issued_by turned a user's personal token into an unbound machine key,
	// whose copied owner_roles label then counts as its own grant.
	if pred.IssuedBy.Valid {
		if u, uerr := uuidFromPg(pred.IssuedBy); uerr == nil {
			in.IssuedBy = &u
		}
	}
	predUU, _ := uuidFromPg(pred.ID)
	plain, err := bearer.Generate(s.prefix)
	if err != nil {
		return credstore.Credential{}, "", time.Time{}, err
	}
	row, err := s.insert(ctx, q, tenantID, plain, in, predUU)
	if err != nil {
		return credstore.Credential{}, "", time.Time{}, err
	}

	retiresAt := s.clock().Add(grace)
	if err := q.SetAPIKeyRetiresAt(ctx, dbx.SetAPIKeyRetiresAtParams{
		TenantID:  tIDU,
		ID:        pred.ID,
		RetiresAt: pgtype.Timestamptz{Time: retiresAt, Valid: true},
	}); err != nil {
		return credstore.Credential{}, "", time.Time{}, err
	}

	successor := credentialFromRow(row)
	predecessor := credentialFromRow(pred)
	retired := predecessor
	retired.RetiresAt = retiresAt
	if err := writeAudit(ctx, q, tIDU, by, AuditActionKeyRotate,
		map[string]any{"predecessor": keyAuditOf(predecessor)},
		map[string]any{"predecessor": keyAuditOf(retired), "successor": keyAuditOf(successor)}); err != nil {
		return credstore.Credential{}, "", time.Time{}, err
	}

	if err := tx.Commit(ctx); err != nil {
		return credstore.Credential{}, "", time.Time{}, err
	}
	return successor, plain, retiresAt, nil
}

// Revoke flips revoked_at on the key. The api_key_revoke audit row naming by
// is written in the same transaction (#2609); revoking a key that is already
// revoked changes nothing and writes no row.
func (s *Store) Revoke(ctx context.Context, tenantID string, id uuid.UUID, by Actor) error {
	tx, err := s.pool.BeginTx(ctx, pgx.TxOptions{})
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback(ctx) }()
	if err := tenancy.ApplyTenant(ctx, tx); err != nil {
		return err
	}
	q := dbx.New(tx)
	tIDU, err := uuidToPg(tenantID)
	if err != nil {
		return err
	}
	cur, err := q.GetAPIKeyByIDForUpdate(ctx, dbx.GetAPIKeyByIDForUpdateParams{TenantID: tIDU, ID: pgtype.UUID{Bytes: id, Valid: true}})
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return ErrUnknownKey
		}
		return err
	}
	if cur.RevokedAt.Valid {
		// Already revoked: leave revoked_at where the first revoke put it.
		return nil
	}
	if err := q.RevokeAPIKey(ctx, dbx.RevokeAPIKeyParams{TenantID: tIDU, ID: pgtype.UUID{Bytes: id, Valid: true}}); err != nil {
		return err
	}
	before := keyAuditOf(credentialFromRow(cur))
	after := before
	after.Revoked = true
	if err := writeAudit(ctx, q, tIDU, by, AuditActionKeyRevoke, before, after); err != nil {
		return err
	}
	return tx.Commit(ctx)
}

// List returns active credentials for the tenant in context. Never includes
// bearer plaintexts.
func (s *Store) List(ctx context.Context, tenantID string) ([]credstore.Credential, error) {
	tx, err := s.pool.BeginTx(ctx, pgx.TxOptions{AccessMode: pgx.ReadOnly})
	if err != nil {
		return nil, err
	}
	defer func() { _ = tx.Rollback(ctx) }()
	if err := tenancy.ApplyTenant(ctx, tx); err != nil {
		return nil, err
	}
	q := dbx.New(tx)
	tIDU, err := uuidToPg(tenantID)
	if err != nil {
		return nil, err
	}
	rows, err := q.ListAPIKeysByTenant(ctx, tIDU)
	if err != nil {
		return nil, err
	}
	out := make([]credstore.Credential, 0, len(rows))
	for _, r := range rows {
		out = append(out, credentialFromRow(r))
	}
	return out, nil
}

// Authenticate resolves a plaintext bearer to its credential. Returns
// ErrUnknownKey on no-match / revoked / retired-past-grace / expired.
// On success, last_used_at is bumped best-effort (failure logged, never
// blocks the request).
func (s *Store) Authenticate(ctx context.Context, token string) (credstore.Credential, error) {
	return s.authenticate(ctx, token, true)
}

// Identify resolves a plaintext bearer to its credential like Authenticate,
// but does not bump last_used_at: it is for a caller that only needs to
// know which key it was shown, such as the HTTP gate that refuses
// policy-sync keys (#2849) before a request it will not serve.
func (s *Store) Identify(ctx context.Context, token string) (credstore.Credential, error) {
	return s.authenticate(ctx, token, false)
}

func (s *Store) authenticate(ctx context.Context, token string, touch bool) (credstore.Credential, error) {
	if len(token) == 0 {
		return credstore.Credential{}, ErrUnknownKey
	}
	hash := s.hasher.Hash(token)
	// Bounded, as the credstore's gate lookups are (#3245).
	ctx, cancel := context.WithTimeout(ctx, userGateTimeout)
	defer cancel()
	q := dbx.New(s.authPool)
	row, err := q.GetAPIKeyByHash(ctx, hash)
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return credstore.Credential{}, ErrUnknownKey
		}
		return credstore.Credential{}, err
	}
	now := s.clock()
	if row.RevokedAt.Valid {
		return credstore.Credential{}, ErrUnknownKey
	}
	if row.RetiresAt.Valid && now.After(row.RetiresAt.Time) {
		return credstore.Credential{}, ErrUnknownKey
	}
	if row.ExpiresAt.Valid && now.After(row.ExpiresAt.Time) {
		return credstore.Credential{}, ErrUnknownKey
	}
	// A key owned by a user dies with the user's access (#1915).
	if row.IssuedBy.Valid {
		ok, uerr := userCanAuthenticate(ctx, q, row.TenantID, row.IssuedBy)
		if uerr != nil {
			return credstore.Credential{}, uerr
		}
		if !ok {
			return credstore.Credential{}, ErrUnknownKey
		}
	}
	if !touch {
		return credentialFromRow(row), nil
	}
	// Best-effort last_used_at bump; never blocks.
	go func() {
		bctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		defer cancel()
		_ = q.TouchAPIKeyLastUsed(bctx, hash)
	}()
	return credentialFromRow(row), nil
}

// userGateTimeout bounds each per-request lookup made while authenticating.
const userGateTimeout = 2 * time.Second

// UserCanAuthenticate implements credstore.UserGate (#1915): the owner of a
// user-bound key must still be able to sign in (users.SignInAllowed). Runs
// on the BYPASSRLS authPool, like the hash lookup, because it executes
// before any tenant context exists; tenant_id is matched explicitly. No
// cache: every user-bound key auth reads the row, so a deactivation is
// seen on the next request.
//
// A non-empty keyID names the key's api_keys row, which must be live (see
// keyLive; #1947, #1995). Deactivation revokes the row durably but the
// credstore's in-memory record only on the replica that ran it; without
// this read, re-activating the user (a SCIM reprovision) would reopen the
// key on every other replica until restart.
func (s *Store) UserCanAuthenticate(tenantID, userID, keyID string) (bool, error) {
	tid, err := uuidToPg(tenantID)
	if err != nil {
		return false, nil
	}
	uid, err := uuidToPg(userID)
	if err != nil {
		return false, nil
	}
	ctx, cancel := context.WithTimeout(context.Background(), userGateTimeout)
	defer cancel()
	q := dbx.New(s.authPool)
	if keyID != "" {
		ok, kerr := keyLive(ctx, q, tid, keyID, s.clock())
		if kerr != nil || !ok {
			return false, kerr
		}
	}
	return userCanAuthenticate(ctx, q, tid, uid)
}

// KeyCanAuthenticate implements credstore.UserGate for a persisted key with
// no user (#1964): admin-minted and push keys. The key's api_keys row must
// exist, not be revoked, and be inside its rotation grace and TTL (#1995).
// Like UserCanAuthenticate it reads the row on
// every authentication, uncached, so a revocation committed on any replica
// is refused here from the next request.
func (s *Store) KeyCanAuthenticate(tenantID, keyID string) (bool, error) {
	tid, err := uuidToPg(tenantID)
	if err != nil {
		return false, nil
	}
	ctx, cancel := context.WithTimeout(context.Background(), userGateTimeout)
	defer cancel()
	return keyLive(ctx, dbx.New(s.authPool), tid, keyID, s.clock())
}

// keyLive reports whether the api_keys row named by keyID exists in
// tenantID, is not revoked, and at now is neither past its retires_at nor
// its expires_at. A malformed id or a missing row refuses.
//
// The time checks matter across replicas (#1995): a rotation on replica A
// sets the predecessor's retires_at only in A's memory and in the row, so
// replica B, which loaded the key at boot, learns of the grace deadline
// only here. The checks mirror Authenticate's.
func keyLive(ctx context.Context, q *dbx.Queries, tenantID pgtype.UUID, keyID string, now time.Time) (bool, error) {
	kid, err := keyIDToPg(keyID)
	if err != nil {
		return false, nil
	}
	row, err := q.GetAPIKeyByID(ctx, dbx.GetAPIKeyByIDParams{TenantID: tenantID, ID: kid})
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return false, nil
		}
		return false, fmt.Errorf("apikeystore: key status: %w", err)
	}
	if row.RevokedAt.Valid {
		return false, nil
	}
	if row.RetiresAt.Valid && now.After(row.RetiresAt.Time) {
		return false, nil
	}
	if row.ExpiresAt.Valid && now.After(row.ExpiresAt.Time) {
		return false, nil
	}
	return true, nil
}

// userCanAuthenticate reports whether the users row (tenantID, userID)
// exists and may sign in. A missing row refuses.
func userCanAuthenticate(ctx context.Context, q *dbx.Queries, tenantID, userID pgtype.UUID) (bool, error) {
	u, err := q.GetUserByID(ctx, dbx.GetUserByIDParams{TenantID: tenantID, ID: userID})
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return false, nil
		}
		return false, fmt.Errorf("apikeystore: owner status: %w", err)
	}
	return users.SignInAllowed(u.Status, u.Active), nil
}

// --- helpers ---

func (s *Store) insert(ctx context.Context, q *dbx.Queries, tenantID, plain string, in IssueInput, rotatedFrom uuid.UUID) (dbx.ApiKey, error) {
	tIDU, err := uuidToPg(tenantID)
	if err != nil {
		return dbx.ApiKey{}, err
	}
	id := pgtype.UUID{Bytes: uuid.New(), Valid: true}
	tokenHash := s.hasher.Hash(plain)
	scope := []byte(in.ScopePredicate)
	if len(scope) == 0 {
		scope = []byte("{}")
	}
	kinds := in.AllowedKinds
	if kinds == nil {
		kinds = []string{}
	}
	roles := in.OwnerRoles
	if roles == nil {
		roles = []string{}
	}
	var expiresAt pgtype.Timestamptz
	if in.TTL > 0 {
		expiresAt = pgtype.Timestamptz{Time: s.clock().Add(in.TTL), Valid: true}
	}
	var rotPg pgtype.UUID
	if rotatedFrom != uuid.Nil {
		rotPg = pgtype.UUID{Bytes: rotatedFrom, Valid: true}
	}
	var issuedBy pgtype.UUID
	if in.IssuedBy != nil {
		issuedBy = pgtype.UUID{Bytes: *in.IssuedBy, Valid: true}
	}
	var mintedBy pgtype.UUID
	if in.MintedBy != nil {
		mintedBy = pgtype.UUID{Bytes: *in.MintedBy, Valid: true}
	}
	var label *string
	if in.Label != "" {
		label = &in.Label
	}
	var purpose *string
	if in.Purpose != "" {
		purpose = &in.Purpose
	}
	row, err := q.InsertAPIKey(ctx, dbx.InsertAPIKeyParams{
		ID:             id,
		TenantID:       tIDU,
		TokenHash:      tokenHash,
		ScopePredicate: scope,
		AllowedKinds:   kinds,
		IssuedBy:       issuedBy,
		ExpiresAt:      expiresAt,
		RotatedFrom:    rotPg,
		IsAdmin:        in.IsAdmin,
		IsApprover:     in.IsApprover,
		OwnerRoles:     roles,
		Last4:          bearer.Last4(plain),
		TtlSeconds:     int64(in.TTL.Seconds()),
		MintedBy:       mintedBy,
		Label:          label,
		Purpose:        purpose,
	})
	return row, err
}

func credentialFromRow(row dbx.ApiKey) credstore.Credential {
	idUU, _ := uuidFromPg(row.ID)
	tenUU, _ := uuidFromPg(row.TenantID)
	credID := "key_" + idUU.String()
	// Slice 108: when api_keys.issued_by is set (slice 034 OIDC flow set it from
	// the IdP-provisioned users.id), thread it through as cred.UserID so /v1/me
	// can resolve to a real users row. When unset (bootstrap admin keys, where
	// no users row exists), fall back to the credential id — handlers that need a
	// real users.id check the parse and degrade gracefully.
	userID := credID
	if row.IssuedBy.Valid {
		if u, err := uuidFromPg(row.IssuedBy); err == nil {
			userID = u.String()
		}
	}
	c := credstore.Credential{
		ID:             credID,
		TenantID:       tenUU.String(),
		ScopePredicate: string(row.ScopePredicate),
		Kinds:          append([]string(nil), row.AllowedKinds...),
		TTL:            time.Duration(row.TtlSeconds) * time.Second,
		IssuedAt:       row.IssuedAt.Time,
		Last4:          row.Last4,
		IsAdmin:        row.IsAdmin,
		IsApprover:     row.IsApprover,
		UserID:         userID,
		OwnerRoles:     append([]string(nil), row.OwnerRoles...),
	}
	if row.LastUsedAt.Valid {
		c.LastUsedAt = row.LastUsedAt.Time
	}
	if row.Purpose != nil {
		c.Purpose = *row.Purpose
	}
	if row.MintedBy.Valid {
		if u, err := uuidFromPg(row.MintedBy); err == nil {
			c.MintedBy = u.String()
		}
	}
	if row.Label != nil {
		c.Label = *row.Label
	}
	if row.RetiresAt.Valid {
		c.RetiresAt = row.RetiresAt.Time
	}
	if row.RotatedFrom.Valid {
		ruu, _ := uuidFromPg(row.RotatedFrom)
		c.RotatedFrom = "key_" + ruu.String()
	}
	return c
}

func uuidToPg(s string) (pgtype.UUID, error) {
	u, err := uuid.Parse(s)
	if err != nil {
		return pgtype.UUID{}, fmt.Errorf("apikeystore: invalid uuid %q: %w", s, err)
	}
	return pgtype.UUID{Bytes: u, Valid: true}, nil
}

func uuidFromPg(p pgtype.UUID) (uuid.UUID, error) {
	if !p.Valid {
		return uuid.Nil, errors.New("apikeystore: null uuid")
	}
	return uuid.UUID(p.Bytes), nil
}
