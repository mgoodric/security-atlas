# 3371: scratch signing run, sign-before-tag, deprecated cosign flags

detection_tier_actual: manual_review
detection_tier_target: manual_review

The review of #3366 found both: signing not run on v3.1.7, and tags published
before signing. No test tier can run keyless signing.

## Decisions

| Decision                                                          | Why                                                                                                                                                                                                                               |
| ----------------------------------------------------------------- | --------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------- |
| The image index is pushed by its own digest, no staging tag       | `docker buildx imagetools create` refuses to push with no reference. The digest is computed from `--dry-run`, and the pushed digest is read back from `--metadata-file`. A staging tag would stay in the public release packages. |
| Attestation also moved ahead of the tags                          | An image whose attestation failed should not become `latest` either.                                                                                                                                                              |
| Same order for `edge`                                             | One path to maintain. Edge stays unsigned (slice 451); it is now tagged after attestation.                                                                                                                                        |
| The scratch image uses its own GHCR package, not a local registry | How GHCR stores a cosign v3 signature is part of what is tried. A separate package cannot move a release tag.                                                                                                                     |
| Scratch jobs split; only the image job has `packages: write`      | The blob job needs `id-token: write` alone.                                                                                                                                                                                       |
| A dropped flag fails CI; it does not only warn                    | A dropped flag breaks signing or verifying, and a warning in a green log goes unread. The ticket says "warn".                                                                                                                     |
| The flag test lives in `internal/oscal/cosign` integration tests  | They already run with the pinned cosign on every workflow change, so they need no new job. #3394 does change `ci.yml`: the `.goreleaser.yaml` path filter and `ATLAS_REQUIRE_COSIGN` in two jobs.                                 |

## What the guarantee does not cover

- Untagged digests are pullable by digest, as the per-arch images from `build`
  already are. No tag points at an unsigned index.
- It is per image. The `merge` matrix has `fail-fast: false`, so one image can
  fail while the others get the new tags.

## Plan for the deprecated flags

The ticket says cosign removes these in v4. The v3.1.7 notices say only "future
versions". The table in `internal/oscal/cosign/flags_test.go` is the full list;
CI asks the pinned cosign about each row. Release and image signing pass none of
them. The call sites are the OSCAL wrapper (`signblob.go`,
`signblob_keyless.go`), `docs-site/docs/audit/verify-export.sh` and
`scripts/install.sh`.

| Deprecated                                                                        | Where                        | Replacement                                                                                                                            |
| --------------------------------------------------------------------------------- | ---------------------------- | -------------------------------------------------------------------------------------------------------------------------------------- |
| `--use-signing-config=false`, `--tlog-upload=false`                               | KMS sign                     | `--signing-config <file>` with no services (`cosign signing-config create --out <file>`)                                               |
| `--use-signing-config=false`, `--tlog-upload=true`, `--fulcio-url`, `--rekor-url` | keyless sign                 | `--signing-config <file>` naming the operator's Fulcio and Rekor                                                                       |
| `--new-bundle-format=false`                                                       | both signs                   | `--bundle <file>`; the stored detached signature is `.messageSignature.signature`, the certificate `.verificationMaterial.certificate` |
| `--output-signature`, `--output-certificate`                                      | keyless sign                 | the same two bundle fields                                                                                                             |
| `--insecure-ignore-tlog=true`                                                     | KMS verify, script           | `--rekor-threshold=0`                                                                                                                  |
| `--signature`, `--signature-digest-algorithm`                                     | KMS verify, script           | `--bundle <file>`; see below                                                                                                           |
| `--certificate`, `--signature`, `--rekor-url`                                     | keyless verify, `install.sh` | `--bundle <file>` with `--trusted-root <file>`                                                                                         |

Order of work for the migration, to be ticketed before any v4 pin (done in
#3420, see [3420](3420-cosign-signing-config-decisions.md)):

1. Sign with `--signing-config` and `--bundle`, keeping the detached signature
   in the export manifest. No format change for existing bundles.
2. Verify old and new exports by wrapping the detached signature with
   `cosign bundle create --artifact <digest> --signature <sig> --key <pub>
--ignore-tlog --out <bundle>`, then `verify-blob --bundle`. The manifest does
   not record the hash, so whether `bundle create` can wrap a SHA-384 or SHA-512
   signature needs a test first; the hash loop stays until then.
3. Keyless: the manifest holds the certificate and signature but no bundle, so
   old exports need a bundle built from them plus the Rekor entry. Untried.
4. `install.sh VERIFY=cosign` asks for `.sig` and `.pem` files releases no longer
   publish (noted in #3355). Move it to `--bundle`. Done in #3419, which leaves
   `scripts/install.sh` passing no deprecated flag.

Tried on v3.1.7 offline with a local ECDSA P-256 key: sign with an empty signing
config and `--bundle`; verify with `--rekor-threshold=0`; extract the detached
signature from the bundle; wrap a detached signature with `bundle create` and
verify it. Not tried: any KMS, any keyless replacement, P-384 and P-521.

## Tried

| What                                                                                                  | Result                                                                |
| ----------------------------------------------------------------------------------------------------- | --------------------------------------------------------------------- |
| `container-publish.yml` merge steps against a local `registry:2`, signing with a local key and no log | signing fails: no tag; signing passes: both tags on the signed digest |
| `cosign-scratch.yml` image steps, same way                                                            | pass                                                                  |
| Keyless signing, GHCR, the workflows on GitHub                                                        | not run; the scratch workflow can only be dispatched once on `main`   |
