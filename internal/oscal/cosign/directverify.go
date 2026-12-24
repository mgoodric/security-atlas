package cosign

// The direct signature check (#3420). `cosign verify-blob --bundle` tries one
// hash per key: SHA-256, -384 or -512 by ECDSA curve, SHA-256 for RSA (before
// v3.1.7, SHA-256 for every public key file). A
// detached signature made with another hash (older cosign let the key service
// choose) is checked here against the public key instead.

import (
	"context"
	"crypto"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rsa"
	_ "crypto/sha256" // SHA-256 for crypto.Hash.New
	_ "crypto/sha512" // SHA-384 and SHA-512
	"crypto/x509"
	"encoding/base64"
	"encoding/pem"
	"errors"
	"fmt"
	"os"
	"strings"
)

// minRSABits is the smallest RSA key the direct check accepts.
const minRSABits = 2048

// WithDirectCheckNotice registers a callback for a verification that passed by
// the direct check and not by cosign. It gets the hash, such as "sha384".
func WithDirectCheckNotice(fn func(hash string)) Option {
	return func(c *Client) { c.onDirect = fn }
}

// verifyAgainstPublicKey is what follows cosign's refusal of a key reference.
// It exports the public key from that same reference and asks cosign again,
// because a key service may try another hash than the key type does. Only then
// does it check directly, and only the hashes cosign cannot.
func (c *Client) verifyAgainstPublicKey(ctx context.Context, keyRef string, files verifyFiles, blob, signature []byte, refused error) error {
	pub, stderr, runErr := c.runOnce(ctx, nil, "public-key", "--key", keyRef)
	if err := classifyRunErr(ctx, ErrVerifyFailed, runErr, stderr); err != nil {
		return errors.Join(refused, fmt.Errorf("export the public key: %w", err))
	}
	if err := os.WriteFile(files.publicKey, pub, 0o600); err != nil {
		return errors.Join(refused, fmt.Errorf("%w: write public key: %v", ErrVerifyFailed, err))
	}
	legacy, err := c.verifyBundle(ctx, files.publicKey, files)
	if err == nil {
		return nil
	}
	if !errors.Is(err, ErrVerifyFailed) {
		return err
	}
	hash, ok := directCheck(pub, blob, signature, legacy)
	if !ok {
		return errors.Join(refused, err)
	}
	if c.onDirect != nil {
		c.onDirect(hash)
	}
	return nil
}

// directCheck verifies a base64 detached signature over message with a PEM
// public key, using only the hashes cosign does not try for that key (legacy:
// a cosign that tries SHA-256 for any public key file): ECDSA on
// P-256, P-384 or P-521 (ASN.1), and RSA of 2048 bits or more (PKCS #1 v1.5,
// the padding cosign uses for keys). It reports the hash that verified.
func directCheck(publicKeyPEM, message, signature []byte, legacy bool) (string, bool) {
	block, _ := pem.Decode(publicKeyPEM)
	if block == nil {
		return "", false
	}
	pub, err := x509.ParsePKIXPublicKey(block.Bytes)
	if err != nil {
		return "", false
	}
	sig, err := base64.StdEncoding.DecodeString(strings.TrimSpace(string(signature)))
	if err != nil {
		return "", false
	}

	var cosignHash crypto.Hash
	var verify func(crypto.Hash, []byte) bool
	switch k := pub.(type) {
	case *ecdsa.PublicKey:
		switch k.Curve {
		case elliptic.P256():
			cosignHash = crypto.SHA256
		case elliptic.P384():
			cosignHash = crypto.SHA384
		case elliptic.P521():
			cosignHash = crypto.SHA512
		default:
			return "", false
		}
		verify = func(_ crypto.Hash, digest []byte) bool { return ecdsa.VerifyASN1(k, digest, sig) }
	case *rsa.PublicKey:
		if k.N.BitLen() < minRSABits {
			return "", false
		}
		cosignHash = crypto.SHA256
		verify = func(h crypto.Hash, digest []byte) bool { return rsa.VerifyPKCS1v15(k, h, digest, sig) == nil }
	default:
		return "", false
	}
	if legacy {
		cosignHash = crypto.SHA256
	}

	for _, h := range []struct {
		hash crypto.Hash
		name string
	}{{crypto.SHA256, "sha256"}, {crypto.SHA384, "sha384"}, {crypto.SHA512, "sha512"}} {
		if h.hash == cosignHash {
			continue
		}
		d := h.hash.New()
		d.Write(message)
		if verify(h.hash, d.Sum(nil)) {
			return h.name, true
		}
	}
	return "", false
}
