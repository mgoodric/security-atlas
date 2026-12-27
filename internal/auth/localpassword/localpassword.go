// Package localpassword changes and resets local passwords (#3226, ADR-0030).
//
// A signed-in person changes their own password by proving the current one.
// An admin can issue a single-use, expiring reset link; the person who opens
// it chooses the password. An operator with database access can set one from
// atlas-cli when the only admin is locked out.
//
// Every one of the three ends the person's other sessions in the same
// transaction as the credential write, and writes a me_audit_log row there.
// Only an existing local_credentials row is ever updated, so an account that
// signs in through SSO alone never gains a password.
//
// A link carries "<tenant id>.<secret>", as a local invite does (ADR-0029);
// only the keyed HMAC of the secret is stored. Nothing here logs a token or a
// password.
package localpassword

import (
	"context"
	"crypto/rand"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/mgoodric/security-atlas/internal/auth/bearer"
	"github.com/mgoodric/security-atlas/internal/auth/invites"
	"github.com/mgoodric/security-atlas/internal/auth/password"
	"github.com/mgoodric/security-atlas/internal/auth/superadmin"
	"github.com/mgoodric/security-atlas/internal/authz"
	"github.com/mgoodric/security-atlas/internal/db/dbx"
	"github.com/mgoodric/security-atlas/internal/tenancy"
)

// TTL is how long a reset link works. It is shorter than an invite's: a reset
// link opens an account that already holds data.
const TTL = 24 * time.Hour

// NoCheckerReason is what a person is told when links cannot work because the
// server was started without the pool the super-admin check reads through.
const NoCheckerReason = "password reset links are unavailable: the server was started without DATABASE_URL"

// me_audit_log actions (migration 20261336000000).
const (
	ActionChange        = "local_password_change"
	ActionResetIssue    = "local_password_reset_issue"
	ActionResetAccept   = "local_password_reset_accept"
	ActionResetOperator = "local_password_reset_operator"
)

const pgUniqueViolation = "23505"

var (
	// ErrInvalidLink is the one answer for every link that cannot be used.
	ErrInvalidLink = errors.New("this password reset link is not valid. Ask your administrator for a new one")
	// ErrWrongPassword means the current password did not match.
	ErrWrongPassword = errors.New("the current password is incorrect")
	// ErrNoLocalPassword means the account signs in some other way only, or
	// cannot sign in at all.
	ErrNoLocalPassword = errors.New("this account has no local password to change")
	// ErrNotAdmin means the caller is not a signed-in admin of the tenant.
	ErrNotAdmin = errors.New("only a signed-in admin can issue a password reset link")
	// ErrSelf means an admin asked for a link for their own account, which
	// would skip the current-password check.
	ErrSelf = errors.New("change your own password in Settings")
	// ErrSuperAdmin means a tenant admin asked for a link that would open a
	// platform-wide account.
	ErrSuperAdmin = errors.New("only a super admin can reset a super admin's password")
	// ErrNotFound means the tenant has no such user.
	ErrNotFound = errors.New("user not found")
	// ErrConflict means another link was issued for this user at the same time.
	ErrConflict = errors.New("another reset link was just issued for this user. Try again")
)

// SuperAdmins answers both halves of the link guard. The issuer must hold the
// power now; the target is protected if its person holds a grant at all, since
// a tenant admin can disable a row and enable it again.
type SuperAdmins interface {
	superadmin.Grants
	// Pin answers through one connection taken at the call.
	Pin(ctx context.Context) (superadmin.Grants, func(), error)
}

// Store runs under RLS. Every query also names the tenant, so it is correct on
// the BYPASSRLS pool atlas-cli uses.
type Store struct {
	pool   *pgxpool.Pool
	hasher *bearer.Hasher
	// superAdmins answers for a person, not for one of their per-tenant
	// rows, so it reads through the BYPASSRLS pool.
	superAdmins SuperAdmins
}

