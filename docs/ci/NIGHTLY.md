# Nightly full run on `main` (#3380)

`ci.yml` runs every day at 07:17 UTC, and by hand with:

```bash
gh workflow run ci.yml --ref <branch-or-tag>
```

A scheduled or manual run is a **full run**: the `code`, `go` and `web` tiers
are all true, whatever changed. It has its own concurrency group per run, so a
later push does not cancel it.

Some jobs and steps do not run on a full run:

- These compare against a pull request:
  - `Deps · phantom audit`
  - `QA · assertion density`
  - `Schema · removal-age`
  - `Frontend · UI honesty (advisory)`
  - `Infra · branch-protection (PR-time validate)`
  - the pull request steps of `Repo checks` (changelog fragment, stock supersede)
- These run only on a push to `main`:
  - `Infra · branch-protection (live drift)`
  - `Go · integration canary`
  - the integration wall-clock record

## When it is not green

`nightly-report.yml` opens the issue "Nightly full CI is red on main", or
comments on it while it is open. The report names the jobs that were not green
and the commits since the last green scheduled run. A red dependency or image
scan shows only as "a scheduled check failed" with the run link, because the
issue is public. Accepted limit: only scans get that wording, so a reader who
knows this can infer it. Close the issue once `main` is green again. A manual run files
nothing.

**Limit:** only a scheduled run that finishes is reported. Nothing notices a
schedule that stops firing, or a report job that itself fails. To check:

```bash
gh run list --workflow ci.yml --event schedule --status success --limit 1
gh run list --workflow nightly-report.yml --status failure --limit 5
```

## Releases

`release.yml`, and `container-publish.yml` on any tag, refuse to publish unless
the full run of `ci.yml` that started last on the tagged commit is green
(`scripts/require-full-run.sh`). Push and pull request runs do not count. They
also refuse if the tag has moved.

