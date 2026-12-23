// The personal-key side of the store (#3223): the live-key limit, revoking
// your own key, and recording a key-for-token exchange.

package apikeystore

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/mgoodric/security-atlas/internal/api/credstore"
	"github.com/mgoodric/security-atlas/internal/db/advisorylock"
	"github.com/mgoodric/security-atlas/internal/db/dbx"
	"github.com/mgoodric/security-atlas/internal/tenancy"
)

// AuditActionKeyExchange is the me_audit_log action for one exchange.
const AuditActionKeyExchange = "api_key_exchange"

// ErrTooManyKeys is returned by Issue when IssueInput.MaxOwnedLive is reached.
var ErrTooManyKeys = errors.New("apikeystore: too many live keys")

// ErrPersonalKeyNotRotatable is Rotate's refusal of a personal key: the owner
// revokes it and creates another.
var ErrPersonalKeyNotRotatable = credstore.ErrPersonalKeyNotRotatable

// ErrCalendarTokenNotRotatable is the refusal to rotate a calendar feed token.
var ErrCalendarTokenNotRotatable = credstore.ErrCalendarTokenNotRotatable

// checkOwnedLimit enforces IssueInput.MaxOwnedLive inside the issuing
// transaction. The advisory lock serializes one user's concurrent issues.
func checkOwnedLimit(ctx context.Context, tx pgx.Tx, tenantID string, in IssueInput, now time.Time) error {
	if in.MaxOwnedLive <= 0 || in.IssuedBy == nil {
		return nil
	}
	if err := advisorylock.LockText(ctx, tx, advisorylock.PersonalKeyIssue,
		tenantID+":"+in.IssuedBy.String()); err != nil {
		return fmt.Errorf("apikeystore: lock owner: %w", err)
	}
	var n int
	if err := tx.QueryRow(ctx, `
		SELECT count(*) FROM api_keys
		WHERE tenant_id = $1 AND issued_by = $2 AND purpose = $3
		  AND revoked_at IS NULL
		  AND (expires_at IS NULL OR expires_at > $4)
		  AND (retires_at IS NULL OR retires_at > $4)`,
		tenantID, *in.IssuedBy, in.Purpose, now).Scan(&n); err != nil {
		return fmt.Errorf("apikeystore: count owned keys: %w", err)
	}
	if n >= in.MaxOwnedLive {
		return ErrTooManyKeys
	}
	return nil
}

// RevokeOwned revokes the key id only when owner is its issued_by, and
// answers ErrUnknownKey otherwise, so a caller learns nothing about other
// people's keys. owner never changes on a row, so reading it before Revoke
// is not a race.
func (s *Store) RevokeOwned(ctx context.Context, tenantID string, id, owner uuid.UUID, by Actor) error {
	err := s.inTenantTx(ctx, tenantID, func(tx pgx.Tx) error {
		var one int
		return tx.QueryRow(ctx,
			`SELECT 1 FROM api_keys WHERE tenant_id = $1 AND id = $2 AND issued_by = $3`,
			tenantID, id, owner).Scan(&one)
	})
	if errors.Is(err, pgx.ErrNoRows) {
		return ErrUnknownKey
	}
	if err != nil {
		return err
	}
	return s.Revoke(ctx, tenantID, id, by)
}

// RecordExchange records that the access token jti, expiring at expiresAt,
// was issued for key: the key→token row revocation follows, and the
// api_key_exchange audit row. Neither holds the key or the token. The caller
// returns the token only when this succeeds.
//
// The key row is locked FOR SHARE and re-checked, so a concurrent revoke
// either commits first (ErrUnknownKey here) or waits and then revokes jti.
func (s *Store) RecordExchange(ctx context.Context, key credstore.Credential, jti string, expiresAt time.Time) error {
	keyID, err := keyIDToPg(key.ID)
	if err != nil {
		return err
	}
	tid, err := uuidToPg(key.TenantID)
	if err != nil {
		return err
	}
	return s.inTenantTx(ctx, key.TenantID, func(tx pgx.Tx) error {
		var one int
		err := tx.QueryRow(ctx,
			`SELECT 1 FROM api_keys WHERE tenant_id = $1 AND id = $2 AND revoked_at IS NULL FOR SHARE`,
			tid, keyID).Scan(&one)
		if errors.Is(err, pgx.ErrNoRows) {
			return ErrUnknownKey
		}
		if err != nil {
			return fmt.Errorf("apikeystore: lock key: %w", err)
		}
		if _, err := tx.Exec(ctx,
			`DELETE FROM api_key_access_tokens WHERE tenant_id = $1 AND api_key_id = $2 AND expires_at < now()`,
			tid, keyID); err != nil {
			return fmt.Errorf("apikeystore: prune tokens: %w", err)
		}
		if _, err := tx.Exec(ctx,
			`INSERT INTO api_key_access_tokens (jti, tenant_id, api_key_id, expires_at) VALUES ($1, $2, $3, $4)`,
			jti, tid, keyID, expiresAt); err != nil {
			return fmt.Errorf("apikeystore: record token: %w", err)
		}
		owner, _ := credstore.CallerUserID(key)
		return writeAudit(ctx, dbx.New(tx), tid, Actor{UserID: owner, Principal: key.ID}, AuditActionKeyExchange,
			map[string]any{},
			map[string]any{"key": keyAuditOf(key), "token_jti": jti, "token_expires_at": expiresAt.UTC()})
	})
}

// inTenantTx runs fn in one transaction under tenantID's RLS context.
func (s *Store) inTenantTx(ctx context.Context, tenantID string, fn func(pgx.Tx) error) error {
	tctx, err := tenancy.WithTenant(ctx, tenantID)
	if err != nil {
		return err
	}
	tx, err := s.pool.BeginTx(tctx, pgx.TxOptions{})
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback(tctx) }()
	if err := tenancy.ApplyTenant(tctx, tx); err != nil {
		return err
	}
	if err := fn(tx); err != nil {
		return err
	}
	return tx.Commit(tctx)
}
