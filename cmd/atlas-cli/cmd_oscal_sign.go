// Slice 413 — `oscal sign | verify | config-check` subcommands.
//
// These operate on an on-disk OSCAL export bundle directory (manifest.json
// + member files) plus the deployment's signing-mode configuration. They
// are the operator/auditor-facing surface for the three ADR-0010 signing
// modes (embedded-ed25519, cosign-kms, and the opt-in cosign-keyless):
//
//   - sign         (re)signs a bundle with the configured mode.
//   - verify       verifies a bundle, dispatching on the manifest's mode
//     (embedded-ed25519 in-process; cosign-kms and
//     cosign-keyless via cosign verify-blob).
//     Backward-compatible: a pre-413 manifest with no mode
//     field verifies as embedded.
//   - config-check reports the resolved signing mode and whether its
//     prerequisites are met (cosign present; KMS key usable;
//     keyless identity token set).
package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"regexp"
	"strconv"
	"strings"
	"time"
	"unicode"

	"github.com/spf13/cobra"

	"github.com/mgoodric/security-atlas/internal/oscal"
	"github.com/mgoodric/security-atlas/internal/oscal/cosign"
)

func newOscalSignCmd() *cobra.Command {
	cmd := &cobra.Command{
		Use:   "oscal",
		Short: "sign, verify, and check signing config for OSCAL export bundles",
		Long: `Sign and verify OSCAL audit-export bundles, and check the signing
configuration. Three signing modes (ADR-0010):

  embedded-ed25519  in-process ed25519 detached signature (air-gap default)
  cosign-kms        cosign sign-blob with a cloud-KMS key (stock-verifiable)
  cosign-keyless    cosign keyless against an operator-run private Fulcio and
                    Rekor (opt-in; ADR-0016)

The mode is selected by ATLAS_OSCAL_SIGNING_MODE (or inferred: a set
ATLAS_COSIGN_KMS_REF implies cosign-kms; otherwise embedded-ed25519).
cosign-keyless is never inferred: it also needs ATLAS_COSIGN_FULCIO_URL,
ATLAS_COSIGN_REKOR_URL and, to sign, ATLAS_COSIGN_IDENTITY_TOKEN.`,
	}
	cmd.AddCommand(newOscalSignSubCmd())
	cmd.AddCommand(newOscalVerifyCmd())
	cmd.AddCommand(newOscalConfigCheckCmd())
	return cmd
}

// escapeText escapes control and other non-printing characters, so that text
// from a bundle cannot redraw the terminal or forge a line of output.
func escapeText(s string) string {
	var b strings.Builder
	for _, r := range s {
		if unicode.IsPrint(r) {
			b.WriteRune(r)
			continue
		}
		q := strconv.QuoteRune(r)
		b.WriteString(q[1 : len(q)-1])
	}
	return b.String()
}

// escapedError is err with its message escaped.
type escapedError struct{ err error }

func (e escapedError) Error() string { return escapeText(e.err.Error()) }
func (e escapedError) Unwrap() error { return e.err }

// lineWriter is a tiny io.Writer-ish helper that records the first write
// error so a sequence of output lines can be emitted and the error
// checked once (errcheck-clean, matching the project's convention without
// an `if err` after every line).
type lineWriter struct {
	w   io.Writer
	err error
}

func (l *lineWriter) printf(format string, args ...any) {
	if l.err != nil {
		return
	}
	_, l.err = fmt.Fprintf(l.w, format, args...)
}

// verifyTimeout bounds `atlas oscal verify`. A KMS bundle can take four cosign
// runs that reach the key, each with its own DefaultTimeout (#3420).
const verifyTimeout = 4*cosign.DefaultTimeout + 30*time.Second

// cosignClientFromConfig builds a cosign.Client honoring the configured
// binary override.
func cosignClientFromConfig(cfg oscal.SigningConfig, opts ...cosign.Option) *cosign.Client {
	if cfg.CosignBinary != "" {
		opts = append(opts, cosign.WithBinary(cfg.CosignBinary))
	}
	return cosign.New(opts...)
}

// EnvKeylessIdentityToken is the OIDC token the CLI uses for cosign-keyless
// signing. The server mints atlas's scoped `client:oscal-signer` token via
// slice 188's client_credentials grant and plumbs it programmatically; the
// operator-run CLI instead supplies the token out of band via this env var.
const EnvKeylessIdentityToken = "ATLAS_COSIGN_IDENTITY_TOKEN"

