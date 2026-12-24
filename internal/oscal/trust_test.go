package oscal

import (
	"context"
	"encoding/hex"
	"errors"
	"testing"
)

// spyVerifier accepts every signature and counts how often it was asked, so a
// refusal that still reached cosign shows.
type spyVerifier struct{ calls int }

func (s *spyVerifier) VerifyBlob(context.Context, string, []byte, []byte) error {
	s.calls++
	return nil
}

func (s *spyVerifier) VerifyBlobKeyless(context.Context, KeylessVerifyRequest) error {
	s.calls++
	return nil
}

func trustBundle(sig Signature) *Bundle {
	b := &Bundle{Members: []BundleMember{{Filename: "ssp.json", JSON: []byte(`{}`)}}}
	d := bundleDigest(b)
	sig.Digest = hex.EncodeToString(d[:])
	b.Signature = sig
	return b
}

func kmsBundle(ref string) *Bundle {
	return trustBundle(Signature{Mode: ModeCosignKMS, Algorithm: "cosign-kms", KeyRef: ref, Signature: "c2ln"})
}

func keylessBundle(identity, issuer, rekor string) *Bundle {
	return trustBundle(Signature{
		Mode: ModeCosignKeyless, Algorithm: "cosign-keyless", Signature: "c2ln",
		Keyless: &KeylessAttestation{
			Certificate: "pem", CertificateIdentity: identity,
			CertificateOIDCIssuer: issuer, RekorURL: rekor,
		},
	})
}

func TestVerifyBundleTrusted(t *testing.T) {
	t.Parallel()
	const (
		alias  = "awskms:///alias/atlas-oscal"
		hosted = "awskms://kms.example.invalid/alias/atlas-oscal"
		rekor  = "https://rekor.example.invalid"
		id     = "client:oscal-signer"
		iss    = "https://atlas.example.invalid"
	)
	keyless := keylessBundle(id, iss, rekor)
	signer, err := NewEphemeralSigner()
	if err != nil {
		t.Fatal(err)
	}
	embedded := &Bundle{Members: []BundleMember{{Filename: "ssp.json", JSON: []byte(`{}`)}}}
	if embedded.Signature, err = signer.SignBundle(embedded); err != nil {
		t.Fatal(err)
	}
	pub := embedded.Signature.PublicKey

	for name, tc := range map[string]struct {
		b     *Bundle
		trust Trust
		want  error
	}{
		"nothing expected, kms":                   {kmsBundle(alias), Trust{}, ErrKeyRequired},
		"nothing expected, kms, address allowed":  {kmsBundle(hosted), Trust{AllowBundleAddress: true}, ErrKeyRequired},
		"nothing expected, embedded":              {embedded, Trust{}, nil},
		"expected key":                            {kmsBundle(alias), Trust{Key: alias}, nil},
		"expected key with a host":                {kmsBundle(hosted), Trust{Key: hosted}, nil},
		"another key":                             {kmsBundle(alias), Trust{Key: alias + "-other"}, ErrUnexpectedSigner},
		"expected public key":                     {embedded, Trust{Key: pub}, nil},
		"another public key":                      {embedded, Trust{Key: "00" + pub[2:]}, ErrUnexpectedSigner},
		"key expected, keyless bundle":            {keyless, Trust{Key: alias, RekorURL: rekor}, ErrUnexpectedSigner},
		"identity expected, embedded bundle":      {embedded, Trust{Identity: id}, ErrUnexpectedSigner},
		"issuer expected, kms bundle":             {kmsBundle(alias), Trust{Issuer: iss}, ErrUnexpectedSigner},
		"expected identity and issuer":            {keyless, Trust{Identity: id, Issuer: iss, RekorURL: rekor}, nil},
		"another identity":                        {keyless, Trust{Identity: "x", RekorURL: rekor}, ErrUnexpectedSigner},
		"another issuer":                          {keyless, Trust{Issuer: "x", RekorURL: rekor}, ErrUnexpectedSigner},
		"rekor only the bundle names":             {keyless, Trust{}, ErrBundleAddress},
		"rekor with a trailing slash":             {keyless, Trust{RekorURL: rekor + "/"}, ErrBundleAddress},
		"rekor the person or configuration names": {keyless, Trust{RekorURL: rekor}, nil},
		"rekor allowed":                           {keyless, Trust{AllowBundleAddress: true}, nil},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			spy := &spyVerifier{}
			err := VerifyBundleTrusted(context.Background(), tc.b, spy, tc.trust)
			if !errors.Is(err, tc.want) {
				t.Fatalf("err = %v, want %v", err, tc.want)
			}
			if err != nil && spy.calls != 0 {
				t.Errorf("cosign ran %d times on a refused bundle", spy.calls)
			}
		})
	}
}

func TestTrustNamesSigner(t *testing.T) {
	t.Parallel()
	for trust, want := range map[Trust]bool{
		{}:                            false,
		{Key: "k"}:                    true,
		{Identity: "i"}:               false,
		{Issuer: "o"}:                 false,
		{Identity: "i", Issuer: "o"}:  true,
		{AllowBundleAddress: true}:    false,
		{RekorURL: "https://r.local"}: false,
	} {
		if got := trust.NamesSigner(); got != want {
			t.Errorf("%+v.NamesSigner() = %v, want %v", trust, got, want)
		}
	}
}
