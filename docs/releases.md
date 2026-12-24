# Releases

How security-atlas binaries are built, signed, and distributed.

Slice 039 wires the pipeline. This doc is the operator-facing reference.

## Before anything is published

The tagged commit needs a green full CI run, or the release is refused.
`release.yml` starts that run itself. Every release is a prerelease, out of
`latest`, until its binaries and images are published and signed. See
[`ci/NIGHTLY.md`](ci/NIGHTLY.md#releases).

## Distribution channels

| Channel               | Audience               | URL pattern                                                     |
| --------------------- | ---------------------- | --------------------------------------------------------------- |
| GitHub Releases       | Anyone (raw download)  | `https://github.com/mgoodric/security-atlas/releases/tag/<TAG>` |
| Install script (curl) | Linux + macOS scripted | `curl -sSL https://get.security-atlas.io \| sh`                 |

## Supported targets (AC-1)

Each tagged release publishes archives for exactly these targets:

- `darwin_amd64` (macOS Intel)
- `darwin_arm64` (macOS Apple Silicon)
- `linux_amd64` (Linux x86_64)
- `linux_arm64` (Linux arm64 — Raspberry Pi 4+, Graviton, etc.)
- `windows_amd64` (Windows x86_64; zipped)

Each `security-atlas_*` archive contains both `security-atlas` (server) and
`security-atlas-cli`. A second `security-atlas-cli_*` archive bundles the CLI
alone. A third, `atlas-mcp_*`, holds `atlas-mcp` alone and is published for the
`darwin_*` and `linux_*` targets only, not `windows_amd64`.

## Signing (AC-2)

The release pipeline cosign-signs the **checksums file** (which itself
covers every published artifact via SHA-256). We use Sigstore **keyless
OIDC signing** — there is no private key anywhere in the repo or in
GitHub secrets. Fulcio issues a short-lived (~10 min) certificate bound
to the workflow's OIDC identity. Rekor records the signing event in the
public transparency log.

### Verify a downloaded release

```sh
TAG=v1.17.0   # set to the release you downloaded
TAG_RE=$(printf '%s' "$TAG" | sed 's/\./\\./g')
VERSION="${TAG#v}"
BASE="https://github.com/mgoodric/security-atlas/releases/download/${TAG}"

curl -fSL "${BASE}/security-atlas_${VERSION}_checksums.txt"               -o checksums.txt
curl -fSL "${BASE}/security-atlas_${VERSION}_checksums.txt.sigstore.json" -o checksums.txt.sigstore.json

# Requires cosign v3.x (brew install cosign, or the release binaries).
cosign verify-blob \
  --certificate-identity-regexp "^https://github\.com/mgoodric/security-atlas/\.github/workflows/release\.yml@refs/tags/${TAG_RE}$" \
  --certificate-oidc-issuer https://token.actions.githubusercontent.com \
  --bundle checksums.txt.sigstore.json \
  checksums.txt

# Then verify a binary against the now-trusted checksums.
sha256sum -c checksums.txt --ignore-missing
```

> **Older releases (pre-slice-084):** releases cut on the cosign v2 stack
> emitted a two-file `checksums.txt.sig` + `checksums.txt.pem` pair instead of
> the single `.sigstore.json` bundle. Those releases stay verifiable with a
> cosign v2 binary and the legacy `--certificate`/`--signature` flags. New
> releases use the `.sigstore.json` bundle shown above.

The release workflow runs the same verification step against its own
freshly-published assets (see `Self-verify signed checksums` step in
`.github/workflows/release.yml`) — if signing breaks, the workflow fails
loudly rather than shipping silently-broken artifacts.

### Verify a published image

Stable release images are also signed with Sigstore keyless OIDC, by
digest, before any tag is moved to them. Images are signed from v2.1.0 on:
an earlier release has no image signature to verify. The moving tags follow plain
`vX.Y.Z` releases only: `X.Y` the highest of its minor line, `X` the highest of
its major line, `latest` the highest of all. Edge images
(`:edge` and `:main-<sha7>`) remain deliberately unsigned; verify their
provenance instead.

```sh
REPO=mgoodric/security-atlas
IMAGE=ghcr.io/${REPO}   # or ${IMAGE}-cli / ${IMAGE}-web / ${IMAGE}-bootstrap
TAG=v2.1.0              # set to the release you will run
TAG_RE=$(printf '%s' "$TAG" | sed 's/\./\\./g')

DIGEST=$(docker buildx imagetools inspect "${IMAGE}:${TAG}" \
  --format '{{json .Manifest.Digest}}' | tr -d '"')

cosign verify "${IMAGE}@${DIGEST}" \
  --certificate-identity-regexp "^https://github\.com/${REPO}/\.github/workflows/container-publish\.yml@refs/tags/${TAG_RE}$" \
  --certificate-oidc-issuer https://token.actions.githubusercontent.com
```

Then pull or deploy `${IMAGE}@${DIGEST}`, not the tag: a tag can be moved after
you checked it.

The container publish workflow self-verifies the signature for every
stable release image before the job can pass.

## Homebrew

There is no Homebrew formula. The release config used to push one to
`mgoodric/homebrew-tap`, but that repository was never created, so the
push failed with a 404 at the end of every release from v1.19.0 to
v2.0.0 (#3115). Install from GitHub Releases or the install script.

Bringing it back takes the tap repository, a token with `contents:write`
on it stored as a repo secret, and a `brews:` block in `.goreleaser.yaml`
that reads that secret, all in one change.

## Install script (AC-4)

Hosted at `scripts/install.sh`. Production deployment of the redirect
`https://get.security-atlas.io` -> raw content URL is operator-owned
infrastructure (Cloudflare worker / static page). See
[`scripts/install.sh`](../scripts/install.sh) for full usage.

```sh
# Latest release into /usr/local/bin or ~/.local/bin.
curl -sSL https://get.security-atlas.io | sh

# Pin a version.
curl -sSL https://get.security-atlas.io | VERSION=v0.1.0 sh

# Cosign-verify in addition to sha256 (requires cosign v3.x on PATH).
curl -sSL https://get.security-atlas.io | VERIFY=cosign sh
```

The script always verifies SHA-256. Cosign verification is opt-in (we
don't want to silently require cosign on every install).

`VERIFY=cosign` downloads the release's
`security-atlas_<version>_checksums.txt.sigstore.json` bundle and runs
`cosign verify-blob --bundle` on the checksums file, requiring a certificate
issued to `release.yml`. It needs cosign v3.x. If the bundle cannot be
downloaded or the check fails, the script stops and installs nothing.
Releases that predate the bundle (see the note under "Verify a downloaded release")
cannot be installed this way: verify them by hand, or use the default
`VERIFY=checksum`, which does not check any signature.

## Versioning

Semver. Tags are `vMAJOR.MINOR.PATCH`. A version with a suffix (`-rc.1`,
`-beta.2`) stays a prerelease on GitHub after it is published; the others
become a normal release and `latest` then. A suffixed tag does not move the
container images' `latest`, `X` or `X.Y` tags.

## Release notes (AC-6)

Generated from Conventional-Commit messages between tags.
Groups (see `.goreleaser.yaml` → `changelog`):

- Features (`feat:`)
- Fixes (`fix:`)
- Performance (`perf:`)
- Refactors (`refactor:`)
- Documentation (`docs:`)
- Other work (anything else)

`chore: bump …` and merge commits are filtered out.

## Cutting a release (operator runbook)

1. Confirm `main` is green and the desired commits are merged.
2. Tag: `git tag -s v0.1.0 -m "release v0.1.0"` (signed annotated tag).
3. Push: `git push origin v0.1.0`.
4. Watch the **Release** workflow in Actions; it self-verifies on
   success.
5. If the tap repo or PAT isn't ready, the workflow still succeeds —
   only the brew push is skipped. Re-run after fixing.

**Do not retag.** Roll forward with the next patch.

An abandoned higher release still counts: it holds the image `latest`, and the
`X` and `X.Y` it belongs to, until a release above it is published.

## Local validation

```sh
just release-check        # validate .goreleaser.yaml
just release-snapshot     # build all 5 targets locally (no publish, no sign)
just install-script-test  # offline tests for scripts/install.sh
just print-version v0.1.0 # confirm ldflags wiring
```