// envIdentityTokenSource satisfies oscal.IdentityTokenSource by reading the
// operator-supplied OIDC token from the environment. It is the CLI's token
// source; the server uses a slice-188-backed source instead.
type envIdentityTokenSource struct{}

func (envIdentityTokenSource) IdentityToken(_ context.Context) (string, error) {
	tok := os.Getenv(EnvKeylessIdentityToken)
	if tok == "" {
		return "", fmt.Errorf("cosign-keyless requires an OIDC identity token in %s "+
			"(atlas's client:oscal-signer token; see ADR-0016)", EnvKeylessIdentityToken)
	}
	return tok, nil
}

// keylessBackend is the flat shim that lets cosign.Client satisfy the
// oscal package's keyless backend contract (oscal does not import the
// cosign subpackage's param types). The oscal.CosignKeylessAdapter wraps
// this to produce the package's CosignKeylessSigner/Verifier.
type keylessBackend struct{ c *cosign.Client }

func (k keylessBackend) SignBlobKeyless(ctx context.Context, blob []byte, identityToken, fulcioURL, rekorURL string) ([]byte, string, int64, error) {
	out, err := k.c.SignBlobKeyless(ctx, cosign.KeylessSignParams{
		Blob:          blob,
		IdentityToken: identityToken,
		FulcioURL:     fulcioURL,
		RekorURL:      rekorURL,
	})
	if err != nil {
		return nil, "", 0, err
	}
	return out.Signature, out.CertificatePEM, out.RekorLogIndex, nil
}

func (k keylessBackend) VerifyBlobKeyless(ctx context.Context, blob, signature []byte, certPEM, certIdentity, certOIDCIssuer, rekorURL string) error {
	return k.c.VerifyBlobKeyless(ctx, cosign.KeylessVerifyParams{
		Blob:                  blob,
		Signature:             signature,
		CertificatePEM:        certPEM,
		CertificateIdentity:   certIdentity,
		CertificateOIDCIssuer: certOIDCIssuer,
		RekorURL:              rekorURL,
	})
}

// keylessAdapterFromConfig builds the oscal keyless signer/verifier adapter
// from the resolved signing config.
func keylessAdapterFromConfig(cfg oscal.SigningConfig) *oscal.CosignKeylessAdapter {
	return oscal.NewCosignKeylessAdapter(keylessBackend{c: cosignClientFromConfig(cfg)})
}

// combinedVerifier satisfies BOTH oscal.CosignVerifier (kms) and
// oscal.CosignKeylessVerifier so a single value handed to
// VerifyBundleWithCosign can verify whichever cosign mode the bundle
// recorded. The CLI `verify` command does not know the bundle's mode until
// it reads the manifest, so it passes this superset verifier.
type combinedVerifier struct {
	kms     *cosign.Client
	keyless *oscal.CosignKeylessAdapter
}

func newCombinedVerifier(cfg oscal.SigningConfig, opts ...cosign.Option) combinedVerifier {
	return combinedVerifier{kms: cosignClientFromConfig(cfg, opts...), keyless: keylessAdapterFromConfig(cfg)}
}

func (v combinedVerifier) VerifyBlob(ctx context.Context, keyRef string, blob, signature []byte) error {
	return v.kms.VerifyBlob(ctx, keyRef, blob, signature)
}

func (v combinedVerifier) VerifyBlobKeyless(ctx context.Context, req oscal.KeylessVerifyRequest) error {
	return v.keyless.VerifyBlobKeyless(ctx, req)
}

