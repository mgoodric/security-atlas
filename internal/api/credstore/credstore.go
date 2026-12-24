// Package credstore is the credential store backing the AdminCredentials
// service. Bearer tokens are hashed at rest; the plaintext is only returned
// at Issue or Rotate time. The Store type is the only surface callers need.
//
// The store serves lookups from in-memory maps. By default that is ALL it
// does — which is what slice 356b's chaos experiment measured as gap G-1
// (OE-435): a process restart silently and permanently invalidated every
// credential ever issued. Production wiring now attaches a Persister
// (cmd/atlas → apikeystore.Persister over the slice-034 `api_keys` table):
// issues, rotations and revocations write through to the table, and
// AttachPersistence rehydrates the maps at boot, so a credential issued
// before a restart authenticates after it. Stores without a Persister
// (unit tests, in-memory servers) behave exactly as before.
package credstore

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"strings"
	"sync"
	"time"

	"github.com/google/uuid"

	"github.com/mgoodric/security-atlas/internal/identity"
)

// ErrUnknownKey indicates a lookup or operation referenced a key that
// is not present, has been revoked, or is past its rotation grace.
var ErrUnknownKey = errors.New("credstore: unknown key")

// KindCalendarRead is the AllowedKinds entry of an ICS feed token: a
// credential minted by POST /v1/calendar/subscription that may only fetch
// the feed (slice 094 decision D3).
const KindCalendarRead = "calendar.read.v1"

// CalendarOnly reports whether c is an ICS feed token: its kinds are
// the set {KindCalendarRead} (a repeated entry is still that set). A key
// whose kinds include KindCalendarRead among others is a general key and
// is not one.
func (c Credential) CalendarOnly() bool {
	if len(c.Kinds) == 0 {
		return false
	}
	for _, k := range c.Kinds {
		if k != KindCalendarRead {
			return false
		}
	}
	return true
}

// Credential is the metadata view of an API key. Never includes the bearer
// token plaintext.
type Credential struct {
	ID             string
	TenantID       string
	ScopePredicate string
	Kinds          []string
	TTL            time.Duration
	IssuedAt       time.Time
	LastUsedAt     time.Time
	// RotatedFrom is the predecessor's id when this key was issued via
	// Rotate; empty for original Issue.
	RotatedFrom string
	// Last4 is the last four characters of the bearer token. Safe to
	// surface; cannot be used to authenticate.
	Last4 string
	// IsAdmin marks the credential as authorized to perform
	// admin-only actions — most notably POST /v1/schemas (slice 014).
	// Standard tenant credentials issued via Issue() have IsAdmin=false.
	// Admin credentials are minted via IssueAdmin() and are themselves
	// tenant-scoped: an admin for tenant A cannot register schemas for
	// tenant B (anti-criterion: no cross-tenant private-kind leak).
	IsAdmin bool
	// IsApprover marks the credential as authorized to approve
	// audit-binding artifacts — specifically the FrameworkScope predicate
	// (slice 018, PATCH /v1/framework-scopes/{id}/approve). Like IsAdmin
	// it is tenant-scoped: an approver for tenant A cannot approve
	// scopes for tenant B. IsAdmin implies IsApprover (admins can do
	// anything an approver can) but the converse is not true.
	//
	// Policy approval also requires a person (#1807): a credential bound
	// to no user (MinterUserID == "") holding IsApprover is refused there.
	//
	// In v1 the approver role is minted via IssueApprover. Slice 035
	// will graduate this to full OPA-driven RBAC; until then the
	// flag-on-credential pattern matches slice 014's IsAdmin shape.
	IsApprover bool
	// UserID is a free-form identifier — for v1 it is the credential id
	// itself ("key_…") and the FrameworkScope approve handler records
	// it onto the approver_user_id column. Slice 034 (OIDC RP + local
	// users) will replace this with a real user id from the IdP claims.
	UserID string
	// OwnerRoles is the list of control-owner roles this credential
	// holds: an API key's admin-set label, or a JWT's role claim. Gates
	// read it through authz (authz.HasOwnerRole for attestation, #2523),
	// which drops a user session's claim: it outlives a revoke (#2381).
	OwnerRoles []string
	// TenantRoles is the caller's live user_roles for the current tenant,
	// as authzmw resolved them for this request's decision (#2428). It is
	// in memory only: never persisted, never set by authentication, and
	// empty for a request that did not pass authzmw. Handler gates read it
	// through authz.IsTenantAdmin / authz.IsTenantApprover, never directly.
	TenantRoles []string
	// Purpose marks a key minted for a specific job rather than an
	// ordinary issue: PurposeBootstrapRecovery (the admin key
	// reset-bootstrap mints) or PurposePolicySync. Persisted in
	// api_keys.purpose, so the marker survives a restart; a Rotate
	// successor inherits it.
	Purpose string
	// MintedBy is the users(id) uuid of whoever minted the key, for
	// attribution only (api_keys.minted_by). It is NOT the key's identity:
	// UserID is. Nothing authorizes on it. Set on recovery keys (#1892);
	// a Rotate successor inherits it.
	MintedBy string
	// Label is the admin-chosen name for an API key (api_keys.label,
	// #2384). Display only; a Rotate successor inherits it.
	Label string
	// RetiresAt is api_keys.retires_at: non-zero on a rotated-out
	// predecessor, which stops authenticating after it. Set by the
	// DB-backed list (#1953); the in-memory maps track retirement apart.
	RetiresAt time.Time
	// System marks an in-process platform credential, not an API key:
	// the identity a domain writer ingests its evidence under
	// (ingest.SystemCredential). Never persisted and never authenticated;
	// ingest records it as credential_type "system" in provenance.
	System bool
}

