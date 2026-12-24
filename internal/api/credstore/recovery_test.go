package credstore

import (
	"errors"
	"slices"
	"testing"
	"time"
)

const recoveryTenant = "22222222-2222-2222-2222-222222222222"

// #1892: TTL is now enforced on the in-memory path too. ttl=0 still means
// no expiry, which every bootstrap, fixed-admin and CI-issued key relies on.
func TestAuthenticate_TTLZeroNeverExpires(t *testing.T) {
	s := New(0)
	cred, bearer, err := s.Issue(recoveryTenant, "", nil, 0)
	if err != nil {
		t.Fatalf("Issue: %v", err)
	}
	if !cred.ExpiresAt().IsZero() {
		t.Fatalf("ExpiresAt = %v for ttl=0; want zero", cred.ExpiresAt())
	}
	// Push IssuedAt far into the past: a ttl=0 key must still authenticate.
	s.byID[cred.ID].cred.IssuedAt = time.Now().Add(-10 * 365 * 24 * time.Hour)
	if _, err := s.Authenticate(bearer); err != nil {
		t.Fatalf("ttl=0 key stopped authenticating: %v", err)
	}
	fixed, err := s.IssueFixedAdmin(recoveryTenant, "FAKE_FIXED_TOKEN_not_a_secret")
	if err != nil {
		t.Fatalf("IssueFixedAdmin: %v", err)
	}
	s.byID[fixed.ID].cred.IssuedAt = time.Now().Add(-10 * 365 * 24 * time.Hour)
	if _, err := s.Authenticate("FAKE_FIXED_TOKEN_not_a_secret"); err != nil {
		t.Fatalf("fixed admin key stopped authenticating: %v", err)
	}
}

// #1892: a key past IssuedAt + TTL no longer authenticates or lists, the
// same moment the api_keys expires_at filter would drop it at boot.
func TestAuthenticate_ExpiredKeyRejected(t *testing.T) {
	s := New(0)
	cred, bearer, err := s.Issue(recoveryTenant, "", nil, time.Hour)
	if err != nil {
		t.Fatalf("Issue: %v", err)
	}
	if _, err := s.Authenticate(bearer); err != nil {
		t.Fatalf("fresh key: %v", err)
	}
	s.byID[cred.ID].cred.IssuedAt = time.Now().Add(-2 * time.Hour)
	if _, err := s.Authenticate(bearer); !errors.Is(err, ErrUnknownKey) {
		t.Fatalf("expired key: err = %v; want ErrUnknownKey", err)
	}
	if got := s.List(recoveryTenant); len(got) != 0 {
		t.Fatalf("List returned %d expired key(s); want 0", len(got))
	}
}

// An expired key is refused like a retired one: rotating must not give it a
// new lifetime.
func TestRotate_ExpiredKeyRejected(t *testing.T) {
	s := New(0)
	cred, _, err := s.Issue(recoveryTenant, "", nil, time.Hour)
	if err != nil {
		t.Fatalf("Issue: %v", err)
	}
	s.byID[cred.ID].cred.IssuedAt = time.Now().Add(-2 * time.Hour)
	_, bearer, _, err := s.Rotate(cred.ID)
	if !errors.Is(err, ErrUnknownKey) || bearer != "" {
		t.Fatalf("expired key: err = %v; want ErrUnknownKey and no bearer", err)
	}
	if len(s.byID) != 1 || !s.byID[cred.ID].retiresAt.IsZero() {
		t.Fatalf("refused rotate changed the store: %d keys", len(s.byID))
	}
}