// NewStore returns a Store. hasher hashes link secrets and superAdmins guards
// them; both may be nil for a caller that only uses OperatorSet. Without
// superAdmins no link is issued or redeemed.
func NewStore(pool *pgxpool.Pool, hasher *bearer.Hasher, superAdmins SuperAdmins) *Store {
	return &Store{pool: pool, hasher: hasher, superAdmins: superAdmins}
}

func (s *Store) inTenant(ctx context.Context, tenantID uuid.UUID, fn func(context.Context, pgx.Tx) error) error {
	ctx, err := tenancy.WithTenant(ctx, tenantID.String())
	if err != nil {
		return err
	}
	tx, err := s.pool.BeginTx(ctx, pgx.TxOptions{})
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback(ctx) }()
	if err := tenancy.ApplyTenant(ctx, tx); err != nil {
		return err
	}
	if err := fn(ctx, tx); err != nil {
		return err
	}
	return tx.Commit(ctx)
}

// account is a user who holds a local password and may sign in.
type account struct {
	email string
	hash  string
}

func readAccount(ctx context.Context, tx pgx.Tx, tenantID, userID uuid.UUID) (account, error) {
	var a account
	err := tx.QueryRow(ctx,
		`SELECT u.email, c.password_hash
		   FROM users u
		   JOIN local_credentials c ON c.tenant_id = u.tenant_id AND c.user_id = u.id
		  WHERE u.tenant_id = $1 AND u.id = $2 AND u.status = 'active' AND u.active`,
		tenantID, userID).Scan(&a.email, &a.hash)
	if errors.Is(err, pgx.ErrNoRows) {
		return account{}, ErrNoLocalPassword
	}
	if err != nil {
		return account{}, fmt.Errorf("localpassword: read account: %w", err)
	}
	return a, nil
}

// setPassword updates an existing credential. ifHash, when not empty, is the
// hash the caller verified: a password changed since then is not overwritten.
func setPassword(ctx context.Context, tx pgx.Tx, tenantID, userID uuid.UUID, newHash, ifHash string) error {
	tag, err := tx.Exec(ctx,
		`UPDATE local_credentials
		    SET password_hash = $3, algo = $4, updated_at = now()
		  WHERE tenant_id = $1 AND user_id = $2 AND ($5 = '' OR password_hash = $5)`,
		tenantID, userID, newHash, password.Algorithm, ifHash)
	if err != nil {
		return fmt.Errorf("localpassword: write credential: %w", err)
	}
	if tag.RowsAffected() != 1 {
		return ErrWrongPassword
	}
	return nil
}

// keep names the one session a self-service change leaves signed in.
type keep struct {
	jti       string
	sessionID string
}

// endSessions ends every sign-in the user holds except kept: session rows,
// issued JWTs and sign-ins still in flight (by session version),
// authorization and device codes not yet redeemed, and open reset links. API
// keys are not sessions and are left alone.
func (s *Store) endSessions(ctx context.Context, tx pgx.Tx, tenantID, userID uuid.UUID, kept keep) (revoked int64, err error) {
	steps := []struct {
		what, sql string
		args      []any
	}{
		{"revoke sessions", `UPDATE sessions SET revoked_at = now()
			WHERE tenant_id = $1 AND user_id = $2 AND revoked_at IS NULL AND id <> $3`,
			[]any{tenantID, userID, kept.sessionID}},
		// Every earlier sign-in, finished or not, now has an old version.
		// not_before is a record only, on the database's clock.
		{"cut off tokens", `INSERT INTO user_session_cutoffs (user_id, version, not_before, keep_jti)
			VALUES ($1, 1, now(), NULLIF($2, ''))
			ON CONFLICT (user_id) DO UPDATE SET keep_jti = EXCLUDED.keep_jti,
				version = user_session_cutoffs.version + 1, not_before = now()`,
			[]any{userID, kept.jti}},
		{"keep the caller's session", `UPDATE sessions SET session_version =
				(SELECT version FROM user_session_cutoffs WHERE user_id = $2)
			WHERE tenant_id = $1 AND user_id = $2 AND id = $3`,
			[]any{tenantID, userID, kept.sessionID}},
		{"drop authorization codes", `UPDATE oauth_auth_codes SET consumed_at = now()
			WHERE user_id = $1 AND consumed_at IS NULL`, []any{userID}},
		{"drop device codes", `UPDATE oauth_device_codes SET consumed_at = now()
			WHERE approved_by_user_id = $1 AND consumed_at IS NULL`, []any{userID}},
		{"close reset links", `UPDATE local_password_resets SET cancelled_at = now()
			WHERE tenant_id = $1 AND user_id = $2 AND used_at IS NULL AND cancelled_at IS NULL`,
			[]any{tenantID, userID}},
	}
	for i, step := range steps {
		tag, err := tx.Exec(ctx, step.sql, step.args...)
		if err != nil {
			return 0, fmt.Errorf("localpassword: %s: %w", step.what, err)
		}
		if i == 0 {
			revoked = tag.RowsAffected()
		}
	}
	return revoked, nil
}

