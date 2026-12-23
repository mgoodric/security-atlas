// Package invites stores local invites (#3225): an admin names a person and
// a role and gets a one-time link; the person opens it, sets a password and
// becomes a local user holding that role. ADR-0029.
//
// A link carries "<tenant id>.<secret>". The tenant id lets the
// unauthenticated accept path run under that tenant's RLS on the app pool;
// the secret is 256 random bits, and only its keyed HMAC (bearer.Hasher,
// ADR-0002) is stored. Nothing here logs a token.
//
// A link carries its issuer's authority. When that person stops being an
// active admin of the tenant, their open invites end for good: a database
// trigger sets ended_at (migration 20261342000000), and only a reissue by a
// current admin gives a new link.
//
// Create, Reissue and Accept take the tenant's admin-roster lock first, as
// every path that removes an admin does (users.LockAdmins).
//
// Every write made here adds its me_audit_log row in the same transaction.
package invites

import (
	"context"
	"crypto/rand"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"net/mail"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/mgoodric/security-atlas/internal/auth/bearer"
	"github.com/mgoodric/security-atlas/internal/auth/password"
	"github.com/mgoodric/security-atlas/internal/auth/users"
	"github.com/mgoodric/security-atlas/internal/authz"
	"github.com/mgoodric/security-atlas/internal/db/dbx"
	"github.com/mgoodric/security-atlas/internal/tenancy"
)

// TTL is how long a link works after it is created or reissued.
const TTL = 7 * 24 * time.Hour

const pgUniqueViolation = "23505"

// me_audit_log actions (migration 20261323000000).
const (
	ActionCreate  = "local_invite_create"
	ActionReissue = "local_invite_reissue"
	ActionCancel  = "local_invite_cancel"
	ActionAccept  = "local_invite_accept"
	ActionSetting = "tenant_local_invites_update"
)

var (
	// ErrInvalidLink is the one answer for every link that cannot be used:
	// malformed, unknown, used, expired, cancelled, replaced, switched off,
	// or for an email that has since gained an account.
	ErrInvalidLink = errors.New("this invite link is not valid. Ask your administrator for a new one")
	// ErrDisabled means the organisation has turned local invites off.
	ErrDisabled = errors.New("local invites are turned off for this organisation")
	// ErrAccountExists means the tenant already has a user with this email.
	ErrAccountExists = errors.New("an account with this email already exists. It was not changed")
	// ErrPending means the email already has an open invite.
	ErrPending = errors.New("this email already has a pending invite. Reissue or cancel it")
	// ErrNotAdmin means the caller is not a signed-in admin of the tenant.
	// An API key or machine client has no standing that could be re-checked
	// when the link is used, so it cannot issue one.
	ErrNotAdmin = errors.New("only a signed-in admin can issue an invite")
	// ErrNotMember means the caller has no account in this tenant, as when a
	// super admin has switched into it.
	ErrNotMember = errors.New("you cannot invite people here: your account belongs to another organisation, and a link works only while its sender is an admin of this one. Ask an admin of this organisation to send the invite")
	// ErrNotFound means no open invite has this id in the tenant.
	ErrNotFound = errors.New("pending invite not found")
	// ErrInvalidInput wraps a message about the request's fields.
	ErrInvalidInput = errors.New("invalid invite")
)

// Store runs under RLS on the app pool.
type Store struct {
	pool   *pgxpool.Pool
	hasher *bearer.Hasher
}

// NewStore returns a Store on the app pool, hashing link secrets with hasher.
func NewStore(pool *pgxpool.Pool, hasher *bearer.Hasher) *Store {
	return &Store{pool: pool, hasher: hasher}
}

// Actor is the admin behind a write: the user the audit row names (uuid.Nil
// for a caller that is not a user) and the credential's principal.
type Actor struct {
	UserID    uuid.UUID
	Principal string
	// SignedIn is true only for a person's own sign-in, never for an API key,
	// a token exchanged from one or a machine token. Create and Reissue
	// refuse an actor without it.
	SignedIn bool
}

// Why an open invite's link no longer works, apart from its expiry.
const (
	UnusableSenderNotAdmin = "sender_not_admin"
	UnusableAccountExists  = "account_exists"
)

