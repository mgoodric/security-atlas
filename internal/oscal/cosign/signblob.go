package cosign

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
)

// SignBlob signs the given blob with the KMS-held key referenced by
// kmsRef, returning the base64 detached signature. The blob is fed to cosign
// on stdin; nothing untrusted is interpolated into the argv.
//
// The argv is fixed and operator-controlled end to end:
//
//		cosign signing-config create --out <config>
//		cosign sign-blob --key <kmsRef> --yes \
//		    --signing-config <config> --bundle <bundle> -
//
//	  - <config> names no service, so cosign v3.1.7 fetches nothing and uploads to no
//	    transparency log (P0-413-1: no Fulcio, Rekor or OIDC identity).
//	  - <bundle> is where cosign writes the signature. Only the detached
//	    signature is kept, so the export manifest's format is unchanged.
//	  - the trailing "-": read the blob from stdin.
func (c *Client) SignBlob(ctx context.Context, kmsRef string, blob []byte) ([]byte, error) {
	if err := validateKMSRef(kmsRef); err != nil {
		return nil, err
	}
	if len(blob) == 0 {
		return nil, fmt.Errorf("%w: refusing to sign an empty blob", ErrBadConfig)
	}

	ctx, cancel := context.WithTimeout(ctx, c.timeout)
	defer cancel()

	dir, err := os.MkdirTemp("", "atlas-oscal-sign-*")
	if err != nil {
		return nil, fmt.Errorf("%w: create temp directory: %v", ErrSignFailed, err)
	}
	defer func() { _ = os.RemoveAll(dir) }()
	if err := c.checkSignVersion(ctx); err != nil {
		return nil, err
	}
	config, bundlePath := filepath.Join(dir, "signing-config.json"), filepath.Join(dir, "bundle.json")

	for _, step := range []struct {
		stdin []byte
		args  []string
	}{
		{nil, []string{"signing-config", "create", "--out", config}},
		{blob, []string{"sign-blob", "--key", kmsRef, "--yes", "--signing-config", config, "--bundle", bundlePath, "-"}},
	} {
		_, stderr, runErr := c.run.run(ctx, c.bin, c.buildEnv(os.Getenv), step.stdin, step.args...)
		if wrapped := classifyRunErr(ctx, ErrSignFailed, runErr, stderr); wrapped != nil {
			return nil, c.keyHint(ctx, kmsRef, wrapped)
		}
	}
	signed, err := readSignedBundle(bundlePath)
	if err != nil {
		return nil, err
	}
	return []byte(signed.MessageSignature.Signature), nil
}

// signedBundle is the part of a Sigstore bundle that sign-blob writes and this
// package reads. Byte fields are base64.
type signedBundle struct {
	MessageSignature struct {
		Signature string `json:"signature"`
	} `json:"messageSignature"`
	VerificationMaterial struct {
		Certificate struct {
			RawBytes []byte `json:"rawBytes"`
		} `json:"certificate"`
		TlogEntries []struct {
			LogIndex string `json:"logIndex"`
		} `json:"tlogEntries"`
	} `json:"verificationMaterial"`
}

func readSignedBundle(path string) (signedBundle, error) {
	var b signedBundle
	raw, err := os.ReadFile(path) //nolint:gosec // path is inside a private temp directory we created
	if err == nil {
		err = json.Unmarshal(raw, &b)
	}
	if err != nil {
		return b, fmt.Errorf("%w: cosign wrote no readable bundle: %v", ErrSignFailed, err)
	}
	if b.MessageSignature.Signature == "" {
		return b, fmt.Errorf("%w: cosign produced an empty signature", ErrSignFailed)
	}
	return b, nil
}

// verifyFiles are the files of one verification, in a private directory.
type verifyFiles struct {
	blob, signature, bundle, publicKey string
}

// newVerifyFiles writes blob and signature for cosign, which takes paths.
func newVerifyFiles(blob, signature []byte) (verifyFiles, func(), error) {
	dir, err := os.MkdirTemp("", "atlas-oscal-verify-*")
	if err != nil {
		return verifyFiles{}, func() {}, fmt.Errorf("%w: create temp directory: %v", ErrVerifyFailed, err)
	}
	cleanup := func() { _ = os.RemoveAll(dir) }
	f := verifyFiles{
		blob:      filepath.Join(dir, "blob"),
		signature: filepath.Join(dir, "signature"),
		bundle:    filepath.Join(dir, "bundle.json"),
		publicKey: filepath.Join(dir, "key.pub"),
	}
	if err := errors.Join(os.WriteFile(f.blob, blob, 0o600), os.WriteFile(f.signature, signature, 0o600)); err != nil {
		cleanup()
		return verifyFiles{}, func() {}, fmt.Errorf("%w: write temp files: %v", ErrVerifyFailed, err)
	}
	return f, cleanup, nil
}

