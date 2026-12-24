# 3420: OSCAL signing and verification without the deprecated cosign flags

detection_tier_actual: manual_review
detection_tier_target: integration

Reading cosign's source showed that the old keyless path stored the certificate
base64-encoded twice. Only a run against a private Sigstore would have caught it
in a test.

## What cosign can and cannot wrap

`cosign bundle create` wraps a detached signature made with any hash.
`cosign verify-blob --bundle` then tries one hash per key (SHA-256, -384 or -512
by ECDSA curve, SHA-256 for RSA) and has no flag for another that is not
deprecated. Tried on v3.1.7 with local keys: of P-256, P-384, P-521 and
RSA-3072, each with three hashes, the four default pairs verify and the other
eight do not. `bundle create --artifact sha384:<hex>` is not accepted.

## Decisions

| Decision                                                                                                                                            | Why                                                                                                                                                                                                   |
| --------------------------------------------------------------------------------------------------------------------------------------------------- | ----------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------- |
| Those eight pairs are checked directly: Go's crypto in `atlas`, `openssl` in `verify-export.sh` (dispatcher)                                        | An export valid before the change stays valid, without the deprecated flag                                                                                                                            |
| cosign verifies first; the direct check runs only after it refused, only with hashes it did not try for that key type, and only for a key signature | A keyless refusal, or a refusal for any other key, stays a refusal                                                                                                                                    |
| Allowed: ECDSA P-256, P-384, P-521 and RSA from 2048 bits, with SHA-256, -384, -512; RSA padding is PKCS#1 v1.5, as cosign's                        | Nothing weaker than what cosign itself accepts for these exports                                                                                                                                      |
| A cosign without `--rekor-threshold` is run again with `--insecure-ignore-tlog=true`                                                                | Old Azure RSA bundles verify only with v3.0.6, and the flag is what that release has. It can go when nothing needs verifying with v3.0.6                                                              |
| Signing refuses a cosign older than v3.1.7; no signing fallback for v3.0.6 (dispatcher)                                                             | With a signing config, v3.0.6 hands the KMS a SHA-256 digest for every RSA key and wraps Azure RSA signatures (source). v3.0.6 is for verifying only                                                  |
| A provider's refusal of a key is reported as cosign words it                                                                                        | On v3.1.7 the SHA-256 digest passes the local length check (Azure and GCP providers, sigstore v1.11.4), so the refusal is the service's own text, which was not seen. Nothing reliable marks the case |
| The base64 certificate branch is gone                                                                                                               | Only old keyless exports held that form, and they are refused earlier for their empty identity                                                                                                        |
| Keyless signing names the operator's Fulcio and Rekor in a signing config, with a `start-time` in 2000                                              | cosign selects a service only if it is valid now; the operator's URLs carry no dates                                                                                                                  |
| The manifest format is unchanged                                                                                                                    | The detached signature is `.messageSignature.signature` of the bundle; the certificate is stored as PEM                                                                                               |

## Behaviour that changed

- A signature from an RSA key under 2048 bits, made with a hash cosign does not
  try, is now refused.
- With a KMS reference, a refused signature is also checked against the public
  key cosign reads from that reference. For Vault that is the latest key
  version.
- Signing with cosign older than v3.1.7 is refused.
- Keyless exports from earlier releases recorded no identity or issuer; they are
  refused as before and need signing again.
- New keyless exports store the certificate as PEM. From the source, the old
  signing path stored it base64-encoded a second time, which `atlas oscal
verify` could not parse. Not run against a live Sigstore.

## Keyless verification of stored exports

The manifest holds the certificate and signature. `bundle create --certificate
--rekor-url` asks Rekor for the entry and builds the bundle, so nothing else
needs storing. Verifying a bundle needs a trusted root that `cosign` has
fetched or cached (`cosign initialize` against the operator's TUF). From the
source, the old path only warned without one; this one fails. Not run.

## Not proven

- Any real KMS: AWS, GCP, Azure, Vault.
- cosign v3.0.6 with an `azurekms://` reference. From the source (cosign v3.0.6,
  sigstore v1.10.5), the bundle route passes the Azure verifier no hash, so it
  takes the key's own, as the old route did. Run only with public key files.
- Keyless signing and verifying end to end. Only the argv is tried: cosign
  accepts it and goes to the operator's addresses.
- The older-cosign route against a real Azure RSA key.