Nothing has to be started by hand (#3397). `release.yml`:

1. marks the new release a prerelease, so `latest` stays on the previous one;
2. starts the full run for the tagged commit if there is none, and waits for it
   (up to 100 minutes);
3. publishes the binaries, and starts and waits for the image run;
4. marks the release a normal release and `latest`. A version with a suffix
   (`v1.2.3-rc1`) stays a prerelease, and an older version never takes `latest`
   from a newer one.

Do not rehearse this with a suffixed or scratch tag: every `v*` tag publishes
public, signed images and a GitHub release.

### When a step fails

A step after the first job fails: the release stays a prerelease and `latest`
stays on the previous one. Fix the cause, then:

```bash
gh run rerun <release run id> --failed
```

"Re-run all jobs" on a finished release does nothing. A finished suffixed
version carries a `release-complete.txt` asset for that.

If the full run is red:

- **A flake:** `gh run rerun <full run id> --failed`, then re-run the release
  run's failed jobs. It waits for the full run.
- **A real failure:** do not move or re-create the tag. Fix it on `main` and cut
  the next patch release. The failed release stays a prerelease.

### When `latest` is on a release with no files

The first job ("Hold the release out of latest") failed or never started.
`scripts/install.sh` fails until this is done:

```bash
gh release list --limit 5
gh release edit <previous tag> --latest
```

Once the cause is fixed:

```bash
gh run rerun <release run id> --failed
```

If there is no release run for the tag at all, do the first two commands and
find out why the tag did not start one.

### When a release run hangs

Job limits: hold 10 minutes, full run 120, images 165, GoReleaser 30, mark
latest 10. A job that hits its limit leaves the same state as a failed one. To
stop one sooner:

```bash
gh run cancel <release run id>
gh run list --workflow ci.yml --commit <tagged commit>
gh run list --workflow container-publish.yml --branch <tag>
```

The last two commands list any full run and image run it started. The full run
is the one whose event is `workflow_dispatch` or `schedule`: no other run on
that commit counts. Cancel the full run or the image run only if it hangs too:

```bash
gh run cancel <that id>
```

Wait until every run you cancelled, the release run included, shows
`"status": "completed"` before you go on. A run cannot be re-run until it has
stopped, and the release run reuses an image run that is still cancelling, then
fails on it.

```bash
gh run view <cancelled run id> --json status,conclusion
```

If you cancelled the full run, re-run it, unless its `conclusion` is `success`:
a full run that finished green needs no re-run. A release run refuses a tagged
commit whose newest full run is cancelled, and does not start another. A
cancelled image run needs no re-run: the release run starts a new one.

```bash
gh run rerun <full run id> --failed
```

See where `latest` is, then re-run the release run:

```bash
gh release list --limit 5
gh run rerun <release run id> --failed
```

If a cancelled job is not picked up by `--failed`, `gh run rerun <run id>` runs
all jobs. For the release run, an unfinished release is held and published again,
and a finished one is skipped.

### Marking a release latest by hand

Only when the release run cannot finish because a step in it is itself wrong, so
a re-run cannot help, and **every** check below passes on the published files.
If a check fails or cannot be run, or a file, attestation or image is missing,
do not: cut the next patch release.

The file checks in step 2 have never passed end to end on a real release.

In a checkout of this repo, set the tag and look up its commit. The checks
below use that one commit:

```bash
REPO=mgoodric/security-atlas
TAG=vX.Y.Z
SHA=$(gh api "repos/$REPO/commits/refs/tags/$TAG" --jq .sha)
```

1. The full run on the tagged commit is green.

```bash
REPO=$REPO TAG=$TAG GITHUB_SHA="$SHA" bash scripts/require-full-run.sh
```

2. Every file passes: signature, checksums, provenance, SBOM. Provenance must
   name the tag and the commit above, so a file built before the tag moved
   fails. The last line must be `ALL FILE CHECKS PASSED`.

```bash
dir=$(mktemp -d)
TAG_RE=$(printf '%s' "$TAG" | sed 's/\./\\./g')
gh release download "$TAG" --repo "$REPO" --dir "$dir"
(
  set -e
  : "${SHA:?}"
  cd "$dir"
  sums="security-atlas_${TAG#v}_checksums.txt"
  cosign verify-blob \
    --certificate-identity-regexp "^https://github\.com/${REPO}/\.github/workflows/release\.yml@refs/tags/${TAG_RE}$" \
    --certificate-oidc-issuer https://token.actions.githubusercontent.com \
    --bundle "$sums.sigstore.json" "$sums"
  shasum -a 256 -c "$sums"
  for f in *.tar.gz *.zip "$sums" *.spdx.sbom.json; do
    gh attestation verify "$f" --repo "$REPO" \
      --source-ref "refs/tags/$TAG" --source-digest "$SHA" \
      --cert-identity-regex "^https://github\.com/${REPO}/\.github/workflows/release\.yml@refs/tags/${TAG_RE}$" \
      --cert-oidc-issuer https://token.actions.githubusercontent.com
  done
  for f in *.spdx.sbom.json; do jq -e '.packages | length > 0' "$f" >/dev/null; done
  echo "ALL FILE CHECKS PASSED"
)
```

3. The image run is green, and each image verifies
   ([`RELEASE_READINESS.md`](../RELEASE_READINESS.md) 12.1, for every image).
   There, add `--source-ref "refs/tags/$TAG" --source-digest "${SHA:?}"` to the
   `gh attestation verify` command.

```bash
gh run list --repo "$REPO" --workflow container-publish.yml --branch "$TAG"
```

Also compare the file list with
[`RELEASE_READINESS.md`](../RELEASE_READINESS.md) 11.1. Then, and only if this is
the highest version and has no suffix:

```bash
gh release edit "$TAG" --repo "$REPO" --prerelease=false --latest
gh release list --repo "$REPO" --limit 5
```

**Limit:** between release-please creating the release and the first job
starting, the new release is latest with no files.