// VerifyBlob verifies a detached signature over blob using the cosign KMS
// key reference. Returns nil iff the signature is valid.
//
// argv (fixed, server-controlled):
//
//	cosign bundle create --artifact <blob> --signature <sig> \
//	    --key <keyRef> --ignore-tlog --out <bundle>
//	cosign verify-blob --key <keyRef> --bundle <bundle> \
//	    --rekor-threshold=0 <blob>
//
// (--insecure-ignore-tlog=true instead on a cosign that has no such flag.)
//
// --ignore-tlog and --rekor-threshold=0: these signatures are never uploaded to
// a transparency log (P0-413-1), so there is no entry to require.
//
// A detached signature does not record its hash, and cosign tries only one. If
// it refuses, verifyAgainstPublicKey tries the others.
//
// Each cosign run gets the Client's timeout, so a slow KMS is not charged for
// the runs before; four runs that reach the key at most. A timeout ends the
// verification.
func (c *Client) VerifyBlob(ctx context.Context, keyRef string, blob, signature []byte) error {
	if err := validateKMSRef(keyRef); err != nil {
		return err
	}
	if len(blob) == 0 {
		return fmt.Errorf("%w: refusing to verify against an empty blob", ErrBadConfig)
	}
	if len(signature) == 0 {
		return fmt.Errorf("%w: empty signature", ErrVerifyFailed)
	}

	files, cleanup, err := newVerifyFiles(blob, signature)
	if err != nil {
		return err
	}
	defer cleanup()

	_, stderr, runErr := c.runOnce(ctx, nil, "bundle", "create", "--artifact", files.blob,
		"--signature", files.signature, "--key", keyRef, "--ignore-tlog", "--out", files.bundle)
	if err := classifyRunErr(ctx, ErrVerifyFailed, runErr, stderr); err != nil {
		return err
	}
	_, err = c.verifyBundle(ctx, keyRef, files)
	if err == nil || !errors.Is(err, ErrVerifyFailed) {
		return err
	}
	return c.verifyAgainstPublicKey(ctx, keyRef, files, blob, signature, err)
}

// verifyBundle verifies the bundle against key. A cosign older than v3.1.7,
// which the runbook allows for verifying old bundles, has no --rekor-threshold and is run again
// with the flag it has; legacy reports that. Such a cosign tries SHA-256 only
// for a public key file; for a KMS reference the provider picks the hash.
// The second run can go when no Azure RSA bundle signed with cosign v3.1.3 or
// older needs verifying with v3.0.6.
func (c *Client) verifyBundle(ctx context.Context, key string, files verifyFiles) (legacy bool, err error) {
	verify := func(tlog string) ([]byte, error) {
		_, stderr, runErr := c.runOnce(ctx, nil, "verify-blob", "--key", key,
			"--bundle", files.bundle, tlog, files.blob)
		return stderr, runErr
	}
	stderr, runErr := verify("--rekor-threshold=0")
	if runErr != nil && bytes.Contains(stderr, []byte("unknown flag: --rekor-threshold")) {
		legacy = true
		stderr, runErr = verify("--insecure-ignore-tlog=true")
	}
	return legacy, classifyRunErr(ctx, ErrVerifyFailed, runErr, stderr)
}

// runOnce is one cosign run under its own timeout. A run that outlives it
// reports context.DeadlineExceeded, which classifyRunErr maps to ErrTimeout.
func (c *Client) runOnce(ctx context.Context, stdin []byte, args ...string) ([]byte, []byte, error) {
	ctx, cancel := context.WithTimeout(ctx, c.timeout)
	defer cancel()
	stdout, stderr, err := c.run.run(ctx, c.bin, c.buildEnv(os.Getenv), stdin, args...)
	if err != nil && ctx.Err() == context.DeadlineExceeded {
		err = errors.Join(err, context.DeadlineExceeded)
	}
	return stdout, stderr, err
}

// CheckKMSRef validates the KMS reference and probes whether cosign can
// reach/use it, used by the CLI `config-check`. It runs a real cosign
// sign over a tiny probe blob — the cheapest operation that exercises the
// full KMS credential + permission path without writing anything durable.
// A nil return means "cosign is present and the configured KMS key is
// usable for signing right now". Offline-well-formedness failures return
// ErrBadConfig without spawning cosign.
func (c *Client) CheckKMSRef(ctx context.Context, kmsRef string) error {
	if err := validateKMSRef(kmsRef); err != nil {
		return err
	}
	if !c.Available() {
		return ErrCosignNotFound
	}
	// Sign a fixed probe blob; success proves credentials + key-use
	// permission. The signature is discarded.
	_, err := c.SignBlob(ctx, kmsRef, []byte("atlas-oscal-config-check-probe"))
	if err != nil {
		return fmt.Errorf("KMS key %q is configured but not usable: %w", kmsRef, err)
	}
	return nil
}