func newOscalSignSubCmd() *cobra.Command {
	cmd := &cobra.Command{
		Use:   "sign <bundle-dir>",
		Short: "sign an OSCAL bundle directory with the configured signing mode",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			dir := args[0]
			cfg, err := oscal.ResolveSigningConfig(os.LookupEnv)
			if err != nil {
				return err
			}
			b, err := oscal.ReadBundle(dir)
			if err != nil {
				return escapedError{err} // it can quote a member name
			}

			ctx, cancel := context.WithTimeout(cmd.Context(), 60*time.Second)
			defer cancel()

			var sig oscal.Signature
			switch cfg.Mode {
			case oscal.ModeCosignKMS:
				client := cosignClientFromConfig(cfg)
				signer, sErr := oscal.NewKMSSigner(client, cfg.KMSRef)
				if sErr != nil {
					return sErr
				}
				sig, err = signer.SignBundle(ctx, b)
			case oscal.ModeCosignKeyless:
				adapter := keylessAdapterFromConfig(cfg)
				signer, sErr := oscal.NewKeylessSigner(adapter, envIdentityTokenSource{}, cfg.FulcioURL, cfg.RekorURL)
				if sErr != nil {
					return sErr
				}
				sig, err = signer.SignBundle(ctx, b)
			default: // embedded-ed25519
				signer, sErr := embeddedSignerFromEnv()
				if sErr != nil {
					return sErr
				}
				sig, err = signer.SignBundle(b)
			}
			if err != nil {
				return fmt.Errorf("sign bundle: %w", err)
			}
			b.Signature = sig
			if _, err := b.WriteBundle(dir); err != nil {
				return fmt.Errorf("write signed bundle: %w", err)
			}
			lw := &lineWriter{w: cmd.OutOrStdout()}
			lw.printf("Signed %s with mode=%s\n", dir, sig.Mode)
			if sig.KeyRef != "" {
				lw.printf("  key_ref: %s\n", sig.KeyRef)
			}
			lw.printf("  digest:  %s\n", sig.Digest)
			return lw.err
		},
	}
	return cmd
}

// embeddedSignerFromEnv mirrors the server's OSCAL_SIGNING_KEY handling so
// the CLI signs with the same key when one is configured; otherwise it
// generates an ephemeral key (the public half travels in the manifest).
func embeddedSignerFromEnv() (*oscal.Signer, error) {
	raw := os.Getenv(oscal.EnvSigningKey)
	if raw == "" {
		return oscal.NewEphemeralSigner()
	}
	return oscal.NewSignerFromHex(raw)
}