// auditState has no field that can hold a password, a secret or a hash.
type auditState struct {
	Email     string     `json:"email"`
	LinkID    *uuid.UUID `json:"link_id,omitempty"`
	IssuedBy  *uuid.UUID `json:"issued_by,omitempty"`
	ExpiresAt *time.Time `json:"expires_at,omitempty"`
}

func audit(ctx context.Context, tx pgx.Tx, tenantID, actorID uuid.UUID, principal, action string, after auditState) error {
	blob, err := json.Marshal(after)
	if err != nil {
		return fmt.Errorf("localpassword: audit: %w", err)
	}
	if err := dbx.New(tx).InsertMeAuditLog(ctx, dbx.InsertMeAuditLogParams{
		TenantID:       pgtype.UUID{Bytes: tenantID, Valid: true},
		UserID:         pgtype.UUID{Bytes: actorID, Valid: true},
		Action:         action,
		Before:         []byte("{}"),
		After:          blob,
		ActorPrincipal: &principal,
	}); err != nil {
		return fmt.Errorf("localpassword: audit %s: %w", action, err)
	}
	return nil
}

// ChangeInput is a signed-in person's request to change their own password.
type ChangeInput struct {
	TenantID uuid.UUID
	UserID   uuid.UUID
	// JTI and SessionID are the caller's own sign-in, which stays.
	JTI       string
	SessionID string
	Current   string
	New       string
}

// Change replaces the caller's password after verifying the current one, and
// ends their other sessions. It returns ErrWrongPassword, ErrNoLocalPassword
// or password.ErrPolicy. Rate limiting is the caller's job.
func (s *Store) Change(ctx context.Context, in ChangeInput) error {
	var a account
	err := s.inTenant(ctx, in.TenantID, func(ctx context.Context, tx pgx.Tx) error {
		var err error
		a, err = readAccount(ctx, tx, in.TenantID, in.UserID)
		return err
	})
	if err != nil {
		return err
	}
	// An over-long input is never the password and is not worth hashing.
	if len(in.Current) > 4*password.MaxLength {
		return ErrWrongPassword
	}
	ok, err := password.Verify(in.Current, a.hash)
	if err != nil {
		return fmt.Errorf("localpassword: verify: %w", err)
	}
	if !ok {
		return ErrWrongPassword
	}
	if err := password.CheckPolicy(in.New, a.email); err != nil {
		return err
	}
	hash, err := password.Hash(in.New)
	if err != nil {
		return err
	}
	return s.inTenant(ctx, in.TenantID, func(ctx context.Context, tx pgx.Tx) error {
		if err := setPassword(ctx, tx, in.TenantID, in.UserID, hash, a.hash); err != nil {
			return err
		}
		if _, err := s.endSessions(ctx, tx, in.TenantID, in.UserID, keep{jti: in.JTI, sessionID: in.SessionID}); err != nil {
			return err
		}
		return audit(ctx, tx, in.TenantID, in.UserID, "user:"+in.UserID.String(),
			ActionChange, auditState{Email: a.email})
	})
}

