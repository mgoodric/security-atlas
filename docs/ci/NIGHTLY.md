# Nightly full run on `main` (#3380)

`ci.yml` runs every day at 07:17 UTC, and by hand with:

```bash
gh workflow run ci.yml --ref <branch-or-tag>
```

A scheduled or manual run is a **full run**: the `code`, `go` and `web` tiers
are all true, whatever changed. It has its own concurrency group per run, so a
later push does not cancel it.

Not run, because each needs a pull request to compare against: `Deps · phantom
audit`, `QA · assertion density`, `Schema · removal-age`, `Frontend · UI
honesty (advisory)`.

## When it is not green

`nightly-report.yml` opens the issue "Nightly full CI is red on main", or
comments on it while it is open. The report names the jobs that were not green
and the commits since the last green scheduled run. Close the issue once `main`
is green again. A manual run files nothing.