func newOscalVerifyCmd() *cobra.Command {
	var flags oscal.Trust
	var skipSigner bool
	cmd := &cobra.Command{
		Use:   "verify <bundle-dir | downloaded-bundle.json>",
		Short: "verify an OSCAL bundle, dispatching on its recorded signing mode",
		Long: `Checks that a bundle matches its signature and was signed by who you expect.

The key and the signer's name travel inside the bundle, so pass what the
operator published: --key, or both --identity and --issuer (also read from
ATLAS_COSIGN_KEYLESS_IDENTITY and ATLAS_COSIGN_KEYLESS_OIDC_ISSUER). Without
them verify exits non-zero and reports the signer as not checked;
--skip-signer-check accepts that, for checking your own export.

A cosign-kms bundle always needs --key: nothing is asked of a KMS from the
reference in the bundle. A Rekor address that only the bundle names is not
contacted unless you pass --allow-bundle-address.

Exit status: 0 verified (or skipped signer check), 1 the bundle was refused or
failed, or could not be checked (wrong arguments, no cosign, unreachable KMS), 3 it matches its signature but the signer was not checked.`,
		Args: cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			dir := args[0]
			b, err := oscal.ReadBundle(dir)
			if err != nil {
				return escapedError{err} // it can quote a member name
			}
			// An empty value would silently expect nothing, as with --key "$UNSET".
			for _, name := range []string{"key", "identity", "issuer", "rekor-url"} {
				if f := cmd.Flags().Lookup(name); f.Changed && strings.TrimSpace(f.Value.String()) == "" {
					return fmt.Errorf("--%s was given an empty value", name)
				}
			}
			if k := flags.Key; k != "" && !strings.Contains(k, "://") && !hexPublicKey.MatchString(k) {
				return fmt.Errorf("--key takes a KMS reference or a hex public key, not %q; "+
					"to check against a public key file, use verify-export.sh", escapeText(k))
			}
			trust, err := verifyTrust(flags, os.LookupEnv)
			if err != nil {
				return err
			}
			ctx, cancel := context.WithTimeout(cmd.Context(), verifyTimeout)
			defer cancel()

			// VerifyBundleWithCosign handles every mode: embedded in-process,
			// cosign-kms + cosign-keyless via the cosign binary. The combined
			// verifier satisfies both the kms and keyless surfaces so it works
			// whatever mode the manifest records. Keyless verify does NOT require
			// keyless to be the locally-configured mode. What the manifest
			// records is only used once trust accepts it.
			cfg, _ := oscal.ResolveSigningConfig(os.LookupEnv)
			var directHash string
			verifier := newCombinedVerifier(cfg, cosign.WithDirectCheckNotice(func(hash string) { directHash = hash }))
			if err := oscal.VerifyBundleTrusted(ctx, b, verifier, trust); err != nil {
				if errors.Is(err, oscal.ErrBundleAddress) {
					err = fmt.Errorf("%w. If the operator confirms it, pass --rekor-url with their value, or --allow-bundle-address", err)
				}
				return fmt.Errorf("verification FAILED: %w", escapedError{err})
			}
			mode := oscal.ResolveMode(b.Signature.Mode)
			lw := &lineWriter{w: cmd.OutOrStdout()}
			checked := trust.NamesSigner()
			switch {
			case checked:
				lw.printf("OK: %s verifies (mode=%s)\n", dir, mode)
			case skipSigner:
				lw.printf("OK: %s matches its signature (mode=%s), SIGNER NOT CHECKED\n", dir, mode)
			default:
				lw.printf("SIGNER NOT CHECKED: %s matches the signature it carries (mode=%s)\n", dir, mode)
			}
			if directHash != "" {
				lw.printf("  checked_by: direct signature check (%s), a hash cosign does not try for this key\n", directHash)
			}
			// The signer's names travel in the bundle. Say which of them were
			// checked against what the person expects, and ask for the rest to
			// be compared.
			switch mode {
			case oscal.ModeEmbeddedEd25519:
				printSigner(lw, "public_key", b.Signature.PublicKey, trust.Key != "")
			case oscal.ModeCosignKMS:
				printSigner(lw, "key_ref", b.Signature.KeyRef, trust.Key != "")
			case oscal.ModeCosignKeyless:
				// Non-nil: verification required it.
				att := b.Signature.Keyless
				printSigner(lw, "certificate_identity", att.CertificateIdentity, trust.Identity != "")
				printSigner(lw, "certificate_oidc_issuer", att.CertificateOIDCIssuer, trust.Issuer != "")
			}
			if !checked && !skipSigner {
				return statusError{exitSignerNotChecked, errors.New("signer not checked: anyone can make a bundle that matches the key it carries. " +
					"Pass --key, or --identity and --issuer, with the operator's values " +
					"(--skip-signer-check accepts an unchecked signer)")}
			}
			return lw.err
		},
	}
	f := cmd.Flags()
	f.StringVar(&flags.Key, "key", "", "expected signing key: a cosign KMS reference, or an embedded-ed25519 public key in hex")
	f.StringVar(&flags.Identity, "identity", "", "expected certificate identity (cosign-keyless)")
	f.StringVar(&flags.Issuer, "issuer", "", "expected certificate OIDC issuer (cosign-keyless)")
	f.StringVar(&flags.RekorURL, "rekor-url", "", "the operator's Rekor address (cosign-keyless)")
	f.BoolVar(&flags.AllowBundleAddress, "allow-bundle-address", false, "contact the Rekor address that only the bundle names (cosign-keyless)")
	f.BoolVar(&skipSigner, "skip-signer-check", false, "exit 0 without an expected signer; the output says it was not checked")
	return cmd
}

// signingCosignVersion is the version config-check prints, or the refusal
// signing would give.
func signingCosignVersion(ctx context.Context, client *cosign.Client) (string, error) {
	version, err := client.CheckSignVersion(ctx)
	if version == "" {
		version = "not reported"
	}
	return escapeText(version), err
}

// verifyTrust fills what the flags leave unset from the local environment. A
// variable that is set and empty is refused: it would expect nothing.
func verifyTrust(t oscal.Trust, lookup func(string) (string, bool)) (oscal.Trust, error) {
	for _, v := range []struct {
		dst *string
		env string
	}{
		{&t.Identity, oscal.EnvKeylessIdentity},
		{&t.Issuer, oscal.EnvKeylessOIDCIssuer},
		{&t.RekorURL, oscal.EnvRekorURL},
	} {
		value, set := lookup(v.env)
		if *v.dst != "" || !set {
			continue
		}
		if *v.dst = strings.TrimSpace(value); *v.dst == "" {
			return t, fmt.Errorf("%s is set and empty; unset it or give it a value", v.env)
		}
	}
	return t, nil
}