func TestIssueRecoveryAdmin_MarkedExpiringAdmin(t *testing.T) {
	s := New(0)
	const issuer = "33333333-3333-3333-3333-333333333333"
	cred, bearer, err := s.IssueRecoveryAdmin(recoveryTenant, 24*time.Hour, issuer)
	if err != nil {
		t.Fatalf("IssueRecoveryAdmin: %v", err)
	}
	got, err := s.Authenticate(bearer)
	if err != nil {
		t.Fatalf("Authenticate: %v", err)
	}
	if !got.IsAdmin || got.Purpose != PurposeBootstrapRecovery || got.TTL != 24*time.Hour {
		t.Fatalf("credential = %+v; want admin, recovery purpose, 24h ttl", got)
	}
	// The minter is attribution only. The key's identity stays its own id,
	// so it never acts as the user who minted it.
	if got.MintedBy != issuer || got.UserID != got.ID {
		t.Fatalf("MintedBy=%q UserID=%q; want MintedBy=%s and UserID=%s (own id)", got.MintedBy, got.UserID, issuer, got.ID)
	}
	if cred.ExpiresAt().IsZero() {
		t.Fatalf("recovery key has no expiry")
	}

	// No minter: nothing recorded, identity is still the credential id.
	cred2, _, err := s.IssueRecoveryAdmin(recoveryTenant, time.Hour, "")
	if err != nil {
		t.Fatalf("IssueRecoveryAdmin: %v", err)
	}
	if cred2.UserID != cred2.ID || cred2.MintedBy != "" {
		t.Fatalf("UserID=%q MintedBy=%q; want the credential id and no minter", cred2.UserID, cred2.MintedBy)
	}
}

func TestIssueRecoveryAdmin_RefusesNonExpiring(t *testing.T) {
	s := New(0)
	for _, ttl := range []time.Duration{0, -time.Second} {
		if _, _, err := s.IssueRecoveryAdmin(recoveryTenant, ttl, ""); err == nil {
			t.Fatalf("ttl=%v: want an error", ttl)
		}
	}
	if got := s.List(recoveryTenant); len(got) != 0 {
		t.Fatalf("refused issue left %d credential(s)", len(got))
	}
}

// #1892: RevokePurpose touches only marked keys, spares the excepted id,
// and never touches the fixed (env) admin key or an ordinary admin key.
func TestRevokePurpose_OnlyMarkedKeys(t *testing.T) {
	s := New(0)
	const fixedToken = "FAKE_ENV_BOOTSTRAP_not_a_secret"
	if _, err := s.IssueFixedAdmin(recoveryTenant, fixedToken); err != nil {
		t.Fatalf("IssueFixedAdmin: %v", err)
	}
	_, adminBearer, _ := s.IssueAdmin(recoveryTenant, 0)
	old, oldBearer, _ := s.IssueRecoveryAdmin(recoveryTenant, time.Hour, "")
	other, otherBearer, _ := s.IssueRecoveryAdmin("44444444-4444-4444-4444-444444444444", time.Hour, "")
	keep, keepBearer, _ := s.IssueRecoveryAdmin(recoveryTenant, time.Hour, "")

	revoked, err := s.RevokePurpose(PurposeBootstrapRecovery, keep.ID)
	if err != nil {
		t.Fatalf("RevokePurpose: %v", err)
	}
	if len(revoked) != 2 {
		t.Fatalf("revoked %v; want %s and %s", revoked, old.ID, other.ID)
	}
	for _, b := range []string{oldBearer, otherBearer} {
		if _, err := s.Authenticate(b); !errors.Is(err, ErrUnknownKey) {
			t.Fatalf("earlier recovery key still authenticates: %v", err)
		}
	}
	for name, b := range map[string]string{"fixed env key": fixedToken, "ordinary admin": adminBearer, "excepted recovery key": keepBearer} {
		if _, err := s.Authenticate(b); err != nil {
			t.Fatalf("%s was revoked: %v", name, err)
		}
	}
	if _, err := s.RevokePurpose("", ""); err == nil {
		t.Fatalf("RevokePurpose with empty purpose: want an error")
	}
}

// A rotated recovery key keeps its marker, so rotating cannot launder it
// out of reach of the next reset or sign-in.
func TestRotate_RecoveryKeyKeepsPurpose(t *testing.T) {
	s := New(time.Hour)
	pred, _, _ := s.IssueRecoveryAdmin(recoveryTenant, time.Hour, "")
	succ, succBearer, _, err := s.Rotate(pred.ID)
	if err != nil {
		t.Fatalf("Rotate: %v", err)
	}
	if succ.Purpose != PurposeBootstrapRecovery {
		t.Fatalf("successor Purpose = %q; want the recovery marker", succ.Purpose)
	}
	if _, err := s.RevokePurpose(PurposeBootstrapRecovery, ""); err != nil {
		t.Fatalf("RevokePurpose: %v", err)
	}
	if _, err := s.Authenticate(succBearer); !errors.Is(err, ErrUnknownKey) {
		t.Fatalf("rotated recovery key survived RevokePurpose: %v", err)
	}
}

