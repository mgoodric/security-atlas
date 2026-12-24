# 3397 — a release becomes latest only when complete

- detection_tier_actual: manual_review
- detection_tier_target: unit

Both defects (every release refused once while marked latest; an older green
run winning over a newer unfinished one) came out of the review of #3395.

## Calls

- **`release.prerelease: "true"` in GoReleaser.** With `auto`, GoReleaser
  v2.20.7 sends `prerelease=false` when it edits the existing release, before it
  uploads anything. A suffixed version is now kept a prerelease by
  `release-latest.sh promote` instead.
- **`replace_existing_artifacts: true`,** so a second attempt after a
  half-finished upload does not fail on the files already there.
- **A finished release is left alone.** "Re-run all jobs" would otherwise take
  it out of latest. Finished means: not a prerelease and the signed checksums
  bundle is attached, or, for a suffixed version, the completion asset.
- **A suffixed version is marked finished by an asset** (`release-complete.txt`).
  It stays a prerelease, and its signed checksums are uploaded before the
  provenance checks and the images, so neither says it finished.
- **`hold` points latest at the previous release itself** if GitHub still reports
  the held one, instead of trusting GitHub to move it.
- **An older version finishing late does not take latest.** The ticket says "to
  latest"; two releases in flight would otherwise end on the older one.
- **`container-publish.yml` waits but never starts a full run,** so it keeps
  `actions: read`. The nightly can start on the release commit mid-release.
- **A red full run is not replaced.** The workflow starts one only when there is
  none.
- **release-please needs no change.** Its release query (`releaseGraphQL` in
  `src/github-api.ts`) does not read `isPrerelease`, so a release stuck as a
  prerelease is still found as the previous one. Read from its `main` branch.

## Not covered

- The GHCR `latest` image tag is moved by `container-publish.yml`, after
  signing, whether or not the binaries publish.
- `docs-publish.yml` still deploys on the tag (the ticket names `release.yml`).