var hexPublicKey = regexp.MustCompile(`^[0-9a-fA-F]{64}$`)

// exitSignerNotChecked is the exit status of a bundle that matches its
// signature when nothing said who should have signed it. 2 is left to mean
// "could not check", as in verify-export.sh.
const exitSignerNotChecked = 3

// statusError is an error with its own exit status.
type statusError struct {
	status int
	error
}

func (e statusError) Unwrap() error { return e.error }

// exitStatus is what the process exits with for err.
func exitStatus(err error) int {
	var s statusError
	switch {
	case err == nil:
		return 0
	case errors.As(err, &s):
		return s.status
	}
	return 1
}

func printSigner(lw *lineWriter, name, value string, expected bool) {
	note := "compare it with the value the operator published"
	if expected {
		note = "matches the expected value"
	}
	lw.printf("  %s: %s (%s)\n", name, escapeText(value), note)
}

func newOscalConfigCheckCmd() *cobra.Command {
	var probe bool
	cmd := &cobra.Command{
		Use:   "config-check",
		Short: "report the resolved OSCAL signing mode and its prerequisites",
		Long: `Reports which signing mode the current environment resolves to and
whether its prerequisites are met. For cosign-kms it checks that the cosign
binary is present and (with --probe) that the configured KMS key is usable
for signing right now. For cosign-keyless it checks that the binary is
present and reports whether the identity token is set. Both cosign modes
report the cosign version, and fail if it is too old to sign with.`,
		Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			cfg, err := oscal.ResolveSigningConfig(os.LookupEnv)
			if err != nil {
				return err
			}
			lw := &lineWriter{w: cmd.OutOrStdout()}
			lw.printf("signing config: %s\n", cfg.Describe())

			switch cfg.Mode {
			case oscal.ModeCosignKMS:
				client := cosignClientFromConfig(cfg)
				if !client.Available() {
					return fmt.Errorf("cosign-kms selected but cosign binary not found "+
						"(install cosign, set %s, or switch to embedded-ed25519)", oscal.EnvCosignBinary)
				}
				lw.printf("  cosign binary:  present\n")
				version, err := signingCosignVersion(cmd.Context(), client)
				if err != nil {
					return err
				}
				lw.printf("  cosign version: %s\n", version)
				if probe {
					ctx, cancel := context.WithTimeout(cmd.Context(), 60*time.Second)
					defer cancel()
					if err := client.CheckKMSRef(ctx, cfg.KMSRef); err != nil {
						return fmt.Errorf("KMS key check FAILED: %w", err)
					}
					lw.printf("  KMS key:        usable (probe sign succeeded)\n")
				} else {
					lw.printf("  KMS key:        not probed (pass --probe to test a live sign)\n")
				}
			case oscal.ModeCosignKeyless:
				client := cosignClientFromConfig(cfg)
				if !client.Available() {
					return fmt.Errorf("cosign-keyless selected but cosign binary not found "+
						"(install cosign, set %s, or switch to embedded-ed25519)", oscal.EnvCosignBinary)
				}
				lw.printf("  cosign binary:    present\n")
				version, err := signingCosignVersion(cmd.Context(), client)
				if err != nil {
					return err
				}
				lw.printf("  cosign version:   %s\n", version)
				lw.printf("  fulcio (private): %s\n", cfg.FulcioURL)
				lw.printf("  rekor (private):  %s\n", cfg.RekorURL)
				if _, terr := (envIdentityTokenSource{}).IdentityToken(cmd.Context()); terr != nil {
					lw.printf("  identity token:   NOT set (set %s before signing)\n", EnvKeylessIdentityToken)
				} else {
					lw.printf("  identity token:   present\n")
				}
				lw.printf("  note:             opt-in; targets an operator-run PRIVATE Sigstore only (ADR-0016)\n")
			default:
				lw.printf("  prerequisites:  none (hermetic, air-gap-safe)\n")
			}
			lw.printf("config-check: OK\n")
			return lw.err
		},
	}
	cmd.Flags().BoolVar(&probe, "probe", false, "for cosign-kms, perform a live test sign against the KMS key")
	return cmd
}
