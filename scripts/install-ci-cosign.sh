#!/usr/bin/env bash
# Put the pinned cosign on a CI job's PATH (#3496).
#
# The binary comes from the Actions cache, the runner, or the release download,
# in that order, and is checked against the pinned SHA-256 whatever the source,
# before anything can run it. GitHub's release server has answered 503 and 403
# for longer than a few seconds, so the download is retried over a few minutes.
#
# Run by .github/actions/ci-cosign (linux-amd64 runners). This is the only place
# for CI's cosign version and checksum. The version must equal the one in
# release.yml, and internal/oscal/cosign's tests check that. On a bump, take the
# checksum from the release's cosign_checksums.txt.
#
# Usage: install-ci-cosign.sh [--cache-key]
set -euo pipefail

VERSION=v3.1.7
SHA256=51c91de4d1a42872db0067b48518175e8cb08f6c1d53c21bdc8cb1c552f53afe

if [ "${1:-}" = "--cache-key" ]; then
  echo "cosign-linux-amd64-${VERSION}-${SHA256}"
  exit 0
fi

url="https://github.com/sigstore/cosign/releases/download/${VERSION}/cosign-linux-amd64"
dir="$HOME/.cache/atlas-cosign" # the path .github/actions/ci-cosign caches
bin="$dir/cosign"

verified() {
  [ -f "$1" ] && [ "$(sha256sum "$1" | cut -d' ' -f1)" = "$SHA256" ]
}

install_from() {
  chmod +x "$bin"
  echo "$dir" >>"$GITHUB_PATH"
  echo "cosign ${VERSION} installed from the $1, SHA-256 verified"
}

mkdir -p "$dir"
if verified "$bin"; then
  install_from cache
  exit 0
fi
rm -f "$bin"

on_runner="$(command -v cosign || true)"
if [ -n "$on_runner" ] && verified "$on_runner"; then
  cp "$on_runner" "$bin"
  install_from runner
  exit 0
fi

tmp="$bin.download"
# Seconds to wait before each further attempt: 5 attempts over about 4 minutes.
for wait in 10 30 60 120 last; do
  if curl -fsSL --connect-timeout 15 --max-time 60 -o "$tmp" "$url"; then
    if verified "$tmp"; then
      mv "$tmp" "$bin"
      install_from download
      exit 0
    fi
    echo "downloaded file does not match the pinned SHA-256"
  fi
  rm -f "$tmp"
  [ "$wait" = last ] || { echo "retrying in ${wait}s"; sleep "$wait"; }
done
echo "::error::could not download cosign ${VERSION} with the pinned SHA-256 from $url"
exit 1
