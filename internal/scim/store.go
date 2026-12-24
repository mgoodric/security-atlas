package scim

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"math"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/mgoodric/security-atlas/internal/auth/superadmin"
	"github.com/mgoodric/security-atlas/internal/auth/users"
	"github.com/mgoodric/security-atlas/internal/db/dbx"
	"github.com/mgoodric/security-atlas/internal/tenancy"
)

// pgUniqueViolation is the Postgres SQLSTATE for unique_violation (23505).
const pgUniqueViolation = "23505"

// SCIM audit actions (mirror the scim_audit_log CHECK constraint).
const (
	ActionProvision   = "user.provision"
	ActionReplace     = "user.replace"
	ActionPatch       = "user.patch"
	ActionDeprovision = "user.deprovision"
	ActionReprovision = "user.reprovision"
	ActionDelete      = "user.delete"
	// ActionLastAdminDeprovisioned records that a deprovision left the
	// tenant with no active admin (#2273). It is written in addition to the
	// deprovision's own row.
	ActionLastAdminDeprovisioned = "tenant_last_admin_deprovisioned"
	// ActionDeprovisionRefused records a deactivation refused because it
	// would have left no usable super_admin.
	ActionDeprovisionRefused = "user.deprovision_refused"
	// ActionAddressChangeRefused records a request refused because it would
	// have changed an address the account keeps.
	ActionAddressChangeRefused = "user.address_change_refused"
)

// ErrUserNotFound is returned when no user matches under the tenant.
var ErrUserNotFound = errors.New("scim: user not found")

// ErrConflict is returned when a Create collides with an existing user
// (duplicate externalId or email in the tenant), or a Replace renames to an
// address another account has. RFC 7644 §3.3 maps this to
// 409 with scimType=uniqueness.
var ErrConflict = errors.New("scim: user already exists")

// ErrLastSuperAdmin is returned when a deactivation would leave the install
// with no account that can act as super_admin.
var ErrLastSuperAdmin = errors.New("scim: cannot deactivate the last active super_admin; grant super_admin to another active user first")

// ErrAddressKept is returned when a change would give a different address to
// an account that keeps its address against SCIM: one SCIM did not create, or
// one holding the admin or super_admin role. A request that deactivates the
// account is not refused for this; the address stays.
var ErrAddressKept = errors.New("scim: cannot change the address of this account")

// ErrInvalidPatch is a PatchOp value of the wrong type: the caller's error.
var ErrInvalidPatch = errors.New("scim: invalid PatchOp")

// DomainUser is the platform-side projection of a provisioned user. The
// handler renders this into the SCIM wire User.
type DomainUser struct {
	ID          uuid.UUID
	TenantID    uuid.UUID
	Email       string
	DisplayName string
	ExternalID  string
	Active      bool
	CreatedAt   time.Time
	UpdatedAt   time.Time
}

// Store is the DB-backed SCIM provisioning store. Every method runs under
// app.current_tenant RLS (invariant #6 / P0-508-4) — the tenant comes from the
// authenticated SCIM credential, never from the request body.
type Store struct {
	pool  *pgxpool.Pool
	creds CredentialRevoker
	// authPool is the BYPASSRLS pool; super_admin grants sit on accounts in
	// any tenant.
	authPool *pgxpool.Pool
	// notify replaces the super-admin notifier when set; nil calls the SQL
	// function. Only tests set it, to inject a notify failure (#2504).
	notify func(context.Context, dbx.DBTX, dbx.NotifySuperAdminsLastAdminDeprovisionedParams) (int32, error)
}

// CredentialRevoker drops a user's API keys from the in-memory credstore.
// Deprovisioning revokes the keys durably in its transaction and calls this
// after commit (#1915). *credstore.Store satisfies it.
type CredentialRevoker interface {
	RevokeUserInMemory(tenantID, userID string) int
}

// NewStore constructs a Store bound to the RLS app pool.
func NewStore(pool *pgxpool.Pool) *Store { return &Store{pool: pool} }

// WithCredentialRevoker wires the after-commit in-memory key revocation.
func (s *Store) WithCredentialRevoker(c CredentialRevoker) *Store {
	s.creds = c
	return s
}

// WithAuthPool wires the BYPASSRLS pool that counts super_admins across
// tenants.
func (s *Store) WithAuthPool(p *pgxpool.Pool) *Store {
	s.authPool = p
	return s
}

// ProvisionInput is the attribute allow-list for a SCIM Create. NOTE there is
// no Roles field by design (P0-508-3): SCIM provisions identity + active only.
type ProvisionInput struct {
	UserName    string // maps to email
	DisplayName string
	ExternalID  string
	Active      bool
}