// Invite is an open invite, without any secret.
type Invite struct {
	ID          uuid.UUID `json:"id"`
	Email       string    `json:"email"`
	DisplayName string    `json:"display_name"`
	Role        string    `json:"role"`
	ExpiresAt   time.Time `json:"expires_at"`
	CreatedAt   time.Time `json:"created_at"`
	Expired     bool      `json:"expired"`
	// InvitedBy is the email of the admin who created or last reissued the
	// link, and so holds it.
	InvitedBy string `json:"invited_by"`
	// Unusable is one of the Unusable reasons, or empty.
	Unusable string `json:"unusable,omitempty"`
}

// NewInput is a requested invite.
type NewInput struct {
	Email       string
	DisplayName string
	Role        string
}

// Validate trims the input and checks it. The role must be one of the
// canonical tenant roles, the same set role assignment accepts.
func (in NewInput) Validate() (NewInput, error) {
	in.Email = strings.TrimSpace(in.Email)
	in.DisplayName = strings.TrimSpace(in.DisplayName)
	in.Role = strings.TrimSpace(in.Role)
	bad := func(msg string) (NewInput, error) {
		return NewInput{}, fmt.Errorf("%w: %s", ErrInvalidInput, msg)
	}
	if in.DisplayName == "" || len(in.DisplayName) > 200 {
		return bad("name is required, at most 200 characters")
	}
	addr, err := mail.ParseAddress(in.Email)
	if err != nil || addr.Address != in.Email || len(in.Email) > 254 {
		return bad("a plain email address is required")
	}
	if !authz.IsCanonical(authz.Role(in.Role)) {
		return bad("unknown role: " + in.Role)
	}
	return in, nil
}

func newSecret() (string, error) {
	b := make([]byte, 32)
	if _, err := rand.Read(b); err != nil {
		return "", fmt.Errorf("invites: random secret: %w", err)
	}
	return base64.RawURLEncoding.EncodeToString(b), nil
}

// ParseToken splits a link token into its tenant and secret. A token of any
// other shape is ErrInvalidLink.
func ParseToken(token string) (uuid.UUID, string, error) {
	tenant, secret, ok := strings.Cut(token, ".")
	if !ok || len(secret) == 0 || len(secret) > 128 {
		return uuid.Nil, "", ErrInvalidLink
	}
	id, err := uuid.Parse(tenant)
	if err != nil || id == uuid.Nil {
		return uuid.Nil, "", ErrInvalidLink
	}
	return id, secret, nil
}

// inTenant runs fn in a transaction bound to tenantID's RLS context.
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

// enabled reads the tenant's setting. A tenant with no row has the default.
func enabled(ctx context.Context, tx pgx.Tx, tenantID uuid.UUID) (bool, error) {
	on := true
	err := tx.QueryRow(ctx, `SELECT local_invites_enabled FROM tenants WHERE id = $1`, tenantID).Scan(&on)
	if err != nil && !errors.Is(err, pgx.ErrNoRows) {
		return false, fmt.Errorf("invites: read setting: %w", err)
	}
	return on, nil
}

func requireEnabled(ctx context.Context, tx pgx.Tx, tenantID uuid.UUID) error {
	on, err := enabled(ctx, tx, tenantID)
	if err != nil {
		return err
	}
	if !on {
		return ErrDisabled
	}
	return nil
}

func emailTaken(ctx context.Context, tx pgx.Tx, tenantID uuid.UUID, email string) (bool, error) {
	var taken bool
	err := tx.QueryRow(ctx,
		`SELECT EXISTS (SELECT 1 FROM users WHERE tenant_id = $1 AND lower(email) = lower($2))`,
		tenantID, email).Scan(&taken)
	if err != nil {
		return false, fmt.Errorf("invites: look up email: %w", err)
	}
	return taken, nil
}

// activeAdmin reports whether userID is an active user of the tenant holding
// the admin role, which may assign every role an invite can carry. With lock,
// the rows are held to the end of the transaction, so a demotion, removal or
// deactivation either commits first and is seen, or waits. "Active" is the
// same test the migration's trigger and users.LockAdmins apply.
func activeAdmin(ctx context.Context, tx pgx.Tx, tenantID, userID uuid.UUID, lock bool) (bool, error) {
	q := `SELECT 1 FROM users u
		JOIN user_roles ur ON ur.tenant_id = u.tenant_id AND ur.user_id = u.id::text
		WHERE u.tenant_id = $1 AND u.id = $2 AND u.status = 'active' AND u.active AND ur.role = $3`
	if lock {
		q += ` FOR SHARE`
	}
	var one int
	err := tx.QueryRow(ctx, q, tenantID, userID, string(authz.RoleAdmin)).Scan(&one)
	if errors.Is(err, pgx.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, fmt.Errorf("invites: check inviter: %w", err)
	}
	return true, nil
}