// PurposeBootstrapRecovery marks the admin key POST
// /v1/admin/install/reset-bootstrap mints (#1892). RevokePurpose finds
// these by the marker and id, never by bearer.
const PurposeBootstrapRecovery = "bootstrap-recovery"

// PurposePolicySync marks a key that may only sync policies (#2849): the
// Confluence policy connector's key. Every API surface refuses it
// (PolicySyncOnly); only the policy sync endpoint will accept it.
const PurposePolicySync = "policy-sync"

// PurposeAPIAccess marks a key a person issued for themselves (#3223). Its
// only use is the exchange at POST /oauth/token; every API surface refuses
// the key itself (ExchangeOnly).
const PurposeAPIAccess = "api-access"

// ExchangeOnly reports whether c is a personal key that may only be
// exchanged for an access token.
func (c Credential) ExchangeOnly() bool {
	return c.Purpose == PurposeAPIAccess
}

// PolicySyncOnly reports whether c is a policy-sync key, which every route
// but the policy sync endpoint refuses.
func (c Credential) PolicySyncOnly() bool {
	return c.Purpose == PurposePolicySync
}

// ExpiresAt is IssuedAt + TTL, or the zero time for a credential with no
// TTL (it never expires).
func (c Credential) ExpiresAt() time.Time {
	if c.TTL <= 0 {
		return time.Time{}
	}
	return c.IssuedAt.Add(c.TTL)
}

// expired reports whether c's TTL has run out at now. The api_keys
// expires_at column is the same IssuedAt + TTL, so a key expires in memory
// at the moment LoadActive would stop reloading it (#1892).
func (c Credential) expired(now time.Time) bool {
	exp := c.ExpiresAt()
	return !exp.IsZero() && now.After(exp)
}

// Persister is the optional durability backend for a Store (OE-435). When
// attached, every issue/rotate/revoke writes through to it and
// AttachPersistence rehydrates the in-memory maps from it at boot, so
// credentials survive a process restart. The production implementation is
// apikeystore.Persister over the slice-034 `api_keys` table (tenant-scoped,
// RLS-enforced, HMAC-SHA256 token hashes per ADR 0002); this interface
// exists so credstore does not import the DB stack.
type Persister interface {
	// NewID returns a fresh credential id ("key_..." form) whose suffix the
	// backend can round-trip through its storage — the id a credential is
	// issued under MUST be the id it reloads under.
	NewID() (string, error)
	// HashToken maps a bearer plaintext to the hex-encoded at-rest hash the
	// backend persists. The Store keys its in-memory lookup map with the
	// same value so loaded rows and live issues share one hash scheme.
	HashToken(token string) string
	// Insert durably records a newly issued credential.
	Insert(rec PersistedCredential) error
	// Rotate durably records a rotation: insert the successor and set the
	// predecessor's retirement deadline, atomically.
	Rotate(successor PersistedCredential, predecessorID, tenantID string, retiresAt time.Time) error
	// Revoke durably marks the credential revoked.
	Revoke(id, tenantID string) error
	// LoadActive returns every credential that should authenticate right
	// now: not revoked, not expired, not past its rotation grace.
	LoadActive() ([]PersistedCredential, error)
}

// PersistedCredential is the wire shape between the Store and a Persister.
// TokenHashHex is the Persister.HashToken output — never a plaintext.
type PersistedCredential struct {
	Cred         Credential
	TokenHashHex string
	// RetiresAt is non-zero on a rotated-out predecessor still inside its
	// grace window.
	RetiresAt time.Time
}

type state int

const (
	stateActive state = iota
	stateRevoked
)

type record struct {
	cred      Credential
	tokenHash string
	state     state
	// retiresAt is non-zero on a predecessor after Rotate. The key
	// authenticates until this timestamp; after, Authenticate rejects.
	retiresAt time.Time
	// persisted marks records the attached Persister holds a row for.
	// Memory-only records (anything issued before AttachPersistence — the
	// bootstrap credentials — plus every IssueFixedAdmin credential) skip
	// the write-through on Rotate/Revoke.
	persisted bool
}

