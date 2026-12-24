# #3114 — oversized release notes and the stable image trigger: build-time decisions log

detection_tier_actual: production
detection_tier_target: contract

v2.0.0 (#1563, 2026-11-28) shipped without stable images:

1. release-please's create-release call failed: `body is too long (maximum is 125000 characters)`. The `[2.0.0]` CHANGELOG.md section is 142,349 bytes (723 commits since v1.21.0).
2. The tag existed anyway. Its push started `Release` (run 46183443839), and GoReleaser published the release as `github-actions[bot]` under GITHUB_TOKEN.
3. `container-publish.yml` keyed its stable channel on `release: published`. An event caused by GITHUB_TOKEN starts no workflow, so no stable images were built.
4. #1563 stayed on `autorelease: pending`.

## Decisions

### D1 — Cut oversized notes in our own step before release-please, not inside release-please

release-please has no option to cap or summarise the notes it sends. I checked release-please v17.11.2, the version `release-please-action` v5 resolves (`^17.6.0`). `src/github-api.ts` `createRelease` passes `release.notes` to `repos.createRelease` unchanged, and `schemas/config.json` has no size key. `changelog-type: github` swaps the notes generator but does not bound its output either.

`release-please.yml` now runs `scripts/release-notes-overflow.sh run` before release-please. For each merged PR still on `autorelease: pending`, the script reads the version from `.release-please-manifest.json` and the `[version]` section from `CHANGELOG.md`, both at the merge commit. If the section is over 125,000 bytes:

- it creates the release, with the tag at the merge commit and the title set to the tag, as release-please names them. The body is cut at a line boundary and ends with a link to `CHANGELOG.md` at the tag;
- it moves the PR from `autorelease: pending` to `autorelease: tagged`, as release-please itself does after a release, and comments on the PR.

release-please then finds no pending PR and makes no create call. Notes under the limit are untouched and release-please releases as before.

**Alternatives rejected:**

- `skip-github-release: true`, then tagging and releasing every release ourselves. That rewrites the working path to fix the rare one.
- Retrying after the failure (`continue-on-error` plus a recovery step). By then the tag may already exist and GoReleaser may already be publishing under GITHUB_TOKEN, the race that caused v2.0.0. Acting before the create call avoids the race.
- Relying on release-please's `DuplicateReleaseError` handling to relabel after we create the release. That path ends by throwing, so the job goes red on a successful release. It also depends on which validation error GitHub reports first when both apply.

### D2 — Lengths are counted in bytes

GitHub's limit is in characters. Under `LC_ALL=C` the script counts bytes, and a byte count is never smaller than the character count. A body under 125,000 bytes is therefore always accepted. The cost is a slightly earlier cut on non-ASCII text. The cut falls only at line boundaries, so it never splits a multibyte character. The self-test checks that with `iconv`.

### D3 — The notes come from the CHANGELOG.md section, not the PR body

release-please writes the same section into `CHANGELOG.md` and into the PR body. Past a size threshold, the PR body copy moves to an overflow file on a side branch: #1563's log reads `Pull request body overflows, parsing full body from: .../release-notes.md`. The changelog at the merge commit is one stable source. v1.21.0's release body starts with that section's `## [1.21.0](...)` header line, as the cut body does.

### D4 — Stable images start from a `workflow_dispatch` that release.yml sends on the tag

`release.yml` runs on every `v*.*.*` tag push. Every past release has a `push` run on its tag, v2.0.0's included. Its new `container-images` job runs `gh workflow run container-publish.yml --ref <tag>`. GitHub documents that `workflow_dispatch` "always create[s] workflow runs", even from GITHUB_TOKEN ("When GITHUB_TOKEN triggers workflow runs"). The job does not wait for GoReleaser. The images don't depend on the binaries, and `Release` has concluded `failure` on every tag from v1.18.0 to v2.0.0. v2.0.0's failure was at the Homebrew tap step, after the release was published (`mgoodric/homebrew-tap` returned 404); I did not check the earlier runs' cause. Put behind GoReleaser, the images would not have been built for any of them.

`container-publish.yml` drops `release: published`. Its stable steps (cosign install, sign, self-verify, `latest`) and the VERSION build-arg now key on `startsWith(github.ref, 'refs/tags/v')` instead of `github.event_name == 'release'`. docker/metadata-action's `type=ref,event=tag` and `type=semver` already key on `refs/tags/` in the ref, not on the event name (`src/meta.ts` `procSemver` / `procRefTag` at the pinned SHA). So the dispatched run produces `vX.Y.Z`, `X.Y`, `X` and `latest`. The keyless signing identity is unchanged: `container-publish.yml@refs/tags/vX.Y.Z`, the ref a `release` event carried too.

**Alternatives rejected:**

- Adding `tags: ['v*.*.*']` to container-publish's `push` trigger. GitHub documents that path filters are not evaluated for tag pushes, but it does not document how a trigger that combines `branches`, `paths-ignore` and `tags` behaves on a tag push. I would not rest the release guarantee on that.
- Keeping `release: published` next to the dispatch. A release-please release would then build and sign the same images twice.
- Making GoReleaser not publish (`release.disable`). If release-please fails, there would then be no release at all. The dispatch makes images independent of who publishes.

### D5 — The cosign install moves to the job that signs

#1533 added image signing to the `merge` job but installed cosign in `build`, which runs on a different runner. v2.0.0 was the first release since #1533. The install now sits in `merge`, under the same condition as the sign step.

### D6 — When release-please's create-release fails for any other reason

The run stays red, and nothing creates a release from a failure it doesn't understand. On its next run, release-please retries every merged PR still on `autorelease: pending`. If a release for the tag exists by then (GoReleaser published it), the create call returns `already_exists`, and release-please relabels the PR `autorelease: tagged` (`createReleasesForPullRequest`, v17.11.2). The half-finished state therefore heals on the next push to main that touches code. Whatever path published the release, the tag push still dispatches the stable images (D4).

### D7 — v2.0.0's images stay unsigned; v2.0.1 is the first signed release on this path

Matt's call, through the dispatcher. A re-fired `release: published` for v2.0.0, or a `workflow_dispatch --ref v2.0.0`, runs the `container-publish.yml` in the v2.0.0 tag's tree, which still installs cosign only in `build`, so it cannot sign. A run from `main` has `github.ref=refs/heads/main`, so it is not a stable run. No re-sign path for an existing tag is added. v2.0.1 is cut after this merges; it is the first release whose stable images are signed, and its run is the end-to-end check below.

## Verification

- `bash scripts/release-notes-overflow_test.sh`: 26 passed. It cuts this tree's real `[2.0.0]` section from 142,349 to 124,849 bytes. Against a fake `gh`, `run` creates the cut release at the merge commit and relabels the PR. With the release already present, it relabels without re-creating. Under the limit, and with no pending PR, it writes nothing. A missing section fails. `DRY_RUN=1` prints the writes and makes none. With the length check disabled, 5 assertions fail.
- `actionlint` on the three changed workflows: no findings. `shellcheck` on both scripts: clean. `scripts/check-action-pins.sh`: passes.
- End-to-end, the dispatch can't be exercised without cutting a tag. The next release shows it: a `workflow_dispatch` run of `container-publish` on `refs/tags/vX.Y.Z`, with `Sign release image digest` and `Self-verify release image signature` green for all four images.

## Addition, 2026-12-24 (#3468)

Changes D1's line cut and D2's byte count; the rest stands.

- **Whole entries, not a line cut.** The body is the complete `BREAKING CHANGES` section, every other entry marked breaking (`Breaking`, `BREAKING`, or `!:` in the bold title), entries with an upgrade note, then others (`Security` first), with left-out counts and the `CHANGELOG.md` link. Only the first two can make the script fail, before it writes anything.
- **Characters, limit 124,000.** A character beyond the BMP counts twice. How GitHub counts is not verified, and the 1,000 margin does not cover it counting bytes.
- **Marking.** The markers are text in the entry, so an unmarked breaking change can be left out. `changelog.d/README.md` states how to mark one, and `changelog.sh check` refuses `### ` lines inside a fragment.