// Provision creates a SCIM-managed user (AC-1 Create). It reconciles against
// an existing row: if a user with the same externalId OR email already exists
// in the tenant, it returns ErrConflict (RFC 7644 §3.3 — the IdP should GET/
// PATCH instead). Writes a user.provision audit row (AC-5).
func (s *Store) Provision(ctx context.Context, actorCredentialID uuid.UUID, tenantID string, in ProvisionInput) (DomainUser, error) {
	tIDU, err := uuidToPg(tenantID)
	if err != nil {
		return DomainUser{}, err
	}
	var out DomainUser
	err = s.inTx(ctx, func(ctx context.Context, q *dbx.Queries) error {
		// Reconcile: a matching externalId or email is a conflict.
		if in.ExternalID != "" {
			if _, gErr := q.GetSCIMUserByExternalID(ctx, dbx.GetSCIMUserByExternalIDParams{
				TenantID: tIDU, ScimExternalID: strPtr(in.ExternalID),
			}); gErr == nil {
				return ErrConflict
			} else if !errors.Is(gErr, pgx.ErrNoRows) {
				return gErr
			}
		}
		if _, gErr := q.GetSCIMUserByEmail(ctx, dbx.GetSCIMUserByEmailParams{
			TenantID: tIDU, Email: in.UserName,
		}); gErr == nil {
			return ErrConflict
		} else if !errors.Is(gErr, pgx.ErrNoRows) {
			return gErr
		}

		row, cErr := q.CreateSCIMUser(ctx, dbx.CreateSCIMUserParams{
			ID:             pgtype.UUID{Bytes: uuid.New(), Valid: true},
			TenantID:       tIDU,
			Email:          in.UserName,
			DisplayName:    in.DisplayName,
			ScimExternalID: strPtrOrNil(in.ExternalID),
		})
		if cErr != nil {
			if isUniqueViolation(cErr) {
				return ErrConflict
			}
			return fmt.Errorf("scim: create user: %w", cErr)
		}
		// A Create with active=false provisions then immediately deprovisions.
		if !in.Active {
			row, cErr = q.SetSCIMUserActive(ctx, dbx.SetSCIMUserActiveParams{
				TenantID: tIDU, ID: row.ID, Active: false,
			})
			if cErr != nil {
				return fmt.Errorf("scim: create-inactive: %w", cErr)
			}
		}
		out = domainUserFromRow(row)
		return s.writeAudit(ctx, q, tIDU, actorCredentialID, out.ID, ActionProvision, map[string]any{
			"external_id": in.ExternalID,
			"active":      out.Active,
		})
	})
	if err != nil {
		return DomainUser{}, err
	}
	return out, nil
}

// GetByID returns a SCIM-managed user under the tenant (AC-1 Get).
func (s *Store) GetByID(ctx context.Context, tenantID string, id uuid.UUID) (DomainUser, error) {
	tIDU, err := uuidToPg(tenantID)
	if err != nil {
		return DomainUser{}, err
	}
	var out DomainUser
	err = s.inTxReadOnly(ctx, func(ctx context.Context, q *dbx.Queries) error {
		row, gErr := q.GetUserByID(ctx, dbx.GetUserByIDParams{
			TenantID: tIDU, ID: pgtype.UUID{Bytes: id, Valid: true},
		})
		if gErr != nil {
			if errors.Is(gErr, pgx.ErrNoRows) {
				return ErrUserNotFound
			}
			return gErr
		}
		out = domainUserFromRow(row)
		return nil
	})
	if err != nil {
		return DomainUser{}, err
	}
	return out, nil
}

// List returns a page of tenant users (AC-1 List, no filter). RLS confines to
// the credential's tenant (P0-508-4). Returns the page + total count.
func (s *Store) List(ctx context.Context, tenantID string, limit, offset int) ([]DomainUser, int, error) {
	tIDU, err := uuidToPg(tenantID)
	if err != nil {
		return nil, 0, err
	}
	var users []DomainUser
	var total int
	err = s.inTxReadOnly(ctx, func(ctx context.Context, q *dbx.Queries) error {
		rows, lErr := q.ListSCIMUsers(ctx, dbx.ListSCIMUsersParams{
			TenantID: tIDU, Limit: clampInt32(limit), Offset: clampInt32(offset),
		})
		if lErr != nil {
			return lErr
		}
		for _, r := range rows {
			users = append(users, domainUserFromRow(r))
		}
		cnt, cErr := q.CountSCIMUsers(ctx, tIDU)
		if cErr != nil {
			return cErr
		}
		total = int(cnt)
		return nil
	})
	if err != nil {
		return nil, 0, err
	}
	return users, total, nil
}