// Store is the credential store: in-memory maps, optionally write-through
// persisted via an attached Persister.
type Store struct {
	mu            sync.Mutex
	byID          map[string]*record
	byTokenHash   map[string]*record
	rotationGrace time.Duration
	persist       Persister
	gate          UserGate
}

// UserGate is the per-request durable check Authenticate runs on top of the
// in-memory record.
//
// UserCanAuthenticate reports whether the user a credential belongs to may
// still use it (#1915). Authenticate consults it for every credential owned
// by a user, including ones served from memory, so a deactivated user's key
// is refused even if its in-memory record outlived the revocation. keyID is
// the credential's id when the store holds an api_keys row for it, and empty
// for a memory-only credential. With a keyID the gate also refuses a key
// whose row is revoked (#1947): RevokeUserInMemory reaches only the replica
// that ran the deactivation, so on every other replica the durable
// revoked_at is what keeps the key dead once the user is re-activated.
//
// KeyCanAuthenticate covers a persisted credential with no user (#1964):
// admin-minted and push keys, rehydrated into every replica's memory at
// boot. Revoke reaches only the replica that ran it, so the key's api_keys
// row must exist and not be revoked. Memory-only credentials with no user
// (the env bootstrap key, IssueFixedAdmin) have no row and skip the gate.
type UserGate interface {
	UserCanAuthenticate(tenantID, userID, keyID string) (bool, error)
	KeyCanAuthenticate(tenantID, keyID string) (bool, error)
}

// SetUserGate wires the user-status check. Nil disables it.
func (s *Store) SetUserGate(g UserGate) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.gate = g
}