// lockRoster takes the tenant's admin-roster lock, first in a transaction
// that writes on an admin's authority.
func lockRoster(ctx context.Context, tx pgx.Tx, tenantID uuid.UUID) error {
	if _, err := users.LockAdmins(ctx, dbx.New(tx), tenantID); err != nil {
		return fmt.Errorf("invites: %w", err)
	}
	return nil
}

// requireAdminActor checks the caller. Run it under lockRoster, so a demotion
// either commits first and is seen, or waits and then ends the invite this
// transaction writes.
func requireAdminActor(ctx context.Context, tx pgx.Tx, tenantID uuid.UUID, actor Actor) error {
	if !actor.SignedIn || actor.UserID == uuid.Nil {
		return ErrNotAdmin
	}
	ok, err := activeAdmin(ctx, tx, tenantID, actor.UserID, false)
	if err != nil || ok {
		return err
	}
	var member bool
	if err := tx.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM users WHERE tenant_id = $1 AND id = $2)`,
		tenantID, actor.UserID).Scan(&member); err != nil {
		return fmt.Errorf("invites: look up caller: %w", err)
	}
	if !member {
		return ErrNotMember
	}
	return ErrNotAdmin
}

func audit(ctx context.Context, tx pgx.Tx, tenantID uuid.UUID, actor Actor, action string, before, after any) error {
	blob := func(v any) ([]byte, error) {
		if v == nil {
			return []byte("{}"), nil
		}
		return json.Marshal(v)
	}
	b, err := blob(before)
	if err != nil {
		return fmt.Errorf("invites: audit before: %w", err)
	}
	a, err := blob(after)
	if err != nil {
		return fmt.Errorf("invites: audit after: %w", err)
	}
	var principal *string
	if actor.Principal != "" {
		principal = &actor.Principal
	}
	if err := dbx.New(tx).InsertMeAuditLog(ctx, dbx.InsertMeAuditLogParams{
		TenantID:       pgtype.UUID{Bytes: tenantID, Valid: true},
		UserID:         pgtype.UUID{Bytes: actor.UserID, Valid: true},
		Action:         action,
		Before:         b,
		After:          a,
		ActorPrincipal: principal,
	}); err != nil {
		return fmt.Errorf("invites: audit %s: %w", action, err)
	}
	return nil
}

// auditState is what an audit row records about an invite. It has no field
// that can hold the secret or its hash.
type auditState struct {
	InviteID  uuid.UUID `json:"invite_id"`
	Email     string    `json:"email"`
	Role      string    `json:"role"`
	ExpiresAt time.Time `json:"expires_at"`
	// Sender and EndedAt are what a reissue replaces, in its before row.
	Sender  *uuid.UUID `json:"sender,omitempty"`
	EndedAt *time.Time `json:"ended_at,omitempty"`
}

func stateOf(i Invite) auditState {
	return auditState{InviteID: i.ID, Email: i.Email, Role: i.Role, ExpiresAt: i.ExpiresAt}
}

const inviteColumns = `id, email, display_name, role, expires_at, created_at, expires_at <= now(),
	COALESCE((SELECT u.email FROM users u
		WHERE u.tenant_id = local_invites.tenant_id AND u.id = local_invites.created_by), ''),
	CASE WHEN EXISTS (SELECT 1 FROM users u
			WHERE u.tenant_id = local_invites.tenant_id AND lower(u.email) = lower(local_invites.email))
		THEN '` + UnusableAccountExists + `'
		WHEN ended_at IS NOT NULL THEN '` + UnusableSenderNotAdmin + `'
		ELSE '' END`

func scanInvite(row pgx.Row) (Invite, error) {
	var i Invite
	err := row.Scan(&i.ID, &i.Email, &i.DisplayName, &i.Role, &i.ExpiresAt, &i.CreatedAt, &i.Expired, &i.InvitedBy, &i.Unusable)
	return i, err
}

// Create stores a new invite and returns it with its link token, which
// cannot be read again.
func (s *Store) Create(ctx context.Context, tenantID uuid.UUID, actor Actor, in NewInput) (Invite, string, error) {
	in, err := in.Validate()
	if err != nil {
		return Invite{}, "", err
	}
	secret, err := newSecret()
	if err != nil {
		return Invite{}, "", err
	}
	var out Invite
	err = s.inTenant(ctx, tenantID, func(ctx context.Context, tx pgx.Tx) error {
		if err := lockRoster(ctx, tx, tenantID); err != nil {
			return err
		}
		if err := requireEnabled(ctx, tx, tenantID); err != nil {
			return err
		}
		if err := requireAdminActor(ctx, tx, tenantID, actor); err != nil {
			return err
		}
		taken, err := emailTaken(ctx, tx, tenantID, in.Email)
		if err != nil {
			return err
		}
		if taken {
			return ErrAccountExists
		}
		out, err = scanInvite(tx.QueryRow(ctx,
			`INSERT INTO local_invites (tenant_id, email, display_name, role, token_hash, expires_at, created_by)
			 VALUES ($1, $2, $3, $4, $5, now() + make_interval(secs => $6), $7)
			 RETURNING `+inviteColumns,
			tenantID, in.Email, in.DisplayName, in.Role, s.hasher.Hash(secret), TTL.Seconds(), actor.UserID))
		var pgErr *pgconn.PgError
		if errors.As(err, &pgErr) && pgErr.ConstraintName == "local_invites_one_open_per_email" {
			return ErrPending
		}
		if err != nil {
			return fmt.Errorf("invites: create: %w", err)
		}
		return audit(ctx, tx, tenantID, actor, ActionCreate, nil, stateOf(out))
	})
	if err != nil {
		return Invite{}, "", err
	}
	return out, tenantID.String() + "." + secret, nil
}

// List returns the tenant's open invites, expired ones included.
func (s *Store) List(ctx context.Context, tenantID uuid.UUID) ([]Invite, error) {
	out := []Invite{}
	err := s.inTenant(ctx, tenantID, func(ctx context.Context, tx pgx.Tx) error {
		rows, err := tx.Query(ctx,
			`SELECT `+inviteColumns+` FROM local_invites
			  WHERE tenant_id = $1 AND accepted_at IS NULL AND cancelled_at IS NULL
			  ORDER BY created_at DESC, id`, tenantID)
		if err != nil {
			return fmt.Errorf("invites: list: %w", err)
		}
		defer rows.Close()
		for rows.Next() {
			i, err := scanInvite(rows)
			if err != nil {
				return fmt.Errorf("invites: list: %w", err)
			}
			out = append(out, i)
		}
		return rows.Err()
	})
	return out, err
}

// Reissue gives an open invite a new secret and expiry. The old link stops
// working. An expired invite may be reissued; a used or cancelled one may not.
// The new link is in actor's hands, so actor becomes its issuer.
func (s *Store) Reissue(ctx context.Context, tenantID uuid.UUID, actor Actor, id uuid.UUID) (Invite, string, error) {
	secret, err := newSecret()
	if err != nil {
		return Invite{}, "", err
	}
	var out Invite
	err = s.inTenant(ctx, tenantID, func(ctx context.Context, tx pgx.Tx) error {
		if err := lockRoster(ctx, tx, tenantID); err != nil {
			return err
		}
		if err := requireEnabled(ctx, tx, tenantID); err != nil {
			return err
		}
		if err := requireAdminActor(ctx, tx, tenantID, actor); err != nil {
			return err
		}
		// What the reissue replaces, the sender and the date it ended
		// included: both are cleared from the row.
		var (
			was     auditState
			sender  uuid.UUID
			endedAt *time.Time
		)
		err := tx.QueryRow(ctx,
			`SELECT id, email, role, expires_at, created_by, ended_at FROM local_invites
			  WHERE tenant_id = $1 AND id = $2 AND accepted_at IS NULL AND cancelled_at IS NULL
			    FOR UPDATE`,
			tenantID, id).Scan(&was.InviteID, &was.Email, &was.Role, &was.ExpiresAt, &sender, &endedAt)
		if errors.Is(err, pgx.ErrNoRows) {
			return ErrNotFound
		}
		if err != nil {
			return fmt.Errorf("invites: reissue: %w", err)
		}
		was.Sender, was.EndedAt = &sender, endedAt
		out, err = scanInvite(tx.QueryRow(ctx,
			`UPDATE local_invites
			    SET token_hash = $3, expires_at = now() + make_interval(secs => $4), created_by = $5,
			        ended_at = NULL
			  WHERE tenant_id = $1 AND id = $2 AND accepted_at IS NULL AND cancelled_at IS NULL
			 RETURNING `+inviteColumns,
			tenantID, id, s.hasher.Hash(secret), TTL.Seconds(), actor.UserID))
		if errors.Is(err, pgx.ErrNoRows) {
			return ErrNotFound
		}
		if err != nil {
			return fmt.Errorf("invites: reissue: %w", err)
		}
		taken, err := emailTaken(ctx, tx, tenantID, out.Email)
		if err != nil {
			return err
		}
		if taken {
			return ErrAccountExists
		}
		return audit(ctx, tx, tenantID, actor, ActionReissue, was, stateOf(out))
	})
	if err != nil {
		return Invite{}, "", err
	}
	return out, tenantID.String() + "." + secret, nil
}

// Cancel closes an open invite. It works with invites switched off too.
func (s *Store) Cancel(ctx context.Context, tenantID uuid.UUID, actor Actor, id uuid.UUID) error {
	return s.inTenant(ctx, tenantID, func(ctx context.Context, tx pgx.Tx) error {
		out, err := scanInvite(tx.QueryRow(ctx,
			`UPDATE local_invites SET cancelled_at = now()
			  WHERE tenant_id = $1 AND id = $2 AND accepted_at IS NULL AND cancelled_at IS NULL
			 RETURNING `+inviteColumns, tenantID, id))
		if errors.Is(err, pgx.ErrNoRows) {
			return ErrNotFound
		}
		if err != nil {
			return fmt.Errorf("invites: cancel: %w", err)
		}
		return audit(ctx, tx, tenantID, actor, ActionCancel, stateOf(out), nil)
	})
}

// Enabled reports whether the tenant allows local invites.
func (s *Store) Enabled(ctx context.Context, tenantID uuid.UUID) (bool, error) {
	var on bool
	err := s.inTenant(ctx, tenantID, func(ctx context.Context, tx pgx.Tx) error {
		var err error
		on, err = enabled(ctx, tx, tenantID)
		return err
	})
	return on, err
}

// SetEnabled turns local invites on or off. Off also stops links already sent.
func (s *Store) SetEnabled(ctx context.Context, tenantID uuid.UUID, actor Actor, on bool) error {
	return s.inTenant(ctx, tenantID, func(ctx context.Context, tx pgx.Tx) error {
		var was bool
		err := tx.QueryRow(ctx,
			`SELECT local_invites_enabled FROM tenants WHERE id = $1 FOR UPDATE`, tenantID).Scan(&was)
		if errors.Is(err, pgx.ErrNoRows) {
			return ErrNotFound
		}
		if err != nil {
			return fmt.Errorf("invites: read setting: %w", err)
		}
		if was == on {
			return nil
		}
		if _, err := tx.Exec(ctx,
			`UPDATE tenants SET local_invites_enabled = $2 WHERE id = $1`, tenantID, on); err != nil {
			return fmt.Errorf("invites: write setting: %w", err)
		}
		return audit(ctx, tx, tenantID, actor, ActionSetting,
			map[string]bool{"local_invites_enabled": was},
			map[string]bool{"local_invites_enabled": on})
	})
}

// Accepted is the user an accepted invite created.
type Accepted struct {
	UserID   uuid.UUID
	TenantID uuid.UUID
}

const usableInvite = `tenant_id = $1 AND token_hash = $2 AND accepted_at IS NULL
	AND cancelled_at IS NULL AND ended_at IS NULL AND expires_at > now()`

// grantable refuses a link whose issuer may no longer grant its role, and one
// whose email has since gained an account, which is left alone.
func grantable(ctx context.Context, tx pgx.Tx, tenantID, issuer uuid.UUID, email string, lock bool) error {
	ok, err := activeAdmin(ctx, tx, tenantID, issuer, lock)
	if err != nil {
		return err
	}
	if !ok {
		return ErrInvalidLink
	}
	taken, err := emailTaken(ctx, tx, tenantID, email)
	if err != nil {
		return err
	}
	if taken {
		return ErrInvalidLink
	}
	return nil
}

// Accept uses a link once: it creates the local user with the invite's role
// and the chosen password. A password that fails the policy returns
// password.ErrPolicy and leaves the link usable; every unusable link returns
// ErrInvalidLink. The link is looked up before the argon2id work, so a
// guessed token costs no hash.
func (s *Store) Accept(ctx context.Context, token, plaintext string) (Accepted, error) {
	tenantID, secret, err := ParseToken(token)
	if err != nil {
		return Accepted{}, err
	}
	if err := password.CheckPolicy(plaintext, ""); err != nil {
		return Accepted{}, err
	}
	tokenHash := s.hasher.Hash(secret)

	var email string
	err = s.inTenant(ctx, tenantID, func(ctx context.Context, tx pgx.Tx) error {
		on, err := enabled(ctx, tx, tenantID)
		if err != nil {
			return err
		}
		if !on {
			return ErrInvalidLink
		}
		var createdBy uuid.UUID
		err = tx.QueryRow(ctx, `SELECT email, created_by FROM local_invites WHERE `+usableInvite,
			tenantID, tokenHash).Scan(&email, &createdBy)
		if errors.Is(err, pgx.ErrNoRows) {
			return ErrInvalidLink
		}
		if err != nil {
			return fmt.Errorf("invites: look up link: %w", err)
		}
		// Every dead link is refused here, before the argon2id work, so
		// none takes visibly longer than another.
		return grantable(ctx, tx, tenantID, createdBy, email, false)
	})
	if err != nil {
		return Accepted{}, err
	}
	if err := password.CheckPolicy(plaintext, email); err != nil {
		return Accepted{}, err
	}
	passwordHash, err := password.Hash(plaintext)
	if err != nil {
		return Accepted{}, err
	}

	out := Accepted{UserID: uuid.New(), TenantID: tenantID}
	err = s.inTenant(ctx, tenantID, func(ctx context.Context, tx pgx.Tx) error {
		// Locks first, in the order every admin removal uses: the roster, so
		// accept cannot deadlock with the sender's removal, then the address,
		// so an account being created for it is waited for.
		if err := lockRoster(ctx, tx, tenantID); err != nil {
			if errors.Is(err, users.ErrTenantNotLockable) {
				return ErrInvalidLink
			}
			return err
		}
		on, err := enabled(ctx, tx, tenantID)
		if err != nil {
			return err
		}
		if !on {
			return ErrInvalidLink
		}
		if _, err := tx.Exec(ctx, `SELECT lock_user_email($1, $2)`, tenantID, email); err != nil {
			return fmt.Errorf("invites: lock address: %w", err)
		}
		// The claim: of two concurrent accepts, the second matches no row.
		var (
			inviteID, createdBy uuid.UUID
			role, name          string
			expiresAt           time.Time
		)
		err = tx.QueryRow(ctx,
			`UPDATE local_invites SET accepted_at = now(), accepted_user_id = $3
			  WHERE `+usableInvite+`
			 RETURNING id, email, display_name, role, created_by, expires_at`,
			tenantID, tokenHash, out.UserID).Scan(&inviteID, &email, &name, &role, &createdBy, &expiresAt)
		if errors.Is(err, pgx.ErrNoRows) {
			return ErrInvalidLink
		}
		if err != nil {
			return fmt.Errorf("invites: claim: %w", err)
		}
		if err := grantable(ctx, tx, tenantID, createdBy, email, true); err != nil {
			return err
		}
		q := dbx.New(tx)
		uid := pgtype.UUID{Bytes: out.UserID, Valid: true}
		tid := pgtype.UUID{Bytes: tenantID, Valid: true}
		if _, err := q.CreateUser(ctx, dbx.CreateUserParams{
			ID: uid, TenantID: tid, Email: email, DisplayName: name, Status: "active",
		}); err != nil {
			// SSO or SCIM committed the same email since the check above.
			var pgErr *pgconn.PgError
			if errors.As(err, &pgErr) && pgErr.Code == pgUniqueViolation {
				return ErrInvalidLink
			}
			return fmt.Errorf("invites: create user: %w", err)
		}
		if err := q.UpsertLocalCredential(ctx, dbx.UpsertLocalCredentialParams{
			UserID: uid, TenantID: tid, PasswordHash: passwordHash,
			Algo: password.Algorithm, Params: []byte("{}"),
		}); err != nil {
			return fmt.Errorf("invites: store credential: %w", err)
		}
		if _, err := tx.Exec(ctx,
			`INSERT INTO user_roles (tenant_id, user_id, role, granted_by) VALUES ($1, $2, $3, $4)`,
			tenantID, out.UserID.String(), role, "user:"+createdBy.String()); err != nil {
			return fmt.Errorf("invites: grant role: %w", err)
		}
		return audit(ctx, tx, tenantID,
			Actor{UserID: out.UserID, Principal: "user:" + out.UserID.String()},
			ActionAccept, nil,
			auditState{InviteID: inviteID, Email: email, Role: role, ExpiresAt: expiresAt})
	})
	if err != nil {
		return Accepted{}, err
	}
	return out, nil
}