// EndOtherSignIns ends every sign-in the user holds except the caller's, the
// tokens those sign-ins already issued included ("sign out other devices"),
// and returns how many sessions it ended. homeTenantID is the tenant of the
// user row, which a token switched to another tenant is not on. keepJTI is the
// one token that stays, so it is the one the caller is using, not its sign-in
// ID; keepSessionID is the caller's session row. Either may be empty.
func (s *Store) EndOtherSignIns(ctx context.Context, homeTenantID, userID uuid.UUID, keepJTI, keepSessionID string) (ended int64, err error) {
	err = s.inTenant(ctx, homeTenantID, func(ctx context.Context, tx pgx.Tx) error {
		ended, err = s.endSessions(ctx, tx, homeTenantID, userID, keep{jti: keepJTI, sessionID: keepSessionID})
		return err
	})
	return ended, err
}

// issuerMayReset is the authority a link carries. It is checked when the link
// is issued and again when it is used: the issuer must still be an active
// admin of the tenant, and, for a super_admin target, a super_admin. With
// lock, the issuer's rows are held to the end of the transaction.
func (s *Store) issuerMayReset(ctx context.Context, tx pgx.Tx, grants superadmin.Grants, tenantID, issuer, target uuid.UUID, lock bool) error {
	q := `SELECT 1 FROM users u
		JOIN user_roles ur ON ur.tenant_id = u.tenant_id AND ur.user_id = u.id::text
		WHERE u.tenant_id = $1 AND u.id = $2 AND u.status = 'active' AND u.active AND ur.role = $3`
	if lock {
		q += ` FOR SHARE`
	}
	var one int
	err := tx.QueryRow(ctx, q, tenantID, issuer, string(authz.RoleAdmin)).Scan(&one)
	if errors.Is(err, pgx.ErrNoRows) {
		return ErrNotAdmin
	}
	if err != nil {
		return fmt.Errorf("localpassword: check issuer: %w", err)
	}
	// Before the super-admin check, which reads every tenant: a foreign id
	// must answer "not found" whoever it belongs to.
	var exists bool
	if err := tx.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM users WHERE tenant_id = $1 AND id = $2)`,
		tenantID, target).Scan(&exists); err != nil {
		return fmt.Errorf("localpassword: look up user: %w", err)
	}
	if !exists {
		return ErrNotFound
	}
	// Also first: an account no link could open answers as such, and says
	// nothing about who is a super admin.
	if _, err := readAccount(ctx, tx, tenantID, target); err != nil {
		return err
	}
	if grants == nil {
		return superadmin.ErrNoPool
	}
	targetSuper, err := grants.HasGrantAnyStatus(ctx, target)
	if err != nil {
		return fmt.Errorf("localpassword: check target: %w", err)
	}
	if !targetSuper {
		return nil
	}
	issuerSuper, err := grants.IsSuperAdmin(ctx, issuer)
	if err != nil {
		return fmt.Errorf("localpassword: check issuer: %w", err)
	}
	if !issuerSuper {
		return ErrSuperAdmin
	}
	return nil
}

// Actor is the admin issuing a link.
type Actor struct {
	UserID    uuid.UUID
	Principal string
}

// Link is an issued reset link, without its secret.
type Link struct {
	ID        uuid.UUID `json:"id"`
	Email     string    `json:"email"`
	ExpiresAt time.Time `json:"expires_at"`
}

// Issue creates a reset link for target and returns its token, which cannot be
// read again. An earlier open link for the same user stops working.
func (s *Store) Issue(ctx context.Context, tenantID uuid.UUID, actor Actor, target uuid.UUID) (Link, string, error) {
	b := make([]byte, 32)
	if _, err := rand.Read(b); err != nil {
		return Link{}, "", fmt.Errorf("localpassword: random secret: %w", err)
	}
	secret := base64.RawURLEncoding.EncodeToString(b)
	var out Link
	err := s.inTenant(ctx, tenantID, func(ctx context.Context, tx pgx.Tx) error {
		if err := s.issuerMayReset(ctx, tx, s.superAdmins, tenantID, actor.UserID, target, false); err != nil {
			return err
		}
		if target == actor.UserID {
			return ErrSelf
		}
		a, err := readAccount(ctx, tx, tenantID, target)
		if err != nil {
			return err
		}
		if _, err := tx.Exec(ctx,
			`UPDATE local_password_resets SET cancelled_at = now()
			  WHERE tenant_id = $1 AND user_id = $2 AND used_at IS NULL AND cancelled_at IS NULL`,
			tenantID, target); err != nil {
			return fmt.Errorf("localpassword: close earlier link: %w", err)
		}
		out.Email = a.email
		err = tx.QueryRow(ctx,
			`INSERT INTO local_password_resets (tenant_id, user_id, token_hash, expires_at, created_by)
			 VALUES ($1, $2, $3, now() + make_interval(secs => $4), $5)
			 RETURNING id, expires_at`,
			tenantID, target, s.hasher.Hash(secret), TTL.Seconds(), actor.UserID).Scan(&out.ID, &out.ExpiresAt)
		var pgErr *pgconn.PgError
		if errors.As(err, &pgErr) && pgErr.Code == pgUniqueViolation {
			return ErrConflict
		}
		if err != nil {
			return fmt.Errorf("localpassword: issue: %w", err)
		}
		return audit(ctx, tx, tenantID, actor.UserID, actor.Principal, ActionResetIssue,
			auditState{Email: out.Email, LinkID: &out.ID, ExpiresAt: &out.ExpiresAt})
	})
	if err != nil {
		return Link{}, "", err
	}
	return out, tenantID.String() + "." + secret, nil
}

const usableLink = `tenant_id = $1 AND token_hash = $2 AND used_at IS NULL
	AND cancelled_at IS NULL AND expires_at > now()`

// dead folds every reason a link cannot be used into ErrInvalidLink.
func dead(err error) error {
	switch {
	case errors.Is(err, ErrNotAdmin), errors.Is(err, ErrSuperAdmin), errors.Is(err, ErrNoLocalPassword),
		errors.Is(err, ErrNotFound):
		return ErrInvalidLink
	}
	return err
}

// Redeem uses a link once: it sets the password the person chose and ends all
// their sessions. A password that fails the policy returns password.ErrPolicy
// and leaves the link usable; every unusable link returns ErrInvalidLink. The
// link is looked up before the argon2id work, so a guessed token costs no hash.
func (s *Store) Redeem(ctx context.Context, token, plaintext string) error {
	tenantID, secret, err := invites.ParseToken(token)
	if err != nil {
		return ErrInvalidLink
	}
	if err := password.CheckPolicy(plaintext, ""); err != nil {
		return err
	}
	tokenHash := s.hasher.Hash(secret)

	var a account
	err = s.inTenant(ctx, tenantID, func(ctx context.Context, tx pgx.Tx) error {
		var userID, issuer uuid.UUID
		err := tx.QueryRow(ctx, `SELECT user_id, created_by FROM local_password_resets WHERE `+usableLink,
			tenantID, tokenHash).Scan(&userID, &issuer)
		if errors.Is(err, pgx.ErrNoRows) {
			return ErrInvalidLink
		}
		if err != nil {
			return fmt.Errorf("localpassword: look up link: %w", err)
		}
		if err := s.issuerMayReset(ctx, tx, s.superAdmins, tenantID, issuer, userID, false); err != nil {
			return dead(err)
		}
		a, err = readAccount(ctx, tx, tenantID, userID)
		return dead(err)
	})
	if err != nil {
		return err
	}
	if err := password.CheckPolicy(plaintext, a.email); err != nil {
		return err
	}
	hash, err := password.Hash(plaintext)
	if err != nil {
		return err
	}

	// Taken before the transaction that locks, as a grant takes its own.
	grants, release, err := s.superAdmins.Pin(ctx)
	if err != nil {
		return fmt.Errorf("localpassword: %w", err)
	}
	defer release()

	return s.inTenant(ctx, tenantID, func(ctx context.Context, tx pgx.Tx) error {
		// Held to commit: a grant made meanwhile would see neither this
		// reset nor be seen by the issuer check below (#3377).
		if err := LockAgainstGrants(ctx, tx); err != nil {
			return err
		}
		// The claim: of two concurrent uses, the second matches no row.
		var (
			linkID, userID, issuer uuid.UUID
		)
		err := tx.QueryRow(ctx,
			`UPDATE local_password_resets SET used_at = now() WHERE `+usableLink+`
			 RETURNING id, user_id, created_by`,
			tenantID, tokenHash).Scan(&linkID, &userID, &issuer)
		if errors.Is(err, pgx.ErrNoRows) {
			return ErrInvalidLink
		}
		if err != nil {
			return fmt.Errorf("localpassword: claim: %w", err)
		}
		if err := s.issuerMayReset(ctx, tx, grants, tenantID, issuer, userID, true); err != nil {
			return dead(err)
		}
		a, err := readAccount(ctx, tx, tenantID, userID)
		if err != nil {
			return dead(err)
		}
		if err := setPassword(ctx, tx, tenantID, userID, hash, ""); err != nil {
			return err
		}
		if _, err := s.endSessions(ctx, tx, tenantID, userID, keep{}); err != nil {
			return err
		}
		// The issuer held the link, so the row names them too.
		return audit(ctx, tx, tenantID, userID, "user:"+userID.String(), ActionResetAccept,
			auditState{Email: a.email, LinkID: &linkID, IssuedBy: &issuer})
	})
}

// OperatorSet sets the password of the local account with this email. It is
// atlas-cli's recovery path for a locked-out only admin, run by someone who
// already holds the database.
func (s *Store) OperatorSet(ctx context.Context, tenantID uuid.UUID, email, plaintext string) error {
	if err := password.CheckPolicy(plaintext, email); err != nil {
		return err
	}
	hash, err := password.Hash(plaintext)
	if err != nil {
		return err
	}
	return s.inTenant(ctx, tenantID, func(ctx context.Context, tx pgx.Tx) error {
		var userID uuid.UUID
		err := tx.QueryRow(ctx, `SELECT id FROM users WHERE tenant_id = $1 AND lower(email) = lower($2)`,
			tenantID, email).Scan(&userID)
		if errors.Is(err, pgx.ErrNoRows) {
			return ErrNotFound
		}
		if err != nil {
			return fmt.Errorf("localpassword: look up user: %w", err)
		}
		a, err := readAccount(ctx, tx, tenantID, userID)
		if err != nil {
			return err
		}
		if err := setPassword(ctx, tx, tenantID, userID, hash, ""); err != nil {
			return err
		}
		if _, err := s.endSessions(ctx, tx, tenantID, userID, keep{}); err != nil {
			return err
		}
		return audit(ctx, tx, tenantID, userID, "operator:atlas-cli", ActionResetOperator,
			auditState{Email: a.email})
	})
}

// Has reports which of the given users hold a local password.
func (s *Store) Has(ctx context.Context, tenantID uuid.UUID, userIDs []uuid.UUID) (map[uuid.UUID]bool, error) {
	out := map[uuid.UUID]bool{}
	if len(userIDs) == 0 {
		return out, nil
	}
	err := s.inTenant(ctx, tenantID, func(ctx context.Context, tx pgx.Tx) error {
		rows, err := tx.Query(ctx,
			`SELECT user_id FROM local_credentials WHERE tenant_id = $1 AND user_id = ANY($2)`,
			tenantID, userIDs)
		if err != nil {
			return fmt.Errorf("localpassword: list: %w", err)
		}
		defer rows.Close()
		for rows.Next() {
			var id uuid.UUID
			if err := rows.Scan(&id); err != nil {
				return fmt.Errorf("localpassword: list: %w", err)
			}
			out[id] = true
		}
		return rows.Err()
	})
	return out, err
}
