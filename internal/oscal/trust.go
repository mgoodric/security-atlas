package oscal

import (
	"context"
	"errors"
	"fmt"
	"strings"
)

// Trust is what the person verifying a bundle knows from somewhere other than
// the bundle. Everything in a bundle, the key reference and the signer's name
// included, was written by whoever made it.
type Trust struct {
	// Key, Identity and Issuer are the expected signer. A set one is
	// enforced: a bundle that does not name it, or whose signing mode has no
	// such thing, is refused. Key is a cosign KMS reference, or the hex
	// public key of an embedded-ed25519 bundle.
	Key      string
	Identity string
	Issuer   string
	// RekorURL is the Rekor address the person or their configuration names.
	RekorURL string
	// AllowBundleAddress lets cosign contact the Rekor address only the
	// bundle names.
	AllowBundleAddress bool
}

// NamesSigner reports whether t says enough to know who signed: a key, or
// both halves of a certificate name.
func (t Trust) NamesSigner() bool {
	return t.Key != "" || (t.Identity != "" && t.Issuer != "")
}

var (
	// ErrUnexpectedSigner is a bundle that is not signed as expected.
	ErrUnexpectedSigner = errors.New("oscal: the bundle is not signed by the expected signer")
	// ErrBundleAddress is a bundle that would make cosign contact an address
	// nobody but the bundle names.
	ErrBundleAddress = errors.New("oscal: refusing to contact an address that only the bundle names")
	// ErrKeyRequired is a cosign-kms bundle and no expected key. Its key
	// reference picks which server, account and key the caller's cloud
	// credentials are used on.
	ErrKeyRequired = errors.New("oscal: a cosign-kms bundle needs --key with the operator's KMS reference")
)

// VerifyBundleTrusted is VerifyBundleWithCosign for a bundle from someone
// else: it refuses one that does not match trust before cosign runs.
func VerifyBundleTrusted(ctx context.Context, b *Bundle, verifier CosignVerifier, trust Trust) error {
	if err := trust.check(b.Signature); err != nil {
		return err
	}
	return VerifyBundleWithCosign(ctx, b, verifier)
}

func (t Trust) check(sig Signature) error {
	mode := ResolveMode(sig.Mode)
	if t.Key != "" {
		var matches bool
		switch mode {
		case ModeCosignKMS:
			matches = sig.KeyRef == t.Key
		case ModeEmbeddedEd25519:
			matches = strings.EqualFold(sig.PublicKey, t.Key)
		}
		if !matches {
			return fmt.Errorf("%w: a key is expected (%q), and this bundle has mode=%q key_ref=%q public_key=%q",
				ErrUnexpectedSigner, t.Key, mode, sig.KeyRef, sig.PublicKey)
		}
	}
	if t.Identity != "" || t.Issuer != "" {
		att := sig.Keyless
		if mode != ModeCosignKeyless || att == nil {
			return fmt.Errorf("%w: a certificate identity or issuer is expected, and a %q bundle has neither", ErrUnexpectedSigner, mode)
		}
		if t.Identity != "" && att.CertificateIdentity != t.Identity {
			return fmt.Errorf("%w: certificate_identity is %q", ErrUnexpectedSigner, att.CertificateIdentity)
		}
		if t.Issuer != "" && att.CertificateOIDCIssuer != t.Issuer {
			return fmt.Errorf("%w: certificate_oidc_issuer is %q", ErrUnexpectedSigner, att.CertificateOIDCIssuer)
		}
	}
	switch {
	case mode == ModeCosignKMS && t.Key == "":
		return fmt.Errorf("%w: key_ref %q", ErrKeyRequired, sig.KeyRef)
	case mode == ModeCosignKeyless && !t.AllowBundleAddress && sig.Keyless != nil && sig.Keyless.RekorURL != t.RekorURL:
		return fmt.Errorf("%w: rekor_url %q", ErrBundleAddress, sig.Keyless.RekorURL)
	}
	return nil
}