// #3245: a marked key only the persister holds (rotated through the HTTP
// admin API) is revoked too, and a failed scan still revokes memory.
func TestRevokePurpose_ReachesPersisterOnlyKeys(t *testing.T) {
	t.Parallel()
	s := New(time.Minute)
	p := newFakePersister()
	attach(t, s, p)
	mem, _, err := s.IssueRecoveryAdmin("t1", time.Hour, "")
	if err != nil {
		t.Fatal(err)
	}
	row := func(id, purpose string) PersistedCredential {
		return PersistedCredential{
			Cred:         Credential{ID: id, TenantID: "t2", Purpose: purpose, IssuedAt: time.Now().UTC()},
			TokenHashHex: "hash-" + id,
		}
	}
	for _, rec := range []PersistedCredential{
		row("key_db", PurposeBootstrapRecovery),
		row("key_spared", PurposeBootstrapRecovery),
		row("key_ordinary", ""),
	} {
		if err := p.Insert(rec); err != nil {
			t.Fatal(err)
		}
	}

	got, err := s.RevokePurpose(PurposeBootstrapRecovery, "key_spared")
	if err != nil {
		t.Fatalf("RevokePurpose: %v", err)
	}
	slices.Sort(got)
	want := []string{mem.ID, "key_db"}
	slices.Sort(want)
	if !slices.Equal(got, want) {
		t.Fatalf("revoked = %v; want %v", got, want)
	}

	s2 := New(time.Minute)
	broken := &loadFailingPersister{fakePersister: newFakePersister()}
	attach(t, s2, broken)
	mem2, _, err := s2.IssueRecoveryAdmin("t1", time.Hour, "")
	if err != nil {
		t.Fatal(err)
	}
	broken.fail = true
	got, err = s2.RevokePurpose(PurposeBootstrapRecovery, "")
	if err == nil || !slices.Equal(got, []string{mem2.ID}) {
		t.Fatalf("scan failure: revoked = %v err = %v; want %s and an error", got, err, mem2.ID)
	}
}

type loadFailingPersister struct {
	*fakePersister
	fail bool
}

func (p *loadFailingPersister) LoadActive() ([]PersistedCredential, error) {
	if p.fail {
		return nil, errors.New("database down")
	}
	return p.fakePersister.LoadActive()
}

// #3245: a rotate that commits while RevokePurpose runs leaves a successor
// the first scan cannot have seen. It is revoked too, for a key held in
// memory and for one only the persister holds.
func TestRevokePurpose_CatchesRotationCommittedMidRevoke(t *testing.T) {
	t.Parallel()
	s := New(time.Minute)
	p := &rotatingPersister{fakePersister: newFakePersister(), successorOf: map[string]string{}}
	attach(t, s, p)
	mem, _, err := s.IssueRecoveryAdmin("t1", time.Hour, "")
	if err != nil {
		t.Fatal(err)
	}
	row := func(id string) PersistedCredential {
		return PersistedCredential{
			Cred:         Credential{ID: id, TenantID: "t1", Purpose: PurposeBootstrapRecovery, IssuedAt: time.Now().UTC()},
			TokenHashHex: "hash-" + id,
		}
	}
	if err := p.Insert(row("key_db")); err != nil {
		t.Fatal(err)
	}
	p.successorOf[mem.ID] = "key_mem_successor"
	p.successorOf["key_db"] = "key_db_successor"
	p.row = row

	got, err := s.RevokePurpose(PurposeBootstrapRecovery, "")
	if err != nil {
		t.Fatalf("RevokePurpose: %v", err)
	}
	slices.Sort(got)
	want := []string{mem.ID, "key_db", "key_db_successor", "key_mem_successor"}
	slices.Sort(want)
	if !slices.Equal(got, want) {
		t.Fatalf("revoked = %v; want %v", got, want)
	}
}

// rotatingPersister commits a rotation of a key just before revoking it.
type rotatingPersister struct {
	*fakePersister
	successorOf map[string]string
	row         func(id string) PersistedCredential
}

func (p *rotatingPersister) Revoke(id, tenantID string) error {
	if next, ok := p.successorOf[id]; ok {
		if err := p.Insert(p.row(next)); err != nil {
			return err
		}
	}
	return p.fakePersister.Revoke(id, tenantID)
}
