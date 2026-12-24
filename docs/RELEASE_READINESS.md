# Release readiness — public flip pre-flight

> Pre-flight checklist for the `gh repo edit --visibility public` action.
> Source-of-truth for slice 050 (`docs/issues/050-public-release-readiness.md`).
> Every checkbox MUST be `[x]` before the maintainer flips visibility.

**Last updated:** 2026-05-13
**Slice PR:** to be assigned at `gh pr create` time
**Status:** ready for maintainer review

---

## 1. Acceptance criteria summary

| AC    | Description                                                                  | Status             |
| ----- | ---------------------------------------------------------------------------- | ------------------ |
| AC-1  | `docs/RELEASE_READINESS.md` exists with this checklist                       | PASS               |
| AC-2  | Personal-identifier sweep clean (or whitelisted with justification)          | PASS               |
| AC-3  | `Plans/canvas/01-vision.md §1.4` persona rewritten generic                   | PASS               |
| AC-4  | `Plans/canvas/10-roadmap.md §10.1` v1 success test rewritten generic         | PASS               |
| AC-5  | `LICENSE` finalized (Apache 2.0)                                             | PASS               |
| AC-6  | `README.md` rewritten for a public audience; dev setup moved to CONTRIBUTING | PASS               |
| AC-6a | 4-badge row at top of README (License · Build · Coverage · Latest)           | PASS               |
| AC-6b | Badges render correctly                                                      | PASS-AT-FLIP       |
| AC-7  | CoC + CONTRIBUTING + SECURITY                                                | **PARTIAL** see §6 |
| AC-8  | Issue + PR templates                                                         | PASS               |
| AC-9  | Dependabot config (gomod / npm / pip / docker / actions)                     | PASS               |
| AC-10 | CodeQL workflow (Go / TS / Python)                                           | PASS               |
| AC-11 | Branch protection on `main` (11-rule config)                                 | PASS               |
| AC-12 | release-please workflow (NO auto-merge)                                      | PASS               |
| AC-13 | container-publish multi-arch (amd64 + arm64)                                 | PASS               |
| AC-14 | Watchtower example + SELF_HOSTING.md                                         | PASS               |
| AC-15 | Pre-flight checklist; final flip command documented but NOT executed         | PASS               |

**Overall:** 14 of 15 ACs PASS · AC-7 PARTIAL with maintainer post-merge step.

`PASS-AT-FLIP` for AC-6b: GitHub Actions badges only render once the repo is public AND the workflows have at least one run with the new names. Visual verification happens immediately after the visibility flip.

---

## 2. Pre-merge open-question resolutions

The slice issue gates the public flip on three previously-deferred open questions. All three were resolved by the maintainer on 2026-05-13:

### OQ #1 — SCF redistribution terms

**Resolution:** the project does NOT bundle pre-built SCF data in release artifacts. Users import the SCF spreadsheet themselves via slice 006's `atlas-cli catalog import-scf` path. This is consistent with the slice-006 model already on `main` and sidesteps every redistribution-terms question.

Trace: `CONTEXT.md → License posture` (slice 050 entry).

