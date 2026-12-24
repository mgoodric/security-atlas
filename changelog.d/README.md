# Changelog fragments

Unreleased changes live here, one file per PR, instead of at the top of
`CHANGELOG.md`. Parallel PRs each add their own file, so none of them
conflict on the changelog. At release time the fragments are assembled
into `CHANGELOG.md` and deleted (#2357).

## Adding one

Name the file `<name>.<type>.md`:

- `<name>` is the PR or issue number (`2357`). For a second entry from
  the same PR, use `2357-2`. Any lowercase `[a-z0-9-]` name is accepted.
- `<type>` picks the section: `added`, `changed`, `deprecated`,
  `removed`, `fixed`, `security`, `performance`, `documentation` or
  `quality`.

No line may start with `## `, which would end the release section early.

The body is one Markdown bullet, written the way entries have always been
written here:

```markdown
- **fix(calendar): `/calendar` no longer crashes when an offboarding checklist is due (#2215).** What changed, for whom, and any upgrade note.
```

## Which PRs need one

CI (`changelog-fragment`) fails a PR that changes code and adds no
fragment. Only a fragment the PR adds or modifies directly in
`changelog.d/`, with a valid name, counts. Deleting one, or adding a file
in a subdirectory, does not. It is exempt when the PR:

- carries the `no-changelog` label (nothing user-visible: tests, CI,
  refactors). Add the label, then re-run the failed job;
- changes only docs (`*.md`, `docs/`, `docs-site/`, `Plans/`). Scripts
  under `isa/` (`check-probes.sh`, `run-probes.sh`, `isa/probes/`) are
  code, so they need a fragment or the label;
- is opened by Dependabot, or is a release-please release PR.

## Commands

```bash
bash scripts/changelog.sh check            # validate every fragment
bash scripts/changelog.sh render           # preview the assembled sections
bash scripts/changelog.sh assemble 1.22.0  # release time: write them under
                                           # "## [1.22.0]" and delete them
```

`assemble` runs `check` first. If any fragment is invalid, fails to
render, or `CHANGELOG.md` cannot be written in full, it exits non-zero and
changes neither `CHANGELOG.md` nor a fragment. The new file is written
beside `CHANGELOG.md`, checked, and then renamed over it, and only after
that are fragments deleted. On success it deletes exactly the fragments
that are now in the section.

If deleting stops partway, run the same `assemble` command again. A
fragment whose text already stands in that version's section is deleted
without being entered a second time. Entries under other versions do not
count.

The size of the assembled text is not limited by the operating system's
argument or environment limits: `awk` reads it from a file (#3463).

## Release-please hand-off

release-please regenerates its release PR branch on pushes to `main`,
and that overwrites an `assemble` commit made on the branch. It ignores a
push that touches only `.md` files, so the branch can also be behind
`main`. Before a release, in this order:

1. Merge to `main` everything meant for the release.
2. Remove from `main` the fragments that an earlier release already
   shipped (they stay readable at that release's tag).
3. Check out the release PR's branch and merge `main` into it. After step
   2 alone, nothing else will: that change touches only `.md` files.
4. Check that the branch has the same fragments as `main`, in number and
   text. The first command counts them (plus this README); the second must
   print nothing.

   ```bash
   ls changelog.d/*.md | wc -l
   git fetch origin main
   git diff --stat origin/main HEAD -- changelog.d/
   ```

5. Run `bash scripts/changelog.sh assemble <version>` (the version in the
   branch's `## [<version>]` heading), commit, and check the release notes
   (below) before you push to the PR.
6. If anything merges to `main` before the release PR does,
   release-please rewrites the branch and the assembled entries are gone
   from it, while the fragments are still on `main`. Start again at step 3.
7. Merge the release PR right after its checks pass.

This is a manual step for now. Automating it would need the workflow to
push to the release PR branch, a new write permission (#2366 decisions
log).

## Release notes over GitHub's limit

GitHub caps a release body. When the version's section is longer than
124,000 characters, `scripts/release-notes-overflow.sh` publishes the
release itself with: the whole `BREAKING CHANGES` section, every other
entry marked breaking (`Breaking` or `BREAKING` in it, or `!:` in its bold
title), as many more whole entries as fit (`Security` first), how many
were left out per heading, and a link to `CHANGELOG.md` at the tag.

It never cuts a breaking change. If those alone do not fit, it fails: no
tag and no release are created, the release PR stays
`autorelease: pending`, and release-please does not run until this is
resolved. It reads `CHANGELOG.md` at the release PR's merge commit, so a
later fix on `main` does not clear it. Check before merging, on the
assembled branch:

```bash
bash scripts/release-notes-overflow.sh section <version> <CHANGELOG.md |
  bash scripts/release-notes-overflow.sh truncate 124000 \
    https://github.com/mgoodric/security-atlas/blob/v<version>/CHANGELOG.md
```

This prints the body that would be published if the section is over the
limit (otherwise the section itself), and fails if the breaking changes do
not fit. If it fails, shorten them on the release branch before merging.
If the release PR is already merged: write the notes by hand, create the
release with `gh release create v<version> --target <merge commit>
--title v<version> --notes-file <file>`, and move the PR's label from
`autorelease: pending` to `autorelease: tagged`.
