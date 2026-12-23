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
  - the pull request steps in `changelog-fragment` and `stock-supersede-check`
- These run only on a push to `main`:
  - `Infra · branch-protection (live drift)`
  - `Go · integration canary`
  - the integration wall-clock record

## When it is not green

`nightly-report.yml` opens the issue "Nightly full CI is red on main", or
comments on it while it is open. The report names the jobs that were not green
and the commits since the last green scheduled run. A red dependency or image
scan shows only as "a scheduled check failed" with the run link, because the
issue is public. Close the issue once `main` is green again. A manual run files
nothing.

**Limit:** only a scheduled run that finishes is reported. Nothing notices a
schedule that stops firing, or a report job that itself fails. To check:

```bash
gh run list --workflow ci.yml --event schedule --status success --limit 1
gh run list --workflow nightly-report.yml --status failure --limit 5
```

## Releases

`release.yml`, and `container-publish.yml` on a `v*` tag, refuse to publish
unless a full run of `ci.yml` is green on the tagged commit
(`scripts/require-full-run.sh`). Push and pull request runs do not count.

The release commit is new when release-please tags it, so expect the first
attempt to be refused. The GitHub release entry already exists by then; it has
no binaries or images until these steps are done:

```bash
gh workflow run ci.yml --ref vX.Y.Z
gh run watch <that run id> --exit-status
gh run rerun <refused release run id> --failed
```
