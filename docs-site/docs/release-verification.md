# Verify Release Artifacts

security-atlas release artifacts are signed with Sigstore cosign keyless
signing through GitHub Actions OIDC. There are no signing keys in the
repository or in GitHub secrets.

Use cosign v3.x for the commands below.

## Verify a Binary Archive

```sh
REPO=mgoodric/security-atlas
TAG=vX.Y.Z
TAG_RE=$(printf '%s' "$TAG" | sed 's/\./\\./g')
VERSION="${TAG#v}"
ASSET="security-atlas_${VERSION}_linux_amd64.tar.gz"
BASE="https://github.com/${REPO}/releases/download/${TAG}"

curl -fsSLO "${BASE}/${ASSET}"
curl -fsSLO "${BASE}/security-atlas_${VERSION}_checksums.txt"
curl -fsSLO "${BASE}/security-atlas_${VERSION}_checksums.txt.sigstore.json"

cosign verify-blob \
  --certificate-identity-regexp "^https://github\.com/${REPO}/\.github/workflows/release\.yml@refs/tags/${TAG_RE}$" \
  --certificate-oidc-issuer https://token.actions.githubusercontent.com \
  --bundle "security-atlas_${VERSION}_checksums.txt.sigstore.json" \
  "security-atlas_${VERSION}_checksums.txt"

sha256sum --ignore-missing -c "security-atlas_${VERSION}_checksums.txt"
```

The cosign signature covers the checksum file. The checksum file covers
each release archive.

Releases before v1.13.0 have a `checksums.txt.sig` and
`checksums.txt.pem` pair instead of the `.sigstore.json` bundle. Verify those
with a cosign v2 binary and the `--certificate` and `--signature` flags.

## Verify a Container Image

Stable release images are signed by digest, before any tag is moved to them.
Images are signed from v2.1.0 on: an earlier release has no image signature to
verify. Look up the digest of the release you intend to run, and verify that:

```sh
REPO=mgoodric/security-atlas
IMAGE=ghcr.io/${REPO}
TAG=vX.Y.Z
TAG_RE=$(printf '%s' "$TAG" | sed 's/\./\\./g')

DIGEST=$(docker buildx imagetools inspect "${IMAGE}:${TAG}" \
  --format '{{json .Manifest.Digest}}' | tr -d '"')

cosign verify "${IMAGE}@${DIGEST}" \
  --certificate-identity-regexp "^https://github\.com/${REPO}/\.github/workflows/container-publish\.yml@refs/tags/${TAG_RE}$" \
  --certificate-oidc-issuer https://token.actions.githubusercontent.com
```

Then pull or deploy `${IMAGE}@${DIGEST}`, not the tag: a tag can be moved after
you checked it.

The other release images are checked the same way: set `IMAGE` to each and
repeat both commands.

```sh
ghcr.io/mgoodric/security-atlas-cli
ghcr.io/mgoodric/security-atlas-web
ghcr.io/mgoodric/security-atlas-bootstrap
ghcr.io/mgoodric/security-atlas-oscal-bridge
```

Edge images (`:edge` and `:main-<sha7>`) are deliberately unsigned. They
carry build provenance and SBOM attestations, but cosign signatures are
reserved for promoted release tags.

The SBOMs, for release archives and container images alike, are built from Go
module data and so do not list code copied into this repository:
`internal/jsonpath` is a modified copy of `github.com/PaesslerAG/jsonpath`
v0.1.1 (BSD 3-clause), in the server and CLI binaries.

## Verify Provenance

Binary archives and stable container images also carry GitHub
attestations.

```sh
gh attestation verify "${ASSET}" \
  --repo "${REPO}" \
  --cert-identity-regex "^https://github\.com/${REPO}/\.github/workflows/release\.yml@refs/tags/${TAG_RE}$" \
  --cert-oidc-issuer https://token.actions.githubusercontent.com
```

For container images, use the `DIGEST` from above:

```sh
gh attestation verify "oci://${IMAGE}@${DIGEST}" \
  --repo "${REPO}" \
  --cert-identity-regex "^https://github\.com/${REPO}/\.github/workflows/container-publish\.yml@refs/tags/${TAG_RE}$" \
  --cert-oidc-issuer https://token.actions.githubusercontent.com
```

Edge images (`:edge`, `:main-<sha7>`) are built from `main`, so set `TAG` to the
edge tag, run the `DIGEST=` command again, and expect that ref instead:

```sh
gh attestation verify "oci://${IMAGE}@${DIGEST}" \
  --repo "${REPO}" \
  --cert-identity-regex "^https://github\.com/${REPO}/\.github/workflows/container-publish\.yml@refs/heads/main$" \
  --cert-oidc-issuer https://token.actions.githubusercontent.com
```