// RevokeUserInMemory marks every in-memory credential owned by userID in
// tenantID revoked, WITHOUT writing through to the Persister. It is the
// after-commit step of deactivation (#1915): the durable revocation already
// committed in the transaction that disabled the user. Returns the number of
// records revoked.
func (s *Store) RevokeUserInMemory(tenantID, userID string) int {
	if userID == "" {
		return 0
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	n := 0
	for _, r := range s.byID {
		if r.state != stateActive || r.cred.TenantID != tenantID || r.cred.UserID != userID {
			continue
		}
		r.state = stateRevoked
		n++
	}
	return n
}

// New returns a Store. rotationGrace controls how long a rotated-out
// predecessor stays valid; pass 0 for "no grace" (tests).
func New(rotationGrace time.Duration) *Store {
	return &Store{
		byID:          map[string]*record{},
		byTokenHash:   map[string]*record{},
		rotationGrace: rotationGrace,
	}
}

// AttachPersistence wires a Persister and rehydrates the in-memory maps
// from it (load-at-boot). Returns the number of credentials loaded. From
// this point on, issues/rotations/revocations write through to p and fail
// closed on persistence errors — a credential that would silently die at
// the next restart is worse than a failed issuance. Records already in
// memory (bootstrap credentials issued before the attach) are left as
// memory-only and keep authenticating via the legacy hash fallback.
// Attach at most once, before the store serves traffic.
func (s *Store) AttachPersistence(p Persister) (int, error) {
	if p == nil {
		return 0, errors.New("credstore: nil persister")
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.persist != nil {
		return 0, errors.New("credstore: persistence already attached")
	}
	rows, err := p.LoadActive()
	if err != nil {
		return 0, fmt.Errorf("credstore: load persisted credentials: %w", err)
	}
	s.persist = p
	loaded := 0
	for _, pc := range rows {
		if _, exists := s.byID[pc.Cred.ID]; exists {
			continue
		}
		if _, exists := s.byTokenHash[pc.TokenHashHex]; exists {
			continue
		}
		r := &record{
			cred:      pc.Cred,
			tokenHash: pc.TokenHashHex,
			state:     stateActive,
			retiresAt: pc.RetiresAt,
			persisted: true,
		}
		s.byID[pc.Cred.ID] = r
		s.byTokenHash[r.tokenHash] = r
		loaded++
	}
	return loaded, nil
}

// hash maps a bearer plaintext to the store's lookup-map key: the
// Persister's at-rest hash when one is attached (HMAC-SHA256 per ADR 0002
// in production), the legacy unkeyed SHA-256 otherwise.
func (s *Store) hash(token string) string {
	if s.persist != nil {
		return s.persist.HashToken(token)
	}
	return hashToken(token)
}

// lookupTokenLocked resolves a plaintext to its record. Caller holds s.mu.
// With persistence attached it first tries the Persister's hash scheme,
// then falls back to the legacy SHA-256 keys — records issued before
// AttachPersistence (the cmd/atlas bootstrap credentials) live under the
// legacy scheme and must keep authenticating.
func (s *Store) lookupTokenLocked(token string) (*record, bool) {
	if r, ok := s.byTokenHash[s.hash(token)]; ok {
		return r, true
	}
	if s.persist != nil {
		if r, ok := s.byTokenHash[hashToken(token)]; ok {
			return r, true
		}
	}
	return nil, false
}

// Issue creates a new credential and returns the bearer plaintext. The
// caller must surface the plaintext exactly once and discard it.
func (s *Store) Issue(tenantID, scope string, kinds []string, ttl time.Duration) (Credential, string, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.issueLocked(tenantID, scope, kinds, ttl, "", false, false, nil)
}

// IssueMinted is Issue with the minting admin recorded in MintedBy, the
// gRPC AdminCredentialsService.Issue path (#1947). mintedBy is a users(id)
// uuid or empty, and is attribution only: the key stays a machine key whose
// UserID is its own id, so it never acts as the minter and keeps working
// after the minter is disabled. Operators revoke such keys deliberately.
func (s *Store) IssueMinted(tenantID, scope string, kinds []string, ttl time.Duration, mintedBy string) (Credential, string, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	cred, token, r, err := s.buildLocked(tenantID, scope, kinds, ttl, "", false, false, nil)
	if err != nil {
		return Credential{}, "", err
	}
	cred.MintedBy = mintedBy
	r.cred = cred
	if err := s.commitLocked(cred, r); err != nil {
		return Credential{}, "", err
	}
	return cred, token, nil
}

// IssueOwned is Issue for a key that belongs to a person: its UserID is
// userID, a users(id) uuid, persisted as api_keys.issued_by. The key is
// that person's own: Authenticate refuses it once they are deactivated,
// and deactivation revokes it. The calendar subscription mints its ICS
// token this way, so the feed can show its owner only the modules they
// may see (#2173). An empty userID mints an ordinary unowned key, as Issue.
func (s *Store) IssueOwned(tenantID string, kinds []string, ttl time.Duration, userID string) (Credential, string, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	cred, token, r, err := s.buildLocked(tenantID, "", kinds, ttl, "", false, false, nil)
	if err != nil {
		return Credential{}, "", err
	}
	if userID != "" {
		cred.UserID = userID
		r.cred = cred
	}
	if err := s.commitLocked(cred, r); err != nil {
		return Credential{}, "", err
	}
	return cred, token, nil
}

// IssueAdmin mints an admin-flagged credential for tenantID. Admin
// credentials are still tenant-scoped — they unlock admin-only actions
// (e.g. POST /v1/schemas) for THIS tenant only. There is no global admin
// in the v1 design. Admin implies approver — schema-registry admins are
// trusted with audit-binding sign-off too.
func (s *Store) IssueAdmin(tenantID string, ttl time.Duration) (Credential, string, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.issueLocked(tenantID, "", nil, ttl, "", true, true, nil)
}

// IssueRecoveryAdmin mints the admin key reset-bootstrap writes to the
// bootstrap-token file (#1892): IssueAdmin, marked
// PurposeBootstrapRecovery, with the minting user recorded in MintedBy.
// mintedBy is a users(id) uuid or empty. It is attribution only: the
// key's UserID stays its own credential id, so the key never acts as, or
// counts as a key of, the user who minted it. ttl must be positive: a
// recovery key always expires.
func (s *Store) IssueRecoveryAdmin(tenantID string, ttl time.Duration, mintedBy string) (Credential, string, error) {
	if ttl <= 0 {
		return Credential{}, "", errors.New("credstore: recovery admin key needs a positive ttl")
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	cred, token, r, err := s.buildLocked(tenantID, "", nil, ttl, "", true, true, nil)
	if err != nil {
		return Credential{}, "", err
	}
	cred.Purpose = PurposeBootstrapRecovery
	cred.MintedBy = mintedBy
	r.cred = cred
	if err := s.commitLocked(cred, r); err != nil {
		return Credential{}, "", err
	}
	return cred, token, nil
}

// IssueFixedAdmin mints an admin-flagged credential for tenantID whose
// bearer token is the caller-supplied `token` rather than a freshly
// generated random one. Slice 037 uses this so the offline
// atlas-bootstrap container can authenticate control-bundle uploads with
// a deterministic pre-shared token (ATLAS_BOOTSTRAP_TOKEN).
//
// This is a self-host bootstrap convenience, not a production auth path:
// the token is operator-supplied and the .env.example flags it as a
// must-rotate value. Returns an error if token is empty.
//
// OE-435: fixed-admin credentials are NEVER written through to an attached
// Persister. The token is re-minted from ATLAS_BOOTSTRAP_TOKEN on every
// boot (it already survives restarts by construction), and persisting the
// same deterministic token each boot would collide with the api_keys
// token-hash uniqueness constraint.
func (s *Store) IssueFixedAdmin(tenantID, token string) (Credential, error) {
	if token == "" {
		return Credential{}, errors.New("credstore: fixed admin token must not be empty")
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	id, err := randomHex(16)
	if err != nil {
		return Credential{}, err
	}
	credID := "key_" + id
	cred := Credential{
		ID:         credID,
		TenantID:   tenantID,
		IssuedAt:   time.Now().UTC(),
		Last4:      token[len(token)-min(4, len(token)):],
		IsAdmin:    true,
		IsApprover: true,
		UserID:     credID,
	}
	r := &record{cred: cred, tokenHash: s.hash(token), state: stateActive}
	s.byID[cred.ID] = r
	s.byTokenHash[r.tokenHash] = r
	return cred, nil
}

// IssueApprover mints an approver-flagged credential for tenantID. The
// approver role gates audit-binding sign-off — most notably the slice-018
// FrameworkScope `approve` transition (POST /v1/framework-scopes/{id}/approve).
// Approver credentials cannot register schemas (that remains admin-only) so
// the boundary between "auditor sign-off" and "platform admin" stays clean.
//
// Tenant-scoped: an approver for tenant A cannot approve scopes for tenant B.
// Slice 035 graduates this to OPA-driven RBAC; until then the flag-on-credential
// pattern matches slice 014's IsAdmin shape.
func (s *Store) IssueApprover(tenantID string, ttl time.Duration) (Credential, string, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.issueLocked(tenantID, "", nil, ttl, "", false, true, nil)
}

// IssueOwner mints a credential carrying the supplied OwnerRoles for
// tenantID. Slice 011 uses this to gate the manual-control attestation
// endpoint: the bearer must hold the control's `owner_role` to attest.
// Admin and approver flags are off — an owner cannot register schemas
// or approve framework scopes. Tenant-scoped like every other issuer:
// an owner for tenant A cannot attest controls for tenant B.
func (s *Store) IssueOwner(tenantID string, roles []string, ttl time.Duration) (Credential, string, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.issueLocked(tenantID, "", nil, ttl, "", false, false, roles)
}

// Rotate issues a successor credential. The predecessor remains valid until
// now + rotationGrace; the return value carries that grace deadline. Holds
// the store lock for the duration so a concurrent Revoke or duplicate
// Rotate of the same id cannot interleave.
func (s *Store) Rotate(id string) (successor Credential, bearer string, predecessorExpiresAt time.Time, err error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.rotateLocked(id, func(pc PersistedCredential, pred *record, retiresAt time.Time) error {
		if pred.persisted {
			if perr := s.persist.Rotate(pc, id, pred.cred.TenantID, retiresAt); perr != nil {
				return fmt.Errorf("credstore: persist rotate: %w", perr)
			}
			return nil
		}
		if perr := s.persist.Insert(pc); perr != nil {
			return fmt.Errorf("credstore: persist rotate successor: %w", perr)
		}
		return nil
	})
}

// ErrPersonalKeyNotRotatable is the refusal to rotate a personal key.
var ErrPersonalKeyNotRotatable = errors.New("credstore: a personal API key cannot be rotated")

// ErrCalendarTokenNotRotatable is the refusal to rotate, in api_keys, a key
// that may read the calendar feed: the feed reads only this store's memory,
// which such a successor does not reach (#3336). CalendarTokenNotRotatableMsg
// is what both admin APIs tell the caller.
var ErrCalendarTokenNotRotatable = errors.New("credstore: a calendar feed token cannot be rotated")

// CalendarTokenNotRotatableMsg is the caller-facing text of that refusal.
const CalendarTokenNotRotatableMsg = "a calendar feed token cannot be rotated; revoke it and subscribe to the calendar again"

// rotateLocked builds the successor of id and, when a Persister is
// attached, hands it to persist before either key changes in memory.
// Caller must hold s.mu.
func (s *Store) rotateLocked(id string, persist func(pc PersistedCredential, pred *record, retiresAt time.Time) error) (successor Credential, bearer string, predecessorExpiresAt time.Time, err error) {
	pred, ok := s.byID[id]
	if !ok || pred.state != stateActive {
		err = ErrUnknownKey
		return
	}
	// An expired key is as dead as a retired one: a successor gets a fresh TTL.
	if !pred.retiresAt.IsZero() || pred.cred.expired(time.Now().UTC()) {
		err = ErrUnknownKey
		return
	}
	// #3223: a personal key is revoked and recreated, never rotated.
	if pred.cred.Purpose == PurposeAPIAccess {
		err = ErrPersonalKeyNotRotatable
		return
	}

	var rec *record
	successor, bearer, rec, err = s.buildLocked(pred.cred.TenantID, pred.cred.ScopePredicate, pred.cred.Kinds, pred.cred.TTL, id, pred.cred.IsAdmin, pred.cred.IsApprover, pred.cred.OwnerRoles)
	if err != nil {
		return
	}
	// A rotated recovery key stays a recovery key, so rotation cannot
	// strip the marker the next reset and sign-in revoke by.
	successor.Purpose = pred.cred.Purpose
	rec.cred.Purpose = pred.cred.Purpose
	successor.MintedBy = pred.cred.MintedBy
	rec.cred.MintedBy = pred.cred.MintedBy
	successor.Label = pred.cred.Label
	rec.cred.Label = pred.cred.Label

	predecessorExpiresAt = time.Now().UTC().Add(s.rotationGrace)
	if s.persist != nil {
		pc := PersistedCredential{Cred: successor, TokenHashHex: rec.tokenHash}
		if !pred.persisted {
			// The predecessor has no api_keys row (memory-only bootstrap
			// credential), so its retirement is memory-only too and the
			// successor's rotated_from must be cleared — the FK it names
			// does not exist.
			pc.Cred.RotatedFrom = ""
		}
		if err = persist(pc, pred, predecessorExpiresAt); err != nil {
			return
		}
		rec.persisted = true
	}
	s.byID[successor.ID] = rec
	s.byTokenHash[rec.tokenHash] = rec
	pred.retiresAt = predecessorExpiresAt
	return
}

// Revoke invalidates the key immediately. Subsequent Authenticate calls
// with its bearer return ErrUnknownKey. Fails closed when the durable
// revocation cannot be recorded — an in-memory-only revoke would silently
// resurrect the key at the next restart.
func (s *Store) Revoke(id string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	r, ok := s.byID[id]
	if !ok {
		return ErrUnknownKey
	}
	if s.persist != nil && r.persisted {
		if err := s.persist.Revoke(id, r.cred.TenantID); err != nil {
			return fmt.Errorf("credstore: persist revoke: %w", err)
		}
	}
	r.state = stateRevoked
	return nil
}

// TenantOf reports the tenant of the credential with id, in any state.
// The gRPC admin service uses it to keep Rotate and Revoke inside the
// caller's tenant (#2167).
func (s *Store) TenantOf(id string) (string, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	r, ok := s.byID[id]
	if !ok {
		return "", false
	}
	return r.cred.TenantID, true
}

// MemoryOnly reports whether id is a credential the store holds with no
// api_keys row behind it: a bootstrap key, or any key on a store with no
// Persister. For every other key the database is the record (#3245).
func (s *Store) MemoryOnly(id string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	r, ok := s.byID[id]
	return ok && !r.persisted
}

// MarkRevokedInMemory drops id from the live keys after its revocation was
// committed to api_keys by another path. No write-through.
func (s *Store) MarkRevokedInMemory(id string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if r, ok := s.byID[id]; ok {
		r.state = stateRevoked
	}
}

// RotationGrace is how long Rotate keeps a predecessor valid.
func (s *Store) RotationGrace() time.Duration { return s.rotationGrace }

// ContextLoader is a Persister whose LoadActive can be bounded by a context.
type ContextLoader interface {
	LoadActiveContext(context.Context) ([]PersistedCredential, error)
}

// RevokePurpose revokes every live credential, in any tenant, marked with
// purpose, except the one whose id is except (empty spares none). It
// matches on the marker and the id only, never on a bearer. Returns the
// revoked ids. Stops at the first durable-revoke failure and returns the
// ids revoked so far with the error.
//
// With a Persister attached it also revokes matching keys that only the
// database knows (#3245), such as the successor the HTTP admin API mints
// when it rotates a recovery key. It scans after revoking what is in memory,
// and again until a scan finds nothing new, so a rotation that commits while
// it runs is caught. A failed scan is returned with the ids already revoked.
func (s *Store) RevokePurpose(purpose, except string) ([]string, error) {
	return s.RevokePurposeContext(context.Background(), purpose, except)
}

// RevokePurposeContext is RevokePurpose with ctx bounding the scan of the
// Persister's keys, when the Persister can take one.
func (s *Store) RevokePurposeContext(ctx context.Context, purpose, except string) ([]string, error) {
	if purpose == "" {
		return nil, errors.New("credstore: RevokePurpose needs a purpose")
	}
	revoked, p, err := s.revokePurposeInMemory(purpose, except)
	if err != nil || p == nil {
		return revoked, err
	}
	// Without the lock, so a slow database never stalls authentication.
	load := p.LoadActive
	if c, ok := p.(ContextLoader); ok {
		load = func() ([]PersistedCredential, error) { return c.LoadActiveContext(ctx) }
	}
	done := map[string]bool{}
	for {
		rows, err := load()
		if err != nil {
			return revoked, fmt.Errorf("credstore: scan for %s keys: %w", purpose, err)
		}
		found := false
		for _, row := range rows {
			c := row.Cred
			// A key in memory was handled above.
			if c.Purpose != purpose || c.ID == except || done[c.ID] || s.holds(c.ID) {
				continue
			}
			if err := p.Revoke(c.ID, c.TenantID); err != nil {
				return revoked, fmt.Errorf("credstore: persist revoke: %w", err)
			}
			done[c.ID], found = true, true
			revoked = append(revoked, c.ID)
		}
		if !found {
			return revoked, nil
		}
	}
}

// revokePurposeInMemory is RevokePurpose over the keys in memory. It also
// returns the attached Persister, nil when there is none.
func (s *Store) revokePurposeInMemory(purpose, except string) ([]string, Persister, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	var revoked []string
	for id, r := range s.byID {
		if r.state != stateActive || r.cred.Purpose != purpose || id == except {
			continue
		}
		if s.persist != nil && r.persisted {
			if err := s.persist.Revoke(id, r.cred.TenantID); err != nil {
				return revoked, s.persist, fmt.Errorf("credstore: persist revoke: %w", err)
			}
		}
		r.state = stateRevoked
		revoked = append(revoked, id)
	}
	return revoked, s.persist, nil
}

// holds reports whether id has a record in memory, live or not.
func (s *Store) holds(id string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	_, ok := s.byID[id]
	return ok
}

// List returns active credentials for a tenant. Metadata only.
func (s *Store) List(tenantID string) []Credential {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := make([]Credential, 0)
	for _, r := range s.byID {
		if r.state != stateActive || r.cred.TenantID != tenantID {
			continue
		}
		if !r.retiresAt.IsZero() && time.Now().UTC().After(r.retiresAt) {
			continue
		}
		if r.cred.expired(time.Now().UTC()) {
			continue
		}
		out = append(out, r.cred)
	}
	return out
}

// RebindUserIDForTests overrides the UserID field on the credential
// keyed by the supplied bearer plaintext. Test-only helper for slice
// 023's integration tests, which need cred.UserID to equal a real
// users(id) UUID so the policy_acknowledgments composite FK passes.
//
// In production, slice 034's OIDC-callback path sets UserID at issue
// time from the IdP's `sub` claim. Until that path is exercised in
// integration tests, this hook bridges bootstrap creds (which default
// UserID to their own credential id) to seeded users rows.
//
// Returns ErrUnknownKey if the bearer doesn't authenticate.
func (s *Store) RebindUserIDForTests(token, userID string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	r, ok := s.lookupTokenLocked(token)
	if !ok || r.state == stateRevoked {
		return ErrUnknownKey
	}
	r.cred.UserID = userID
	return nil
}

// Authenticate resolves a plaintext bearer to its credential. Updates
// LastUsedAt on success (in-memory only — the durable last_used_at column
// is a cosmetic mirror the auth hot path deliberately does not touch).
//
// A credential owned by a user, and any persisted credential, is also
// checked against the UserGate, outside the lock so a slow DB never stalls
// other lookups. A deactivated owner or a durably revoked key refuses with
// ErrUnknownKey; a gate error fails closed. The gate reads the database on
// every such request, uncached, so a revocation committed on any replica
// holds here from the next request (#1964).
func (s *Store) Authenticate(token string) (Credential, error) {
	cred, gate, persisted, err := s.authenticateLocked(token)
	if err != nil {
		return Credential{}, err
	}
	if gate == nil {
		return cred, nil
	}
	var ok bool
	var gerr error
	switch {
	case OwnedByUser(cred):
		keyID := ""
		if persisted {
			keyID = cred.ID
		}
		ok, gerr = gate.UserCanAuthenticate(cred.TenantID, cred.UserID, keyID)
	case persisted:
		ok, gerr = gate.KeyCanAuthenticate(cred.TenantID, cred.ID)
	default:
		return cred, nil
	}
	if gerr != nil {
		return Credential{}, fmt.Errorf("credstore: user gate: %w", gerr)
	}
	if !ok {
		return Credential{}, ErrUnknownKey
	}
	return cred, nil
}

func (s *Store) authenticateLocked(token string) (Credential, UserGate, bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	r, ok := s.lookupTokenLocked(token)
	if !ok || r.state == stateRevoked {
		return Credential{}, nil, false, ErrUnknownKey
	}
	if !r.retiresAt.IsZero() && time.Now().UTC().After(r.retiresAt) {
		return Credential{}, nil, false, ErrUnknownKey
	}
	if r.cred.expired(time.Now().UTC()) {
		return Credential{}, nil, false, ErrUnknownKey
	}
	r.cred.LastUsedAt = time.Now().UTC()
	return r.cred, s.gate, r.persisted, nil
}

// MinterUserID returns the users(id) uuid behind the caller c, for
// api_keys.minted_by (attribution only, never the new key's identity), or
// "" when the caller is not a user. A JWT carries "user:<uuid>"; a key
// issued by a user carries the bare uuid; a bootstrap or machine
// credential carries neither and records no minter.
func MinterUserID(c Credential) string {
	u, ok := CallerUserID(c)
	if !ok {
		return ""
	}
	return u.String()
}

// PrincipalOf names who is behind the caller c, stably across sessions:
// the bare users(id) uuid for a person, else c.UserID (an unbound key's own
// "key_..." id, "oauth_client:<id>", "bootstrap-admin"), else c.ID. It is
// what approval records as the requester and compares against (#2101).
// Never the JWT credential id when anything better exists: that is per
// token ("jwt:<jti>"), and approval reads that prefix as a pre-#1807
// session requester it cannot compare.
func PrincipalOf(c Credential) string {
	if u := MinterUserID(c); u != "" {
		return u
	}
	if c.UserID != "" {
		return c.UserID
	}
	return c.ID
}

// CallerUserID returns the users(id) behind the caller c, and false when c
// is not a user. It is the one place code turns cred.UserID into a users(id)
// (#2183); never parse cred.UserID raw (TestNoRawCredUserIDParse guards it).
//
//   - A JWT session (local login, PKCE, device grant) carries "user:<uuid>":
//     the prefix is stripped and the uuid resolves.
//   - A key issued to a user carries that user's bare uuid: it resolves.
//   - An unbound key (UserID == its own "key_..." ID), the bootstrap admin
//     ("bootstrap-admin") and a machine token ("oauth_client:<id>") are not
//     users and never resolve, even when the remainder happens to parse.
//
// authz.BuildInput keeps the raw cred.UserID. /v1/me's resolveRoles keys
// user_roles by this value for a user caller (#2216). The prefix rule itself
// lives in identity.UserID, shared with the auditor attrs resolver.
func CallerUserID(c Credential) (uuid.UUID, bool) {
	if c.UserID == "" || c.UserID == c.ID {
		return uuid.Nil, false
	}
	if strings.TrimPrefix(c.UserID, "user:") == c.ID {
		return uuid.Nil, false
	}
	return identity.UserID(c.UserID)
}

// OwnedByUser reports whether c belongs to a user: its UserID is a users(id)
// uuid rather than its own "key_..." credential id.
func OwnedByUser(c Credential) bool {
	if c.UserID == "" || c.UserID == c.ID {
		return false
	}
	_, err := uuid.Parse(c.UserID)
	return err == nil
}

// issueLocked inserts a new credential, writing through to the Persister
// when one is attached. Caller must hold s.mu.
func (s *Store) issueLocked(tenantID, scope string, kinds []string, ttl time.Duration, rotatedFrom string, isAdmin, isApprover bool, ownerRoles []string) (Credential, string, error) {
	cred, token, r, err := s.buildLocked(tenantID, scope, kinds, ttl, rotatedFrom, isAdmin, isApprover, ownerRoles)
	if err != nil {
		return Credential{}, "", err
	}
	if err := s.commitLocked(cred, r); err != nil {
		return Credential{}, "", err
	}
	return cred, token, nil
}

// commitLocked writes a built credential through to the Persister (when
// attached) and then makes it visible in the maps. Caller must hold s.mu.
func (s *Store) commitLocked(cred Credential, r *record) error {
	if s.persist != nil {
		if err := s.persist.Insert(PersistedCredential{Cred: cred, TokenHashHex: r.tokenHash}); err != nil {
			return fmt.Errorf("credstore: persist issue: %w", err)
		}
		r.persisted = true
	}
	s.byID[cred.ID] = r
	s.byTokenHash[r.tokenHash] = r
	return nil
}

// buildLocked constructs a credential + record WITHOUT inserting it into
// the maps or the Persister — callers (issueLocked, Rotate) own the commit
// so the write-through can happen before the record becomes visible.
// Caller must hold s.mu.
func (s *Store) buildLocked(tenantID, scope string, kinds []string, ttl time.Duration, rotatedFrom string, isAdmin, isApprover bool, ownerRoles []string) (Credential, string, *record, error) {
	var credID string
	if s.persist != nil {
		// Persister-issued ids round-trip through the backing table, so the
		// id a credential authenticates under today is the id it reloads
		// under after a restart.
		id, err := s.persist.NewID()
		if err != nil {
			return Credential{}, "", nil, err
		}
		credID = id
	} else {
		id, err := randomHex(16)
		if err != nil {
			return Credential{}, "", nil, err
		}
		credID = "key_" + id
	}
	token, err := randomHex(32)
	if err != nil {
		return Credential{}, "", nil, err
	}

	cred := Credential{
		ID:             credID,
		TenantID:       tenantID,
		ScopePredicate: scope,
		Kinds:          append([]string(nil), kinds...),
		TTL:            ttl,
		IssuedAt:       time.Now().UTC(),
		RotatedFrom:    rotatedFrom,
		Last4:          token[len(token)-4:],
		IsAdmin:        isAdmin,
		IsApprover:     isApprover,
		UserID:         credID,
		OwnerRoles:     append([]string(nil), ownerRoles...),
	}
	r := &record{cred: cred, tokenHash: s.hash(token), state: stateActive}
	return cred, token, r, nil
}

func hashToken(t string) string {
	sum := sha256.Sum256([]byte(t))
	return hex.EncodeToString(sum[:])
}

func randomHex(n int) (string, error) {
	b := make([]byte, n)
	if _, err := rand.Read(b); err != nil {
		return "", fmt.Errorf("credstore: random: %w", err)
	}
	return hex.EncodeToString(b), nil
}