// FindByUserName returns the users matching `filter=userName eq "x"` (AC-1).
// userName maps to email. Empty result is not an error (SCIM returns an empty
// ListResponse).
func (s *Store) FindByUserName(ctx context.Context, tenantID, userName string) ([]DomainUser, error) {
	tIDU, err := uuidToPg(tenantID)
	if err != nil {
		return nil, err
	}
	var users []DomainUser
	err = s.inTxReadOnly(ctx, func(ctx context.Context, q *dbx.Queries) error {
		rows, lErr := q.ListSCIMUsersByUserName(ctx, dbx.ListSCIMUsersByUserNameParams{
			TenantID: tIDU, Email: userName,
		})
		if lErr != nil {
			return lErr
		}
		for _, r := range rows {
			users = append(users, domainUserFromRow(r))
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	return users, nil
}

// ReplaceInput is the SCIM Replace (PUT) attribute allow-list. No roles.
type ReplaceInput struct {
	UserName    string // email; empty only on a deactivation, which keeps it
	DisplayName string
	// NameOmitted says the request gave no name and DisplayName is a fallback.
	// The stored name stays when the stored address does.
	NameOmitted bool
	Active      bool
	// KeepActive leaves the account's state as it is and ignores Active: the
	// request did not name it.
	KeepActive bool
}

// Replace overwrites the mutable SCIM attributes (AC-1 Replace). When the
// Replace flips active false, sessions are revoked in the same transaction
// (AC-4). Writes a user.replace (or user.deprovision on a false flip) audit
// row.
func (s *Store) Replace(ctx context.Context, actorCredentialID uuid.UUID, tenantID string, id uuid.UUID, in ReplaceInput) (DomainUser, error) {
	tIDU, err := uuidToPg(tenantID)
	if err != nil {
		return DomainUser{}, err
	}
	counter, release, err := s.grantCounter(ctx)
	if err != nil {
		return DomainUser{}, err
	}
	defer release()
	var out DomainUser
	deprovisioned := false
	err = s.inTxWith(ctx, func(ctx context.Context, tx pgx.Tx, q *dbx.Queries) error {
		deactivates := !in.KeepActive && !in.Active
		// The roster lock and the super_admin lock are taken for every PUT: it
		// names an address, and the roles that keep one are read under them.
		prev, watch, rErr := s.lockAndRead(ctx, tx, q, tIDU, id, true, deactivates)
		if rErr != nil {
			return rErr
		}
		// Before guardGrant, which can end a grant this request is judged by.
		kept, rErr := keepsAddress(ctx, tx, counter, prev)
		if rErr != nil {
			return rErr
		}
		email, addressKept := in.UserName, false
		switch {
		case kept:
			if !sameAddress(prev, in.UserName) {
				if !deactivates {
					return ErrAddressKept
				}
				addressKept = true
			}
			// The stored spelling stays, whatever case the request used.
			email = prev.Email
		case in.UserName == "":
			if !deactivates {
				return errors.New("scim: replace without an address")
			}
			email, addressKept = prev.Email, true
		}
		wasUsable := users.SignInAllowed(prev.Status, prev.Active)
		// An admin's removal holds status, so SCIM cannot make the account usable.
		usable, active := in.Active && !prev.MembershipRemovedAt.Valid, in.Active
		if in.KeepActive {
			usable, active = wasUsable, prev.Active
		}
		// An account that could sign in and no longer can is deactivated,
		// whatever `active` says.
		losesAccess := wasUsable && !usable
		if losesAccess {
			watch.active = true
		}
		grant, gErr := guardGrant(ctx, tx, counter, actorCredentialID, uuid.UUID(tIDU.Bytes), id,
			wasUsable, usable)
		if gErr != nil {
			return gErr
		}
		// The address lock before the row lock, the order an SSO sign-in's
		// upsert takes them in; the users triggers would take them the other
		// way round and the two could deadlock (#3262).
		if _, lErr := tx.Exec(ctx, `SELECT lock_user_email($1, $2)`, tIDU, email); lErr != nil {
			return fmt.Errorf("scim: lock address: %w", lErr)
		}
		// A taken address must not fail a deactivation. Read under the address
		// lock, so nothing takes it afterwards.
		if deactivates && email != prev.Email {
			taken, tErr := addressTaken(ctx, tx, tIDU, id, email)
			if tErr != nil {
				return tErr
			}
			if taken {
				email, addressKept = prev.Email, true
				if _, lErr := tx.Exec(ctx, `SELECT lock_user_email($1, $2)`, tIDU, email); lErr != nil {
					return fmt.Errorf("scim: lock address: %w", lErr)
				}
			}
		}
		displayName := in.DisplayName
		if addressKept && in.NameOmitted {
			displayName = prev.DisplayName
		}
		row, rErr := q.ReplaceSCIMUser(ctx, dbx.ReplaceSCIMUserParams{
			TenantID:    tIDU,
			ID:          pgtype.UUID{Bytes: id, Valid: true},
			DisplayName: displayName,
			Email:       email,
			Active:      active,
			KeepState:   in.KeepActive,
		})
		if rErr != nil {
			// Another user holds the new address, in any letter case (#3312).
			if isUniqueViolation(rErr) {
				return ErrConflict
			}
			return fmt.Errorf("scim: replace user: %w", rErr)
		}
		out = domainUserFromRow(row)
		action := ActionReplace
		if (prev.Active && !active) || losesAccess {
			if rErr := s.revokeAccess(ctx, q, tIDU, id); rErr != nil {
				return rErr
			}
			deprovisioned = true
			action = ActionDeprovision
		} else if !prev.Active && active {
			action = ActionReprovision
		}
		detail := map[string]any{"active": active}
		noteRemoval(detail, row)
		noteLostSignIn(detail, row, losesAccess)
		if addressKept {
			detail["address_kept"] = true
		}
		if grant != "" {
			detail["super_admin_grant"] = grant
		}
		if aErr := s.writeAudit(ctx, q, tIDU, actorCredentialID, id, action, detail); aErr != nil {
			return aErr
		}
		return s.alertIfLastAdmin(ctx, tx, watch, tIDU, actorCredentialID, id)
	})
	if err != nil {
		s.reportIfRefused(ctx, err, actorCredentialID, tIDU, id)
		return DomainUser{}, err
	}
	if deprovisioned {
		s.forgetCredentials(tenantID, id)
	}
	return out, nil
}

// Patch applies a SCIM PatchOp (AC-1 Patch). It honors ONLY the attribute
// allow-list: `active` (the deprovision flip) and `displayName`. A path
// referencing `roles` (or any unknown attribute) is IGNORED — never an error,
// never a role mutation (P0-508-3). A no-path replace value object is read for
// `active` / `displayName` only.
func (s *Store) Patch(ctx context.Context, actorCredentialID uuid.UUID, tenantID string, id uuid.UUID, ops []PatchOperation) (DomainUser, error) {
	tIDU, err := uuidToPg(tenantID)
	if err != nil {
		return DomainUser{}, err
	}
	intent, perr := planPatch(ops)
	if perr != nil {
		return DomainUser{}, perr
	}
	namesAddress := len(intent.userNames) > 0
	var counter superadmin.Querier
	if intent.setActive || namesAddress {
		c, release, err := s.grantCounter(ctx)
		if err != nil {
			return DomainUser{}, err
		}
		defer release()
		counter = c
	}
	var out DomainUser
	deprovisioned := false
	err = s.inTxWith(ctx, func(ctx context.Context, tx pgx.Tx, q *dbx.Queries) error {
		prev, watch, gErr := s.lockAndRead(ctx, tx, q, tIDU, id,
			intent.setActive || namesAddress, intent.setActive && !intent.active)
		if gErr != nil {
			return gErr
		}
		addressKept := false
		if namesAddress {
			kept, kErr := keepsAddress(ctx, tx, counter, prev)
			if kErr != nil {
				return kErr
			}
			if kept && !sameAddress(prev, intent.userNames...) {
				if !intent.setActive || intent.active {
					return ErrAddressKept
				}
				addressKept = true
			}
		}
		var grant string
		// As in Replace: a removed membership stays unusable, and an account
		// that loses the ability to sign in here is deactivated.
		losesAccess := false
		if intent.setActive {
			wasUsable := users.SignInAllowed(prev.Status, prev.Active)
			usable := intent.active && !prev.MembershipRemovedAt.Valid
			if losesAccess = wasUsable && !usable; losesAccess {
				watch.active = true
			}
			grant, gErr = guardGrant(ctx, tx, counter, actorCredentialID, uuid.UUID(tIDU.Bytes), id,
				wasUsable, usable)
			if gErr != nil {
				return gErr
			}
		}
		row := prev
		if intent.setDisplayName {
			row, gErr = q.PatchSCIMUserDisplayName(ctx, dbx.PatchSCIMUserDisplayNameParams{
				TenantID: tIDU, ID: pgtype.UUID{Bytes: id, Valid: true}, DisplayName: intent.displayName,
			})
			if gErr != nil {
				return fmt.Errorf("scim: patch display_name: %w", gErr)
			}
		}
		action := ActionPatch
		if intent.setActive {
			row, gErr = q.SetSCIMUserActive(ctx, dbx.SetSCIMUserActiveParams{
				TenantID: tIDU, ID: pgtype.UUID{Bytes: id, Valid: true}, Active: intent.active,
			})
			if gErr != nil {
				return fmt.Errorf("scim: patch active: %w", gErr)
			}
			if (prev.Active && !intent.active) || losesAccess {
				if rErr := s.revokeAccess(ctx, q, tIDU, id); rErr != nil {
					return rErr
				}
				deprovisioned = true
				action = ActionDeprovision
			} else if !prev.Active && intent.active {
				action = ActionReprovision
			}
		}
		out = domainUserFromRow(row)
		detail := map[string]any{
			"set_active":       intent.setActive,
			"active":           intent.active,
			"set_display_name": intent.setDisplayName,
		}
		noteRemoval(detail, row)
		noteLostSignIn(detail, row, losesAccess)
		if addressKept {
			detail["address_kept"] = true
		}
		if grant != "" {
			detail["super_admin_grant"] = grant
		}
		if aErr := s.writeAudit(ctx, q, tIDU, actorCredentialID, id, action, detail); aErr != nil {
			return aErr
		}
		return s.alertIfLastAdmin(ctx, tx, watch, tIDU, actorCredentialID, id)
	})
	if err != nil {
		s.reportIfRefused(ctx, err, actorCredentialID, tIDU, id)
		return DomainUser{}, err
	}
	if deprovisioned {
		s.forgetCredentials(tenantID, id)
	}
	return out, nil
}

// Delete soft-disables the user (AC-4 / P0-508-1): DELETE never hard-deletes.
// It is equivalent to a deprovision — active=false + sessions revoked + the
// row retained so the actor's historical records survive (invariant #2).
// Writes a user.delete audit row.
func (s *Store) Delete(ctx context.Context, actorCredentialID uuid.UUID, tenantID string, id uuid.UUID) error {
	tIDU, err := uuidToPg(tenantID)
	if err != nil {
		return err
	}
	counter, release, err := s.grantCounter(ctx)
	if err != nil {
		return err
	}
	defer release()
	err = s.inTxWith(ctx, func(ctx context.Context, tx pgx.Tx, q *dbx.Queries) error {
		prev, watch, rErr := s.lockAndRead(ctx, tx, q, tIDU, id, true, true)
		if rErr != nil {
			return rErr
		}
		if _, gErr := guardGrant(ctx, tx, counter, actorCredentialID, uuid.UUID(tIDU.Bytes), id,
			users.SignInAllowed(prev.Status, prev.Active), false); gErr != nil {
			return gErr
		}
		row, sErr := q.SetSCIMUserActive(ctx, dbx.SetSCIMUserActiveParams{
			TenantID: tIDU, ID: pgtype.UUID{Bytes: id, Valid: true}, Active: false,
		})
		if sErr != nil {
			return fmt.Errorf("scim: delete (disable): %w", sErr)
		}
		if rErr := s.revokeAccess(ctx, q, tIDU, id); rErr != nil {
			return rErr
		}
		detail := map[string]any{"soft_disabled": true}
		noteRemoval(detail, row)
		if aErr := s.writeAudit(ctx, q, tIDU, actorCredentialID, id, ActionDelete, detail); aErr != nil {
			return aErr
		}
		return s.alertIfLastAdmin(ctx, tx, watch, tIDU, actorCredentialID, id)
	})
	if err != nil {
		s.reportIfRefused(ctx, err, actorCredentialID, tIDU, id)
		return err
	}
	s.forgetCredentials(tenantID, id)
	return nil
}

// --- internals ---

// patchIntent is the resolved effect of a PatchOp after applying the
// attribute allow-list. Anything outside {active, displayName} is dropped.
type patchIntent struct {
	setActive      bool
	active         bool
	setDisplayName bool
	displayName    string
	// userNames are the addresses the request names. They are never written;
	// an account that keeps its address refuses a different one.
	userNames []string
}

// keepsAddress reports whether SCIM may not change the account's address: SCIM
// did not create it, or it holds admin in this tenant or a super_admin grant,
// however it got either. The caller holds the roster and super_admin locks.
// counter sees super_admin identities in every tenant; without one, only those
// the tenant can see count.
func keepsAddress(ctx context.Context, tx pgx.Tx, counter superadmin.Querier, user dbx.User) (bool, error) {
	if !user.ScimManaged {
		return true, nil
	}
	id := uuid.UUID(user.ID.Bytes)
	var admin bool
	if err := tx.QueryRow(ctx,
		`SELECT EXISTS (SELECT 1 FROM user_roles
		  WHERE tenant_id = $1 AND user_id = $2 AND role = 'admin')`,
		user.TenantID, id.String(),
	).Scan(&admin); err != nil {
		return false, fmt.Errorf("scim: read admin role: %w", err)
	}
	if admin {
		return true, nil
	}
	if counter == nil {
		counter = tx
	}
	return superadmin.HasGrant(ctx, counter, id)
}

// sameAddress reports whether every address is the account's, ignoring letter
// case and blanks around it. A stored address may have them.
func sameAddress(user dbx.User, addresses ...string) bool {
	for _, a := range addresses {
		if !strings.EqualFold(strings.TrimSpace(a), strings.TrimSpace(user.Email)) {
			return false
		}
	}
	return true
}

// addressTaken reports whether another account of the tenant has the address,
// ignoring letter case.
func addressTaken(ctx context.Context, tx pgx.Tx, tenantID pgtype.UUID, id uuid.UUID, address string) (bool, error) {
	var taken bool
	if err := tx.QueryRow(ctx,
		`SELECT EXISTS (SELECT 1 FROM users WHERE tenant_id = $1 AND lower(email) = lower($2) AND id <> $3)`,
		tenantID, address, id,
	).Scan(&taken); err != nil {
		return false, fmt.Errorf("scim: read address: %w", err)
	}
	return taken, nil
}

// planPatch walks the operations and extracts ONLY the allow-listed
// attributes. Role/group/unknown paths are silently skipped (P0-508-3). Only
// `add` / `replace` ops mutate; `remove` of `active` is treated as a no-op
// here (deprovision is an explicit active=false, not a remove).
func planPatch(ops []PatchOperation) (patchIntent, error) {
	var intent patchIntent
	for _, op := range ops {
		switch normalizeOp(op.Op) {
		case "add", "replace":
			// fallthrough to value handling
		default:
			// unknown/remove op: ignore (no error — be liberal in what we accept)
			continue
		}
		path := normalizePath(op.Path)
		switch path {
		case "active":
			b, ok := decodeBool(op.Value)
			if !ok {
				return patchIntent{}, fmt.Errorf("%w: `active` value must be boolean", ErrInvalidPatch)
			}
			intent.setActive = true
			intent.active = b
		case "displayname":
			str, ok := decodeString(op.Value)
			if !ok {
				return patchIntent{}, fmt.Errorf("%w: `displayName` value must be string", ErrInvalidPatch)
			}
			intent.setDisplayName = true
			intent.displayName = str
		case "username":
			if str, ok := decodeString(op.Value); ok {
				intent.userNames = append(intent.userNames, strings.TrimSpace(str))
			}
		case "":
			// No-path replace: value is an object of attributes (RFC 7644
			// §3.5.2.3). Read ONLY active, displayName + userName; ignore everything
			// else (notably `roles` — P0-508-3).
			var obj map[string]json.RawMessage
			if err := json.Unmarshal(op.Value, &obj); err != nil {
				// Not an object — nothing allow-listed to apply; skip.
				continue
			}
			for k, raw := range obj {
				switch normalizePath(k) {
				case "active":
					if b, ok := decodeBool(raw); ok {
						intent.setActive = true
						intent.active = b
					}
				case "displayname":
					if str, ok := decodeString(raw); ok {
						intent.setDisplayName = true
						intent.displayName = str
					}
				case "username":
					if str, ok := decodeString(raw); ok {
						intent.userNames = append(intent.userNames, strings.TrimSpace(str))
					}
					// any other key (roles, groups, ...) is ignored.
				}
			}
		default:
			// roles / groups / emails / unknown attribute path: ignore.
			continue
		}
	}
	return intent, nil
}

// noteRemoval marks the audit detail of a change to a membership an admin
// removed, which SCIM cannot re-enable.
func noteRemoval(detail map[string]any, row dbx.User) {
	if row.MembershipRemovedAt.Valid {
		detail["membership_removed"] = true
	}
}

// noteLostSignIn marks a removed account that this change stopped from signing
// in, which `active` in the payload does not show.
func noteLostSignIn(detail map[string]any, row dbx.User, lost bool) {
	if lost && row.MembershipRemovedAt.Valid {
		detail["lost_sign_in"] = true
	}
}

// revokeAccess revokes the user's sessions and API keys inside the
// deprovision transaction (AC-4, #1915).
func (s *Store) revokeAccess(ctx context.Context, q *dbx.Queries, tenantID pgtype.UUID, userID uuid.UUID) error {
	if err := users.RevokeAccess(ctx, q, uuid.UUID(tenantID.Bytes), userID); err != nil {
		return fmt.Errorf("scim: %w", err)
	}
	return nil
}

// adminWatch carries the tenant's admin-roster lock and pre-change admin
// count through a deprovision (#2273). The zero value watches nothing.
type adminWatch struct {
	guard  users.AdminGuard
	active bool
}

// watchAdmins takes the tenant's admin-roster lock and counts its active
// admins, before the caller reads roles or writes. Holding the same lock as the
// admin API means two concurrent deprovisions of the last two admins cannot
// both see the other still active. Losing a tenant's last admin never refuses a
// deprovision (#2261 decisions D5); alertIfLastAdmin only reports it, and only
// for a deprovision. The one refusal is the last usable super_admin
// (guardGrant).
func (s *Store) watchAdmins(ctx context.Context, q *dbx.Queries, tenantID pgtype.UUID, deprovisioning bool) (adminWatch, error) {
	g, err := users.LockAdmins(ctx, q, uuid.UUID(tenantID.Bytes))
	if err != nil {
		return adminWatch{}, fmt.Errorf("scim: %w", err)
	}
	return adminWatch{guard: g, active: deprovisioning}, nil
}

// alertIfLastAdmin recounts the tenant's active admins after a deprovision.
// When the count went from one or more to zero it notifies every active
// super-admin and writes a tenant_last_admin_deprovisioned audit row, in the
// deprovision's transaction (#2273).
//
// The alert is best-effort (#2504). The notify call and the audit write each
// run under a SAVEPOINT, so an error in either rolls back only that step and
// is logged at ERROR; the deprovision still commits, because a departed
// person must not keep access while the IdP retries. A notify failure is
// recorded on the audit row as notify_error (see notifyErrorDetail), with the
// full error in the log line. If rolling back to a savepoint
// itself fails, the transaction is aborted and the commit reports it.
func (s *Store) alertIfLastAdmin(ctx context.Context, tx pgx.Tx, w adminWatch, tenantID pgtype.UUID, actorCredentialID, targetUserID uuid.UUID) error {
	if !w.active {
		return nil
	}
	err := w.guard.Check(ctx, dbx.New(tx))
	if err == nil {
		return nil
	}
	if !errors.Is(err, users.ErrLastAdmin) {
		return fmt.Errorf("scim: %w", err)
	}
	detail := map[string]any{
		"active_admins_before": w.guard.Before(),
		"active_admins_after":  0,
	}
	var notified int32
	if err := savepoint(ctx, tx, func(db dbx.DBTX) error {
		var nErr error
		notified, nErr = s.notifySuperAdmins(ctx, db, dbx.NotifySuperAdminsLastAdminDeprovisionedParams{
			TenantID:            tenantID,
			DeprovisionedUserID: pgtype.UUID{Bytes: targetUserID, Valid: true},
		})
		return nErr
	}); err != nil {
		slog.ErrorContext(ctx, "scim: last-admin alert: notify super-admins failed; deprovision proceeds",
			"tenant_id", uuid.UUID(tenantID.Bytes), "user_id", targetUserID, "error", err)
		detail["notify_error"] = notifyErrorDetail(err)
	} else {
		detail["super_admins_notified"] = notified
	}
	if err := savepoint(ctx, tx, func(db dbx.DBTX) error {
		return s.writeAudit(ctx, dbx.New(db), tenantID, actorCredentialID, targetUserID, ActionLastAdminDeprovisioned, detail)
	}); err != nil {
		slog.ErrorContext(ctx, "scim: last-admin alert: audit write failed; deprovision proceeds",
			"tenant_id", uuid.UUID(tenantID.Bytes), "user_id", targetUserID, "error", err)
	}
	return nil
}

// notifyErrorOther is the notify_error text for a failure that is not a
// Postgres error.
const notifyErrorOther = "notify failed (not a database error); see the server log"

// notifyErrorDetail is the notify_error value for the last-admin audit row.
// Tenant admins can read that row, so it never carries err.Error(): a
// connection failure or timeout can name hosts, ports and pool settings
// (#2514). A Postgres error is recorded by its SQLSTATE; anything else gets
// a fixed text. The full error goes to the slog line beside it.
func notifyErrorDetail(err error) string {
	var pgErr *pgconn.PgError
	if errors.As(err, &pgErr) {
		return "SQLSTATE " + pgErr.Code
	}
	return notifyErrorOther
}

// notifySuperAdmins calls the SECURITY DEFINER notifier, or the test hook
// when one is set.
func (s *Store) notifySuperAdmins(ctx context.Context, db dbx.DBTX, arg dbx.NotifySuperAdminsLastAdminDeprovisionedParams) (int32, error) {
	if s.notify != nil {
		return s.notify(ctx, db, arg)
	}
	n, err := dbx.New(db).NotifySuperAdminsLastAdminDeprovisioned(ctx, arg)
	if err != nil {
		return 0, fmt.Errorf("scim: notify super-admins: %w", err)
	}
	return n, nil
}

// savepoint runs fn under a SAVEPOINT of tx. An error from fn rolls back to
// the savepoint and is returned, leaving tx usable.
func savepoint(ctx context.Context, tx pgx.Tx, fn func(dbx.DBTX) error) error {
	sp, err := tx.Begin(ctx)
	if err != nil {
		return fmt.Errorf("scim: savepoint: %w", err)
	}
	if err := fn(sp); err != nil {
		if rbErr := sp.Rollback(ctx); rbErr != nil {
			return fmt.Errorf("scim: rollback to savepoint: %w (after %w)", rbErr, err)
		}
		return err
	}
	if err := sp.Commit(ctx); err != nil {
		return fmt.Errorf("scim: release savepoint: %w", err)
	}
	return nil
}

// forgetCredentials is the after-commit half of revokeAccess: drop the
// user's keys from credstore memory.
func (s *Store) forgetCredentials(tenantID string, userID uuid.UUID) {
	if s.creds != nil {
		s.creds.RevokeUserInMemory(tenantID, userID.String())
	}
}

func (s *Store) writeAudit(ctx context.Context, q *dbx.Queries, tenantID pgtype.UUID, actorCredentialID uuid.UUID, targetUserID uuid.UUID, action string, detail map[string]any) error {
	payload, err := json.Marshal(detail)
	if err != nil {
		return fmt.Errorf("scim: marshal audit detail: %w", err)
	}
	if err := q.InsertSCIMAuditLog(ctx, dbx.InsertSCIMAuditLogParams{
		TenantID:          tenantID,
		ActorCredentialID: pgtype.UUID{Bytes: actorCredentialID, Valid: true},
		TargetUserID:      pgtype.UUID{Bytes: targetUserID, Valid: true},
		Action:            action,
		Detail:            payload,
	}); err != nil {
		return fmt.Errorf("scim: insert audit: %w", err)
	}
	return nil
}

func (s *Store) inTx(ctx context.Context, fn func(context.Context, *dbx.Queries) error) error {
	return s.inTxWith(ctx, func(ctx context.Context, _ pgx.Tx, q *dbx.Queries) error { return fn(ctx, q) })
}

// inTxWith is inTx that also hands fn the transaction, for a step that needs
// a SAVEPOINT (#2504).
func (s *Store) inTxWith(ctx context.Context, fn func(context.Context, pgx.Tx, *dbx.Queries) error) error {
	tx, err := s.pool.BeginTx(ctx, pgx.TxOptions{})
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback(ctx) }()
	if err := tenancy.ApplyTenant(ctx, tx); err != nil {
		return err
	}
	if err := fn(ctx, tx, dbx.New(tx)); err != nil {
		return err
	}
	return tx.Commit(ctx)
}

func (s *Store) inTxReadOnly(ctx context.Context, fn func(context.Context, *dbx.Queries) error) error {
	tx, err := s.pool.BeginTx(ctx, pgx.TxOptions{AccessMode: pgx.ReadOnly})
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback(ctx) }()
	if err := tenancy.ApplyTenant(ctx, tx); err != nil {
		return err
	}
	if err := fn(ctx, dbx.New(tx)); err != nil {
		return err
	}
	return tx.Commit(ctx)
}

func domainUserFromRow(row dbx.User) DomainUser {
	d := DomainUser{
		ID:          uuid.UUID(row.ID.Bytes),
		TenantID:    uuid.UUID(row.TenantID.Bytes),
		Email:       row.Email,
		DisplayName: row.DisplayName,
		Active:      row.Active,
	}
	if row.ScimExternalID != nil {
		d.ExternalID = *row.ScimExternalID
	}
	if row.CreatedAt.Valid {
		d.CreatedAt = row.CreatedAt.Time
	}
	if row.UpdatedAt.Valid {
		d.UpdatedAt = row.UpdatedAt.Time
	}
	return d
}

func isUniqueViolation(err error) bool {
	var pgErr *pgconn.PgError
	return errors.As(err, &pgErr) && pgErr.Code == pgUniqueViolation
}

// clampInt32 narrows a non-negative pagination int to int32 with an explicit
// dominating upper-bound check (CodeQL go/incorrect-integer-conversion): a
// negative value clamps to 0, a value above math.MaxInt32 clamps to
// math.MaxInt32, so the int32() conversion can never overflow. The SCIM
// handler already clamps count/startIndex to a small page cap (RFC 7644
// §3.4.2.4); this is the defense-in-depth guard at the storage boundary so the
// narrowing is provably safe regardless of the caller.
func clampInt32(n int) int32 {
	if n < 0 {
		return 0
	}
	if n > math.MaxInt32 {
		return math.MaxInt32
	}
	return int32(n)
}

func strPtr(s string) *string { return &s }

func strPtrOrNil(s string) *string {
	if s == "" {
		return nil
	}
	return &s
}
