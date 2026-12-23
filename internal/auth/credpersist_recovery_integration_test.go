//go:build integration

// #1892: the bootstrap-recovery marker and minter survive a restart, so a
// reset or sign-in after a restart still finds and revokes the recovery
// key by marker and id. The minter lands in api_keys.minted_by, never in
// issued_by, so the key never takes on the minter's identity. Reuses the
// pools and hasher from TestMain in integration_test.go.
package auth_test

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/mgoodric/security-atlas/internal/api/credstore"
	"github.com/mgoodric/security-atlas/internal/auth/apikeystore"
	"github.com/mgoodric/security-atlas/internal/dbtest"
)

// bootStore is one simulated process: a fresh credstore rehydrated from
// api_keys.
func bootStore(t *testing.T) *credstore.Store {
	t.Helper()
	if adminPool == nil {
		t.Skip("DATABASE_URL not set; the load-at-boot scan needs the BYPASSRLS pool")
	}
	s := credstore.New(time.Hour)
	if _, err := s.AttachPersistence(apikeystore.NewPersister(appPool, adminPool, testHasher)); err != nil {
		t.Fatalf("AttachPersistence: %v", err)
	}
	return s
}

func TestCredPersist_RecoveryMarkerSurvivesRestart(t *testing.T) {
	tenant := uuid.New().String()
	issuer := uuid.New().String()

	atlas1 := bootStore(t)
	minted, bearer, err := atlas1.IssueRecoveryAdmin(tenant, 24*time.Hour, issuer)
	if err != nil {
		t.Fatalf("IssueRecoveryAdmin: %v", err)
	}
	_, ordinaryBearer, err := atlas1.IssueAdmin(tenant, 0)
	if err != nil {
		t.Fatalf("IssueAdmin: %v", err)
	}

	// The row: minted_by holds the minter, issued_by (the key's owner, read
	// as identity elsewhere) stays NULL.
	var issuedByNull bool
	var mintedBy string
	if err := adminPool.QueryRow(context.Background(),
		`SELECT issued_by IS NULL, coalesce(minted_by::text, '') FROM api_keys WHERE id = $1`,
		strings.TrimPrefix(minted.ID, "key_"),
	).Scan(&issuedByNull, &mintedBy); err != nil {
		t.Fatalf("read api_keys row: %v", err)
	}
	if !issuedByNull || mintedBy != issuer {
		t.Fatalf("issued_by NULL=%v minted_by=%q; want NULL and %s", issuedByNull, mintedBy, issuer)
	}

	// Restart: the marker, minter and TTL come back from api_keys, and the
	// key's identity is still its own id.
	atlas2 := bootStore(t)
	got, err := atlas2.Authenticate(bearer)
	if err != nil {
		t.Fatalf("recovery key after restart: %v", err)
	}
	if got.ID != minted.ID || got.Purpose != credstore.PurposeBootstrapRecovery ||
		got.MintedBy != issuer || got.UserID != minted.ID || got.TTL != 24*time.Hour || !got.IsAdmin {
		t.Fatalf("reloaded credential = %+v; want id %s, recovery marker, minter %s, UserID = own id, 24h, admin",
			got, minted.ID, issuer)
	}

	// The next reset (or sign-in) after the restart revokes it by marker.
	revoked, err := atlas2.RevokePurpose(credstore.PurposeBootstrapRecovery, "")
	if err != nil {
		t.Fatalf("RevokePurpose: %v", err)
	}
	found := false
	for _, id := range revoked {
		if id == minted.ID {
			found = true
		}
	}
	if !found {
		t.Fatalf("RevokePurpose after restart revoked %v; want it to include %s", revoked, minted.ID)
	}

	// The revoke is durable, and the ordinary key was not touched.
	atlas3 := bootStore(t)
	if _, err := atlas3.Authenticate(bearer); !errors.Is(err, credstore.ErrUnknownKey) {
		t.Fatalf("revoked recovery key after second restart: err = %v; want ErrUnknownKey", err)
	}
	if _, err := atlas3.Authenticate(ordinaryBearer); err != nil {
		t.Fatalf("ordinary admin key revoked: %v", err)
	}
}

// #3245: a recovery key rotated through the HTTP admin API has a successor
// only api_keys knows. RevokePurpose must revoke it too: it is an admin key.
func TestCredPersist_RevokePurposeReachesKeyRotatedOutsideCredstore(t *testing.T) {
	tenant := uuid.New().String()
	atlas := bootStore(t)
	minted, _, err := atlas.IssueRecoveryAdmin(tenant, 24*time.Hour, "")
	if err != nil {
		t.Fatalf("IssueRecoveryAdmin: %v", err)
	}
	keys := apikeystore.NewStore(appPool, adminPool, testHasher, time.Hour)
	predID := uuid.MustParse(strings.TrimPrefix(minted.ID, "key_"))
	successor, succBearer, _, err := keys.Rotate(dbtest.WithTenantCtx(t, tenant), tenant, predID, apikeystore.Actor{})
	if err != nil {
		t.Fatalf("Rotate: %v", err)
	}

	revoked, err := atlas.RevokePurpose(credstore.PurposeBootstrapRecovery, "")
	if err != nil {
		t.Fatalf("RevokePurpose: %v", err)
	}
	for _, id := range []string{minted.ID, successor.ID} {
		if n := countID(revoked, id); n != 1 {
			t.Errorf("revoked names %s %d times in %v; want once", id, n, revoked)
		}
	}
	if _, err := keys.Authenticate(context.Background(), succBearer); !errors.Is(err, apikeystore.ErrUnknownKey) {
		t.Fatalf("rotated recovery key after RevokePurpose: err = %v; want ErrUnknownKey", err)
	}
}

func countID(ids []string, id string) int {
	n := 0
	for _, got := range ids {
		if got == id {
			n++
		}
	}
	return n
}
