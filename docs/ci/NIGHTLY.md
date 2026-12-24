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

When a step fails, the release stays a prerelease. Fix the cause, then:

```bash
gh run rerun <release run id> --failed
```

"Re-run all jobs" on a release that is already complete does nothing.

If the full run is red:

- **A flake:** `gh run rerun <full run id> --failed`, then re-run the release
  run's failed jobs. It waits for the full run.
- **A real failure:** do not move or re-create the tag. Fix it on `main` and cut
  the next patch release. The failed release stays a prerelease.

**Limit:** between release-please creating the release and the first job
starting, the new release is latest with no files.
