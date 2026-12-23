# 3213 — OSCAL bridge in the self-host bundle: decisions

detection_tier_actual: manual_review
detection_tier_target: integration

## Bugs found on the way

The export download could never be verified: the response omitted
`freeze_revision` / `revision_hash` (both covered by the signature since
#1742), and `encoding/json` HTML-escaped `< > &` inside member documents.
`atlas-cli oscal verify` also read only a directory, not the downloaded file.
No test verified a bundle that had gone over HTTP. A handler test and the
bundle test do now.

The signing runbook's key recipe printed a 32-byte seed, which the server
rejected, disabling export.

## D1. Accept a 32-byte seed in `OSCAL_SIGNING_KEY`

macOS ships LibreSSL, which cannot generate ed25519 keys, and no bundle image
carries OpenSSL, so there was no portable way to make the 64-byte form.
Accepting the seed lets `openssl rand -hex 32` work, like the other `.env`
secrets. The 64-byte form is unchanged.

## D2. No `depends_on` from atlas to the bridge

atlas dials the bridge lazily, so it starts and serves with the bridge down and
only the export fails (502).

## D3. Distroless Python runtime

`gcr.io/distroless/python3-debian12`, per the container norm. The builder is
`python:3.11-slim-bookworm` so compiled wheels match the runtime's Python.

## D4. Image tags are not digest-pinned

This matches the other bundle Dockerfiles.

## D5. The verifier's reader is strict

It refuses duplicate, unknown and differently-capitalised keys, and any
member set other than the four documents. What is signed is unchanged, so
bundles signed before this still verify. A verifier will refuse a manifest
key added by a newer release; adding one means updating the verifier with it.

## D6. Stock-tools verification is a script, not pasted blocks

Three reviews each found a way for a pasted recipe to pass an altered bundle
(skipped check lines, a digest read from the manifest, a working file shipped
in the bundle, zsh comment parsing). `docs-site/docs/audit/verify-export.sh`
replaces it: it hashes the files itself, works outside the bundle, and fails
unless it reaches its last line. The page includes the same file, and
`internal/oscal` tests run it. It covers `cosign-kms` only, as the recipe did.

## Not done

The Helm chart does not ship the bridge; the ticket covers the compose bundles.
