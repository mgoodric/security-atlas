package oscal

import (
	"crypto/ed25519"
	"encoding/hex"
	"strings"
	"testing"
)

func TestNewSignerFromHex(t *testing.T) {
	t.Parallel()
	seed := strings.Repeat("ab", ed25519.SeedSize)
	raw, _ := hex.DecodeString(seed)
	full := ed25519.NewKeyFromSeed(raw)

	// The seed (`openssl rand -hex 32`) and the full private key name the
	// same signing identity.
	for _, in := range []string{seed, hex.EncodeToString(full)} {
		s, err := NewSignerFromHex(in)
		if err != nil {
			t.Fatalf("NewSignerFromHex(%d hex chars): %v", len(in), err)
		}
		sig, err := s.SignBundle(&Bundle{Members: []BundleMember{{Filename: "a", SHA256: "b"}}})
		if err != nil {
			t.Fatalf("sign: %v", err)
		}
		if want := hex.EncodeToString(full.Public().(ed25519.PublicKey)); sig.PublicKey != want {
			t.Errorf("public key = %s, want %s", sig.PublicKey, want)
		}
	}

	// 64 bytes whose second half is not the seed's public key would sign
	// bundles that never verify (`openssl rand -hex 64`).
	for _, bad := range []string{"", "not-hex", "abcd", seed + "ab", seed + seed} {
		if _, err := NewSignerFromHex(bad); err == nil {
			t.Errorf("NewSignerFromHex(%q) succeeded, want error", bad)
		}
	}
}
