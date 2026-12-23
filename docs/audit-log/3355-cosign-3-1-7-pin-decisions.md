# 3355: cosign pin moved to v3.1.7

detection_tier_actual: integration
detection_tier_target: integration

Both defects a bare pin bump would have shipped (signing refused, Vault
P-384/P-521 not verifying) showed up when real cosign ran against Vault.
CI has no Vault or keyless leg.

## Decisions

| Decision                                                                   | Why                                                                                                                                                                                                                                            |
| -------------------------------------------------------------------------- | ---------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------- |
| v3.1.7, not v3.1.4                                                         | v3.1.4 is the first v3.1.x with the Azure padding fix (`kms/azure` v1.11.1; v3.1.3 has v1.10.8). v3.1.6 also fixes four security advisories.                                                                                                   |
| Sign with `--new-bundle-format=false`                                      | v3.1.7 refuses `sign-blob` without `--bundle`, and then writes no signature to stdout or `--output-signature`. The flag keeps both sign paths as they were and works on v3.0.6 too. It is deprecated; the integration tests fail when it goes. |
| Verify tries sha256, sha384, sha512                                        | cosign v3.0.6 signed a Vault P-384/P-521 key with SHA-256; v3.1.7 uses SHA-384/512. A detached signature does not record which. A signature from the operator's key under any of the three is genuine.                                         |
| The script's STOP needs every answer to be a refusal                       | An unanswered hash leaves the bundle unchecked. The one exception is Vault's "only Pure Ed25519 ... prehashed must be false", which is about the option, not the bundle.                                                                       |
| Old Azure RSA bundles: new export, or cosign v3.0.6 with the KMS reference | No unwrapping code. Guide and upgrade notes say so.                                                                                                                                                                                            |
| `install.sh VERIFY=cosign` left alone                                      | It asks for `.sig`/`.pem` files that releases no longer publish. Not caused by this change.                                                                                                                                                    |

## Tried live

| What                                                                                          | Result                                                             |
| --------------------------------------------------------------------------------------------- | ------------------------------------------------------------------ |
| Local key and `.pub` files, cosign v3.0.6 and v3.1.7                                          | pass                                                               |
| Vault 1.20 dev server: ECDSA P-256/384/521, ed25519, CLI sign and verify                      | pass on v3.1.7; ECDSA also on v3.0.6 (ed25519 signing fails there) |
| Vault RSA by `hashivault://`                                                                  | refused on `main` and here; `.pub` verifies                        |
| AWS KMS on LocalStack 3.8: P-384, P-521, RSA-2048, RSA-3072, plus the P-256 integration tests | pass                                                               |

Not tried live: Azure Key Vault, GCP KMS, keyless (no private Sigstore), and
the release and container signing workflows under v3.1.7.

## From source only

`sign-blob` in v3.1.7 passes cosign's own hash to the provider, which is
SHA-256 for every RSA size (`internal/key/svkeypair.go`). The Azure provider
picks RS384/RS512 by key size and the GCP key version fixes its hash, so
RSA-3072/4096 on Azure and RSA-4096 SHA-512 on GCP should be refused. v3.0.6
let the provider hash. No flag changes cosign's choice, so the docs tell those
operators to change the key.

v3.1.7 also no longer prints the Rekor log index. The keyless sign now asks for
the legacy `--bundle` and reads `rekorBundle.Payload.logIndex` from it, with
the stderr line as a fallback. Unit tests only.