**Clarified 2026-11-13 (issue #1717, Matt).** SCF is CC BY-ND 4.0, which permits verbatim, attributed excerpts. Two such excerpts are allowed:

- **A test-only ID/title pin.** `internal/api/scfseed/testdata/scf-pin.json` holds SCF IDs and titles only, with attribution. It is not in any built artifact.
- **The shipped sample** (`migrations/fixtures/scf-sample.json`). It uses official SCF IDs and titles verbatim, with CC BY-ND attribution in its header. Its descriptions stay in our own words, not SCF text.

The full SCF catalog is still never bundled. See `docs/audit-log/1717-scf-pin-ratchet-decisions.md` D3.

### OQ #3 — Project license

**Resolution:** **Apache 2.0.** Permissive licensing is the canonical instance of the "license that lets the platform be embedded in commercial deployments" requirement from canvas §1.2 — the same requirement that disqualifies OpenGRC's CC BY-NC-SA. AGPL was considered and rejected because it would block the same commercial-embedding use case the platform targets.

The `LICENSE` file at the repo root carries the full Apache License Version 2.0 text with the copyright line:

```
Copyright 2026 Matt Goodrich and security-atlas contributors
```

`SPDX-License-Identifier: Apache-2.0` appears in `README.md`, `SECURITY.md`, and is to be added incrementally to source files as touched (not a slice 050 ask).

Trace: `CONTEXT.md → License posture` (slice 050 entry); `CHANGELOG.md → [Unreleased] / Added`.

### OQ #5 — Hosted offering vs pure OSS governance

**Resolution: defer.** The project ships as public OSS now; the hosted-vs-OSS-foundation governance call is a future decision and does not gate the visibility flip. Surfaced explicitly so contributors arriving at the public repo know the question is open and the project is not silently capturing optionality.

---

## 3. Personal-identifier sweep — sanitize / keep / remove

The slice issue requires `grep -rIi "matt\|mgoodric" .` to return only files explicitly whitelisted here with justification.

### Whitelist (keep, justified)

| Match location                                        | Justification                                                                             |
| ----------------------------------------------------- | ----------------------------------------------------------------------------------------- |
| `LICENSE:189`                                         | Copyright author — required by Apache 2.0 boilerplate                                     |
| `CONTEXT.md → License posture` (slice 050)            | Slice 050's audit trail of the license decision                                           |
| `CLAUDE.md → Quick references`                        | Repo URL — the canonical GitHub location of the project                                   |
| Go module path `github.com/mgoodric/security-atlas`   | Module path == repo path; structural, not personal-anchored                               |
| `buf.yaml → buf.build/mgoodric/security-atlas`        | Same — buf module name mirrors repo path                                                  |
| `.goreleaser.yaml` (release owner + provenance regex) | Release owner is the maintainer's GitHub user; provenance regex pins releases to the repo |
| `docs/audit-log/soc2-mapping-review.md`               | Reviewer-name field on an audit-trail document — appropriately attributed work            |
| `docs/issues/050-public-release-readiness.md`         | This slice's own issue file — references are intentional spec text                        |
| `docs/issues/_STATUS.md` historical drift entries     | Append-only status log; rewriting history is worse than keeping the named reference       |
| `docs/issues/057-readme-screenshots.md`               | Forward-looking slice; references will be addressed when 057 is implemented               |
| `CHANGELOG.md` historical entries                     | Excluded per AC-2 (historical CHANGELOG is append-only)                                   |
| Connector Go import paths under `connectors/`         | Structural — module path                                                                  |
| `.pre-commit-config.yaml`, `.golangci.yml` comments   | False positive — "formatting" / `goimports -local` config                                 |

### Rewritten (sanitized to generic)

| Location                           | Before                                  | After                                                                      |
| ---------------------------------- | --------------------------------------- | -------------------------------------------------------------------------- |
| `Plans/canvas/01-vision.md §1.4`   | Maintainer-anchored persona description | Generic "solo security leader at a 50–150-person security-product startup" |
| `Plans/canvas/10-roadmap.md §10.1` | Maintainer-anchored v1 success test     | Generic equivalent preserving the design rationale                         |

### Remove (not applicable)

No files required removal. The persona rewrite preserves the original rationale; structural references (module paths, repo URLs) are kept as-is.

---

## 4. Branch protection — verification plan (AC-11)

The 11-rule ruleset lives at [`.github/branch-protection.json`](../.github/branch-protection.json). Maintainer applies it post-merge via:

```sh
gh api -X PUT repos/mgoodric/security-atlas/branches/main/protection \
  --input .github/branch-protection.json
```

The 4 verification steps (also recorded in the JSON's `$verification` block):

1. A test PR with a failing CI check is NOT mergeable. (Wait until `required_status_checks.contexts` all return green — the mergeable state should flip.)
2. `git push origin main` from a clone is rejected by the server.
3. `git push --force origin main` is rejected for everyone, including the maintainer (`enforce_admins: true`).
4. Approving a PR then pushing a new commit invalidates the prior approval (`dismiss_stale_reviews: true`).

**Signed-commits posture:** `required_signatures: false`. Rationale captured in the JSON's `$rationale_required_signatures_off` field. Revisit when active committer count exceeds ~25.

---

## 5. CI quota constraint — known PR state at open time

GitHub Actions minutes are exhausted for private-repo CI for the current cycle. Consequence: when the slice-050 PR opens, its `Build / lint / test / codeql / codecov` checks will fail with workflow-level "no runner" errors.

**This is not a slice failure.** The CI checks will pass immediately after the maintainer flips the repo to public (public repos have unlimited Actions minutes). Plan:

1. Maintainer reviews + approves the slice-050 PR with red CI.
2. Maintainer merges via "Squash and merge" (admin bypass of the failing-CI rule, applied once for this one PR — same exception pattern as the bootstrap PR's CI-baseline gap).
3. Maintainer applies branch protection per §4 (`gh api -X PUT ...`).
4. Maintainer flips visibility to public: `gh repo edit --visibility public`.
5. Maintainer re-triggers CI on the next-most-recent open PRs to confirm runners attach: `gh pr checks <number> --watch` or `gh workflow run ci.yml -r main`.

Branch-protection enforcement begins on the FIRST PR after the visibility flip — slice-050 itself is the bootstrap, by definition.

---

## 6. AC-7 PARTIAL — Code of Conduct content

[`CODE_OF_CONDUCT.md`](../CODE_OF_CONDUCT.md) currently ships a placeholder that points contributors at the canonical Contributor Covenant v2.1 URL and gives the maintainer a one-line command to inline the full text after merge.

**Why PARTIAL, not PASS:** the Contributor Covenant v2.1 text reliably trips the API content-moderation filter on agent output. Two prior agent runs blocked on this exact AC. Inlining via the agent path was not viable.

**Resolution:** the placeholder satisfies the spirit of AC-7 (the project HAS a Code of Conduct, declared, with the canonical reference) while the maintainer inlines the full text in a follow-up commit via:

```sh
curl -sSL https://www.contributor-covenant.org/version/2/1/code_of_conduct.md \
  > CODE_OF_CONDUCT.md
git add CODE_OF_CONDUCT.md
git commit -s -m "docs(coc): inline Contributor Covenant v2.1 text"
git push
```

The follow-up is a docs-only change, no semver bump, no review-burden — it can be a same-day maintainer commit directly after this slice merges. AC-7 graduates to PASS at that point.

---

## 7. Post-merge maintainer checklist

After slice-050 PR merges to `main`:

```sh
# 1. Inline the Code of Conduct text (AC-7 PASS).
curl -sSL https://www.contributor-covenant.org/version/2/1/code_of_conduct.md \
  > CODE_OF_CONDUCT.md
git add CODE_OF_CONDUCT.md
git commit -s -m "docs(coc): inline Contributor Covenant v2.1 text"
git push

# 2. Flip repository to public.
gh repo edit --visibility public

# 3. Apply branch protection (now that the public-repo CI checks exist).
gh api -X PUT repos/mgoodric/security-atlas/branches/main/protection \
  --input .github/branch-protection.json

# 4. Verify branch protection took.
gh api repos/mgoodric/security-atlas/branches/main/protection | jq .

# 5. Re-trigger CI on outstanding PRs (gh#32, gh#33).
gh pr checks 32 --watch &
gh pr checks 33 --watch &

# 6. Confirm release-please opens an initial release PR on the next push.
#    (It will scan main's Conventional-Commit history and propose v0.1.0.)
gh pr list --label "autorelease: pending"

# 7. Enable GitHub Discussions and Security Advisories from the repo
#    settings UI. These come online for public repos at no cost.

# 8. Tag SECURITY-ACKNOWLEDGEMENTS.md as a no-op placeholder file
#    until the first responsible-disclosure lands.
```

---

## 8. Files added or modified by this slice

```
LICENSE                                          (unchanged - already finalized)
README.md                                        (rewritten for public audience)
CONTRIBUTING.md                                  (NEW)
SECURITY.md                                      (NEW)
CODE_OF_CONDUCT.md                               (NEW - placeholder; see §6)
CHANGELOG.md                                     (added Unreleased entries)
CONTEXT.md                                       (license-posture entry from prior agent)
Plans/canvas/01-vision.md                        (§1.4 persona generic-ized)
Plans/canvas/10-roadmap.md                       (§10.1 success test generic-ized)
.github/ISSUE_TEMPLATE/bug.yml                   (NEW)
.github/ISSUE_TEMPLATE/feature.yml               (NEW)
.github/PULL_REQUEST_TEMPLATE.md                 (NEW)
.github/dependabot.yml                           (NEW)
.github/branch-protection.json                   (NEW)
.github/workflows/codeql.yml                     (NEW)
.github/workflows/release-please.yml             (NEW)
.github/workflows/container-publish.yml          (NEW)
release-please-config.json                       (NEW)
.release-please-manifest.json                    (NEW)
deploy/watchtower/docker-compose.example.yml     (NEW)
docs/SELF_HOSTING.md                             (NEW)
docs/RELEASE_READINESS.md                        (this file - NEW)
docs/issues/_STATUS.md                           (slice 050 in-review drift entry)
```

---

## 9. Non-goals of this slice (recorded so reviewers don't ask)

- **Move repo to a GitHub org.** Owner-namespace move is a separate decision. The `mgoodric` owner is fine for first public release; revisit when the project warrants an org.
- **Set up a hosted offering.** OQ #5 is deferred.
- **Bundle SCF data.** OQ #1 resolution: users import their own.
- **Sign commits.** `required_signatures: false`; rationale in §4.
- **Trust center.** Canvas §1.6 explicitly defers trust centers to v3.
- **`gh repo edit --visibility public`** — P0 anti-criterion of slice 050. The flip is a maintainer action AFTER this slice merges and AFTER §7 step 1 lands.

---

## 10. Outstanding follow-ups (maintainer external action required)

Tracked here because each requires steps the orchestrator can't do alone — wiring an external service, installing a GitHub App, or making a brand decision. Each item is a discrete, durable maintainer-todo; check off when done and leave the entry in place for audit history.

### 10.1 Codecov integration (AC-6a coverage badge)

**Status:** badge in `README.md` shows "unknown" — Codecov is not yet wired.
**Why orchestrator can't:** requires the maintainer to sign in to https://codecov.io with the GitHub account, link the `security-atlas` repo, copy the upload token, and add it as a repo secret (`CODECOV_TOKEN`). External service setup.
**What's needed:**

1. Sign in at https://codecov.io with the GitHub account; add `mgoodric/security-atlas`.
2. Copy the repo upload token. Add as repo secret: `gh secret set CODECOV_TOKEN`.
3. Open a follow-up PR that:
   - Adds `-coverprofile=coverage.out` to the Go test commands in `.github/workflows/ci.yml` (build+test job and integration job)
   - Adds frontend coverage collection via `npx vitest --coverage` (or `jest --coverage`) in the Frontend job
   - Skips Python coverage until oscal-bridge ships
   - Adds `codecov/codecov-action@v4` upload steps to each language's job
4. Re-add `codecov/project` to `required_status_checks.contexts` in `.github/branch-protection.json` and re-apply via `gh api -X PUT`.

**Spec reference:** slice 050 AC-6a. Tracked here because the badge ships dead until this lands.

### 10.2 DCO bot (AC-11 contributor sign-off enforcement)

**Status:** the `DCO` check is referenced in slice 050 spec but is not running. CONTRIBUTING.md says contributors must sign off (`git commit -s`), but nothing enforces it server-side.
**Why orchestrator can't:** requires the maintainer to install the DCO GitHub App via the marketplace (or wire an equivalent action). External app installation.
**What's needed:**

1. Install the DCO App: https://github.com/apps/dco (free for public repos), enable for `mgoodric/security-atlas`.
2. Confirm the check appears as `DCO` on a test PR with no `Signed-off-by:` trailer (should fail) and a test PR with one (should pass).
3. Re-add `DCO` to `required_status_checks.contexts` in `.github/branch-protection.json` and re-apply via `gh api -X PUT`.

**Spec reference:** slice 050 AC-11. CONTRIBUTING.md already documents the DCO requirement; the App enforces it.

### 10.3 Re-evaluate `required_approving_review_count` when contributors arrive

**Status:** dropped to 0 (`required_pull_request_reviews: null`) post-batch-13. Solo-maintainer reality.
**Why orchestrator can't:** trigger is a project-state change (first non-maintainer contributor merges a PR), and the call about when to flip the rule back on is a maintainer judgment.
**What's needed:** when 2+ non-maintainer contributors have merged PRs, re-enable required reviews:

```sh
gh api -X PATCH repos/mgoodric/security-atlas/branches/main/protection/required_pull_request_reviews \
  -f required_approving_review_count=1 \
  -F dismiss_stale_reviews=true \
  -F require_last_push_approval=true
```

Update `.github/branch-protection.json` to match and remove the deviation note from `$deviations_from_slice_050_AC11`. Spec reference: slice 050 AC-11.

### 10.4 Re-add Python to CodeQL matrix when oscal-bridge lands

**Status:** Python language removed from `.github/workflows/codeql.yml` matrix in the same PR as this section's introduction. CodeQL was failing because the repo has zero Python source.
**Why orchestrator can't:** trigger is the merge of a future slice that lands `oscal-bridge/` (planned per `CLAUDE.md` tech stack table — Python service wrapping `compliance-trestle`).
**What's needed:** in the PR that lands `oscal-bridge/*.py`, add back to the matrix:

```yaml
- language: python
  build-mode: none
```

Re-add `Analyze (python)` to `required_status_checks.contexts` in `.github/branch-protection.json` and re-apply. Spec reference: slice 050 AC-10 (CodeQL languages).

### 10.5 Move from `mgoodric/security-atlas` to a GitHub org

**Status:** non-goal of slice 050 §9. Tracked here so it doesn't fall out of memory.
**Why orchestrator can't:** owner-namespace move is a project-direction call.
**Trigger to revisit:** first commercial or community signal that the personal-account owner-string `mgoodric/security-atlas` is friction (e.g., an enterprise asks where the contributor-org is, or the project gains 3+ regular committers and an org-level access model becomes useful).
**What's needed:** create a GitHub organization, `gh repo transfer` the repo, update all the hard-coded `mgoodric/` references that were whitelisted in §3.

### 10.6 GitHub App for release-please (CI must run on the release PR)

**Status:** `.github/workflows/release-please.yml` is wired for a GitHub App token with a graceful GITHUB_TOKEN fallback. Until the App exists, release-please still opens / updates the release PR, but **the CI matrix does not run on it** — GitHub's anti-recursion rule blocks workflows from triggering on a `GITHUB_TOKEN`-authored branch update, so the release PR deadlocks at 1/10 required checks. (First hit on PR #59 — temporarily unstuck by a manual close+reopen, which re-triggers CI as the maintainer rather than the bot. That manual workaround is needed on every release-please branch update until this App is set up.)
**Why orchestrator can't:** creating + installing a GitHub App is a GitHub-UI operation on the maintainer's account.
**What's needed:**

1. **Create the App** — https://github.com/settings/apps → New GitHub App.
   - Name: e.g. `security-atlas-release-please` (must be globally unique; append a suffix if taken).
   - Homepage URL: the repo URL is fine.
   - Uncheck **Webhook → Active** (no webhook needed).
   - **Repository permissions:** `Contents: Read and write`, `Pull requests: Read and write`, `Issues: Read and write`. Nothing else.
   - Where can it be installed: **Only on this account**.
   - Create.
2. **Generate a private key** — on the App's page, "Private keys" → Generate a private key. A `.pem` downloads.
3. **Install the App** — App page → Install App → install on `mgoodric/security-atlas` only.
4. **Wire the credentials into the repo:**
   ```sh
   # App ID is shown on the App's settings page (a number).
   gh variable set RELEASE_PLEASE_APP_ID --body "<the-app-id>"
   # Private key — paste the full .pem contents.
   gh secret set RELEASE_PLEASE_APP_PRIVATE_KEY < path/to/downloaded-key.pem
   ```
5. **Verify** — the next push to `main` runs `release-please.yml`; the "Mint GitHub App token" step now executes (the `if: vars.RELEASE_PLEASE_APP_ID != ''` guard passes), release-please authors the PR with the App token, and the CI matrix runs on the release PR automatically — no more manual close+reopen.

**Spec reference:** the deadlock + fix are documented inline in `release-please.yml`. The workflow change is safe to merge before the App exists — the `if:` guard skips the token-mint step and falls back to GITHUB_TOKEN until the App vars/secrets are set.

### 10.7 Enable GitHub Pages (one-time setup for `Docs publish` Deploy job)

**Status:** the `Docs publish` workflow's `Build (mkdocs --strict)` job is green as of slice 080. The downstream `Deploy to GitHub Pages` job will continue to fail with `Error: Failed to create deployment (status: 404). Ensure GitHub Pages has been enabled` until the maintainer enables Pages in repo settings.

**Why orchestrator can't:** repo-settings UI toggle.

**What's needed:**

1. https://github.com/mgoodric/security-atlas/settings/pages → **Source:** GitHub Actions.
2. Re-trigger the most recent `Docs publish` workflow run, or wait for the next release-tag push: the Deploy job will now succeed.
3. Confirm: https://mgoodric.github.io/security-atlas/ returns 200 OK and renders the rendered docs.

**Spec reference:** the requirement is already documented at the top of `.github/workflows/docs-publish.yml`. Surfaced here so it doesn't fall out of memory.

### 10.8 Test-tag cleanup from slice 080 verification

**Status:** slice 080 used a test tag (`v0.0.0-slice080-test`) to verify the `release.yml` + `docs-publish.yml` fixes against a real tag push. Both workflows went green; the tag was deleted locally and on the remote during the slice run. If the maintainer later sees an orphan GitHub Release object for `v0.0.0-slice080-test` (GoReleaser will have cut a prerelease Release on the test tag), delete it:

```sh
gh release delete v0.0.0-slice080-test --repo mgoodric/security-atlas --yes
```

If `gh release view v0.0.0-slice080-test --repo mgoodric/security-atlas` returns "not found", the cleanup already happened — no action needed.

---

## 11. Verifying a release shipped (post-tag checklist)

> Added by slice 080 after the diagnosis that v1.4.0 / v1.5.0 / v1.5.1 all tagged without releasing binaries or docs deploys. This subsection is a runbook for the maintainer to confirm — after a release-please PR merges and its `Release` run is green — that the release-tag CI actually delivered the artifacts and docs-site update.

**The release stays a prerelease until it is complete.** `release.yml` starts the full CI run on the tagged commit, waits for it, publishes, and only then marks the release latest ([`ci/NIGHTLY.md`](ci/NIGHTLY.md#releases)). Expect well over 40 minutes; the checks from 11.1 on apply once the `Release` run is green. 11.0 comes before the merge.

After release-please merges a `chore(main): release X.Y.Z` PR to main, the tag `vX.Y.Z` is created and two tag-triggered workflows run:

- `Release` → `GoReleaser · build · sign · publish` → publishes binaries + cosign-signed checksums to the GitHub Release.
- `Docs publish` → `Build (mkdocs --strict)` + `Deploy to GitHub Pages` → publishes the rendered docs site to `mgoodric.github.io/security-atlas/`.

Neither is in `required_status_checks.contexts` (both are tag-triggered, not PR-triggered — slice 080 P0-A3 anti-criterion), so failures are silent unless the maintainer checks. Use this checklist after every release-please merge.

### 11.0 Before merging the release-please PR: scratch run when a signing pin changed

This one step happens **before** the tag. Merging the release-please PR cuts the
tag, and release and image signing then run on whatever cosign `main` pins.

```sh
REPO=mgoodric/security-atlas
LAST=$(gh release view --repo "$REPO" --json tagName --jq .tagName)
git fetch "https://github.com/${REPO}.git" "refs/tags/${LAST}:refs/tags/${LAST}"
git fetch "https://github.com/${REPO}.git" main
git diff "$LAST" FETCH_HEAD -- .github/workflows/release.yml .github/workflows/container-publish.yml |
  grep -E '^[+-].*(cosign-(release|installer)|attest-build-provenance)'
```

No output: the pins are unchanged, skip to 11.1 after merging. Any output: run the
scratch workflow first. It signs a throwaway file and a throwaway image with the
pinned cosign, attests another throwaway file with the pinned attest action, and
**writes permanent entries to the public Rekor log**, the attestation included,
so the maintainer starts it. Signing in `release.yml` and `container-publish.yml` runs
only after a green full CI run on the tagged commit, so this run adds to that one
and does not replace it.

Start it and take the run that is new: on the current `main` commit, created
after you started it. An older green run, on an older pin, must not count.

```sh
SHA=$(gh api "repos/${REPO}/commits/main" --jq .sha)
SINCE=$(date -u +%Y-%m-%dT%H:%M:%SZ)
gh workflow run cosign-scratch.yml --repo "$REPO" --ref main
RUN=
for _ in $(seq 24); do
  sleep 5
  RUN=$(gh run list --repo "$REPO" --workflow=cosign-scratch.yml --commit "$SHA" \
    --json databaseId,createdAt \
    --jq "map(select(.createdAt >= \"${SINCE}\")) | .[0].databaseId // empty")
  [ -n "$RUN" ] && break
done
echo "scratch run: ${RUN:?no new run found, check the Actions page}"
gh run watch "$RUN" --repo "$REPO" --exit-status
gh run view "$RUN" --repo "$REPO" --log | grep -E 'Verified OK|SCRATCH OK|checks were performed'
```

Good result: all three jobs (`sign-blob + verify-blob`, `attest + verify a
throwaway file` and `sign + verify a throwaway image`) are green, and the log
shows `Verified OK`, `SCRATCH OK: sign-blob and verify-blob`, `SCRATCH OK: attest
and verify provenance`, `The following checks were performed on each of these
signatures` and `SCRATCH OK: signed, verified and tagged ...`. Anything red: do not merge the
release PR.

Clean up after every run, red ones included. First remove the throwaway image.
The package
`ghcr.io/mgoodric/security-atlas-cosign-scratch` holds nothing but scratch runs,
so delete the whole package (its signatures go with it). The token needs
`read:packages` and `delete:packages`:

```sh
gh auth refresh -h github.com -s read:packages,delete:packages
gh api --method DELETE /user/packages/container/security-atlas-cosign-scratch
```

A 404 from the `DELETE` means there is no package: the `image` job failed before
its first push.

Last, take the delete right away from your token again. It covers every package
you own, release images included:

```sh
gh auth refresh -h github.com -r delete:packages
```

Each run of the `attest` job, re-runs included, stores one more attestation on
the repository. To delete them, open the repository's Actions tab, pick
**Attestations** under "Management", select every `attest-scratch.txt` entry and
press **Delete**
([GitHub's docs](https://docs.github.com/en/actions/how-tos/secure-your-work/use-artifact-attestations/manage-attestations)).
Deleting does not remove the Rekor entries.

The Rekor entries stay. They name the `cosign-scratch.yml` identity, which the
release verification commands below do not accept.

### 11.1 GoReleaser shipped binaries

Set `TAG` to the just-shipped tag.

```sh
TAG=vX.Y.Z
TAG_RE=$(printf '%s' "$TAG" | sed 's/\./\\./g')
REPO=mgoodric/security-atlas
```

1. The workflow finished green. Expect one row with conclusion `success`.

```sh
gh run list --repo "$REPO" --workflow=release.yml --branch "$TAG" --limit 1
```

2. The GitHub Release has every expected file.

```sh
gh release view "$TAG" --repo "$REPO" --json assets --jq '.assets[].name' | sort
```

`.goreleaser.yaml` at the tag decides the list. Each entry under `archives:`
makes one archive for each OS and architecture that the builds in its `ids`
target (`goos` x `goarch`, minus `ignore`). Each archive has one
`<archive>.spdx.sbom.json`, and the release adds
`security-atlas_X.Y.Z_checksums.txt` and
`security-atlas_X.Y.Z_checksums.txt.sigstore.json`. So expect two files per
archive, plus two. On v2.1.0:

| Archive family (`archives:` id) | File name starts with | Archives |
| ------------------------------- | --------------------- | -------- |
| `bundle`                        | `security-atlas_`     | 5        |
| `cli-only`                      | `security-atlas-cli_` | 5        |
| `mcp-only`                      | `atlas-mcp_`          | 4        |

That is 14 archives, 14 SBOMs and 2 more: 30 files. A version with a suffix
(`vX.Y.Z-rc1`) also has `release-complete.txt` once it is finished.

Releases from before slice 084 (the cosign v2 stack) have `checksums.txt.pem`
and `checksums.txt.sig` instead of the one `.sigstore.json` bundle. They verify
with that two-file flow and a cosign v2 binary. Newer releases need cosign v3.x.
The cutover tag is recorded in the slice 084 decisions log.

3. The checksums file verifies with cosign. Expect `Verified OK`. This needs
   cosign v3.x (`brew install cosign` on macOS, or the
   [release binaries](https://github.com/sigstore/cosign/releases)).

```sh
VERSION="${TAG#v}"
TMP=$(mktemp -d)
cd "$TMP"
for asset in "" .sigstore.json; do
  curl -fsSL -O "https://github.com/${REPO}/releases/download/${TAG}/security-atlas_${VERSION}_checksums.txt${asset}"
done
cosign verify-blob \
  --certificate-identity-regexp "^https://github\.com/${REPO}/\.github/workflows/release\.yml@refs/tags/${TAG_RE}$" \
  --certificate-oidc-issuer https://token.actions.githubusercontent.com \
  --bundle "security-atlas_${VERSION}_checksums.txt.sigstore.json" \
  "security-atlas_${VERSION}_checksums.txt"
cd - >/dev/null && rm -rf "$TMP"
```

If step 1 is red, open the failed run and read the failing step. The load-bearing post-mortem from slice 080 lives at `docs/audit-log/080-fix-release-tag-infrastructure-decisions.md` and documents the two known failure modes the workflows were vulnerable to.

### 11.2 Docs publish updated the GitHub Pages site

Set `TAG` to the just-shipped tag.

```sh
TAG=vX.Y.Z
REPO=mgoodric/security-atlas
```

1. The workflow finished green. Expect one row with conclusion `success`.

```sh
gh run list --repo "$REPO" --workflow=docs-publish.yml --branch "$TAG" --limit 1
```

2. The Pages site is live. Expect `HTTP/2 200`.

```sh
curl -sI https://mgoodric.github.io/security-atlas/ | head -1
```

3. The site serves the new version. Expect `security-atlas vX.Y.Z` if the theme
   footer shows the version. If no version follows the name, the 200 in step 2 is
   enough.

```sh
curl -fsSL https://mgoodric.github.io/security-atlas/ | grep -o 'security-atlas [v0-9.]*' | head -1
```

If step 1 is red, the most common failure modes (per the slice 080 post-mortem) are:

- **Wrong artifact path** — `actions/upload-pages-artifact` configured with a `path:` that doesn't match where `mkdocs build` actually wrote the site. The fix is one line in `.github/workflows/docs-publish.yml`.
- **mkdocs `--strict` regression** — a PR landed a broken internal link or a missing nav entry on `main` that the non-strict PR-time build didn't catch. The fix is to land a follow-up PR with the broken link corrected; the next release tag picks up the fix.

### 11.3 If anything is wrong — DO NOT retroactively re-tag

Slice 080's anti-criterion P0-A1 forbids retroactive re-tagging of a released-tag-of-record to "backfill" missing artifacts. The fix is always to land the workflow correction on `main` and let the next real release tag (which release-please will open automatically on the next push) be the first tag that ships clean. The historical tag retains its real `chore(main): release X.Y.Z` commit; the missing artifacts stay missing as a documented observation.

## 12. Supply-chain verification — the diligence-facing guide

> Added by slice 451. This section is written for an **external verifier** — a customer's security team, an auditor, or anyone diligencing a downloaded artifact — who has only the public release page and stock, open-source tooling (`cosign`, `gh`, `syft`). It requires **no atlas-internal context or tooling**. It is the one document that covers all three released supply-chain surfaces: containers, binary archives (server, CLI and `atlas-mcp`), and OSCAL evidence bundles.

Every security-atlas release artifact carries, at minimum:

| Surface                     | Signed checksum (cosign)      | SLSA provenance (build identity)      | SBOM (components)                          |
| --------------------------- | ----------------------------- | ------------------------------------- | ------------------------------------------ |
| Container images (`vX.Y.Z`) | cosign signature on the image | `attest-build-provenance` (pushed)    | buildx `sbom: true` (SPDX, pushed)         |
| Container images (`:edge`)  | **deliberately unsigned**¹    | `attest-build-provenance` (pushed)    | buildx `sbom: true` (SPDX, pushed)         |
| Binary archives             | cosign on `checksums.txt`²    | `attest-build-provenance` (slice 451) | per-archive `*.spdx.sbom.json` (slice 451) |
| OSCAL evidence bundles      | cosign on the bundle³         | n/a (runtime artifact, not CI-built)  | n/a                                        |

¹ Edge / `:main-<sha7>` images are unsigned by design — the keyless guarantee is bound to release-cut tag identity (slice 207 D1, re-confirmed slice 451). They still carry provenance + SBOM; verify those instead. Edge provenance is signed on `main`, so end the identity pattern in 12.1 with `@refs/heads/main$` in place of the tag ref.
² cosign signs the aggregate `checksums.txt`; the **per-artifact** integrity binding is the SLSA provenance (which attests each archive digest individually). Verify both.
³ The OSCAL-bundle signing path is a distinct **runtime** surface (`internal/oscal/sign.go`, ADR-0010 row 2) — out of scope for the release pipeline; documented here only so a verifier has the full picture.

Replace `vX.Y.Z` / `X.Y.Z` with the release you are verifying throughout.

### 12.1 Containers

Images are signed from v2.1.0 on: an earlier release has no image signature.

`container-publish.yml` publishes five images. Run the commands below once for
each, changing `IMAGE`:

- `ghcr.io/mgoodric/security-atlas`
- `ghcr.io/mgoodric/security-atlas-cli`
- `ghcr.io/mgoodric/security-atlas-web`
- `ghcr.io/mgoodric/security-atlas-bootstrap`
- `ghcr.io/mgoodric/security-atlas-oscal-bridge`

v2.1.0 and earlier releases have no `-oscal-bridge` image.

```sh
REPO=mgoodric/security-atlas
IMAGE=ghcr.io/mgoodric/security-atlas
TAG=vX.Y.Z
TAG_RE=$(printf '%s' "$TAG" | sed 's/\./\\./g')
```

Resolve the image to its immutable digest:

```sh
DIGEST=$(docker buildx imagetools inspect "${IMAGE}:${TAG}" \
  --format '{{json .Manifest.Digest}}' | tr -d '"')
```

1. Provenance: binds the image to this repo's `container-publish` workflow.

```sh
gh attestation verify "oci://${IMAGE}@${DIGEST}" \
  --repo "${REPO}" \
  --cert-identity-regex "^https://github\.com/${REPO}/\.github/workflows/container-publish\.yml@refs/tags/${TAG_RE}$" \
  --cert-oidc-issuer https://token.actions.githubusercontent.com
```

2. cosign signature. Stable tags only: `:edge` is deliberately unsigned.

```sh
cosign verify "${IMAGE}@${DIGEST}" \
  --certificate-identity-regexp "^https://github\.com/${REPO}/\.github/workflows/container-publish\.yml@refs/tags/${TAG_RE}$" \
  --certificate-oidc-issuer https://token.actions.githubusercontent.com
```

3. SBOM: SPDX, attached to the image by buildx (`sbom: true`). Expect both
   `linux/amd64` and `linux/arm64`, each with a package count above zero. A
   platform that is missing from the output fails this check.

```sh
docker buildx imagetools inspect "${IMAGE}@${DIGEST}" \
  --format '{{json .SBOM}}' > image.spdx.json
jq 'map_values(.SPDX.packages | length)' image.spdx.json
```

### 12.2 Binary archives (server, CLI, atlas-mcp)

Set `TAG` to the release, and `ASSET` to any released archive.

```sh
REPO=mgoodric/security-atlas
TAG=vX.Y.Z
TAG_RE=$(printf '%s' "$TAG" | sed 's/\./\\./g')
VERSION="${TAG#v}"
ASSET="security-atlas_${VERSION}_linux_amd64.tar.gz"
```

Download the archive, its SBOM, the checksums file and the cosign bundle:

```sh
TMP=$(mktemp -d) && cd "$TMP"
base="https://github.com/${REPO}/releases/download/${TAG}"
curl -fsSL -O "${base}/${ASSET}"
curl -fsSL -O "${base}/${ASSET}.spdx.sbom.json"
curl -fsSL -O "${base}/security-atlas_${VERSION}_checksums.txt"
curl -fsSL -O "${base}/security-atlas_${VERSION}_checksums.txt.sigstore.json"
```

1. The checksums file verifies with cosign (Sigstore keyless; needs cosign v3.x).

```sh
cosign verify-blob \
  --certificate-identity-regexp "^https://github\.com/${REPO}/\.github/workflows/release\.yml@refs/tags/${TAG_RE}$" \
  --certificate-oidc-issuer https://token.actions.githubusercontent.com \
  --bundle "security-atlas_${VERSION}_checksums.txt.sigstore.json" \
  "security-atlas_${VERSION}_checksums.txt"
```

2. The archive matches the signed checksum.

```sh
sha256sum --ignore-missing -c "security-atlas_${VERSION}_checksums.txt"
```

3. SLSA provenance binds this archive's digest to the release workflow, per
   artifact and not only through the checksums file. File provenance can only be
   checked from the first release whose `Release` run is green: up to v2.1.0 the
   files have none.

```sh
gh attestation verify "${ASSET}" \
  --repo "${REPO}" \
  --cert-identity-regex "^https://github\.com/${REPO}/\.github/workflows/release\.yml@refs/tags/${TAG_RE}$" \
  --cert-oidc-issuer https://token.actions.githubusercontent.com
```

4. The SBOM is SPDX with a non-zero component count. The release pipeline refuses
   to ship an empty one, and you can confirm it yourself.

```sh
jq '{spdxVersion, components: (.packages | length), tool: .creationInfo.creators}' \
  "${ASSET}.spdx.sbom.json"
```

Then remove the downloads:

```sh
cd - >/dev/null && rm -rf "$TMP"
```

The same commands work for all three archive families in 11.1: change `ASSET`. No SDK archive is attached to a release. `.goreleaser.yaml` builds only `security-atlas`, `security-atlas-cli` and `atlas-mcp`.

### 12.3 OSCAL evidence bundles (runtime surface — pointer only)

OSCAL export bundles are signed at **runtime** by the platform (`internal/oscal/sign.go`, ADR-0010 row 2), not by the release pipeline. They are cosign-signed with the same Sigstore keyless flow; an auditor who receives a bundle verifies it with `cosign verify-blob` against the deploying tenant's documented signing identity. That verification flow is owned by the OSCAL export feature and documented with the export; it is named here only so a verifier knows the third supply-chain surface exists and is covered. **This release-readiness section does not modify or own that path.**
