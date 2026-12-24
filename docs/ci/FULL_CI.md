# Review runs and the full run (#3380)

A pull request push gets a **review run**. A merge needs a **full run** on the
exact head.

|                                                             | Review run                                      | Full run                          |
| ----------------------------------------------------------- | ----------------------------------------------- | --------------------------------- |
| Tiers                                                       | by changed paths                                | by changed paths; web whenever Go |
| Integration shards                                          | the packages the change can affect, no coverage | every package, coverage           |
| Coverage floor for unit and integration together            | not checked                                     | checked                           |
| Seed-order and migration round-trip checks                  | not run                                         | run                               |
| Self-host bundle, helm on kind, prod-build e2e, fuzz, Trivy | not run                                         | run                               |
| Gate check                                                  | `Review Gate`                                   | `CI · merge-gate`                 |

Unit tests, lint and the frontend jobs run whole in both, when their tier runs.

`CI · merge-gate` is required by branch protection. A review run never posts it,
so the pull request stays pending, not red. `gh pr checks` does not list a
check that was never posted: an all-green list can still be unmergeable.

## Starting the full run

Add the label `full-ci` to the pull request. It runs on the head of that moment.

- **After a new push** the gate is pending again. Remove the label and add it
  again: adding a label that is already there does nothing.
- Re-running an older run does not help a newer head.

## Full on every push, no label needed

- Dependabot and release-please pull requests
- docs-only pull requests
- a change to any path in `.github/full-ci-paths.yml`
- anything `scripts/ci-mode.sh` cannot work out

A path match or one of those unclear cases runs every job, including on a
change that otherwise counts as docs only.

`main` pushes, the nightly run and manual runs are full too
([`NIGHTLY.md`](NIGHTLY.md)).

## Waiting for the result

Wait for a check named exactly `CI · merge-gate` on the head commit. Right after
labelling it does not exist yet, so do not take a finished `gh pr checks
--watch` as the answer:

```bash
gh api "repos/OWNER/REPO/commits/<head sha>/check-runs?check_name=CI%20%C2%B7%20merge-gate" \
  --jq '.check_runs[] | [.status, .conclusion]'
```

## Before merging

A full run tests the head against the `main` of that moment. When `main` has
changed the same area since, bring the branch up to current `main` and run it
again: two changes that pass alone can fail together.

## Other labels

GitHub counts only the newest run of the workflow on a head. So any label starts
a complete new run and cancels the one in progress: a full run if the pull
request carries `full-ci`, a review run if not. Set other labels before
`full-ci`, and leave labels alone until the merge.

Do not label a Dependabot pull request by hand. It is full anyway, and a run a
person starts gets the Actions secrets, not the Dependabot ones.

A green `CI · merge-gate` found by name on the head is therefore not enough. If
`mergeStateStatus` is still `BLOCKED`, a newer run is in front; wait for it.

A script must also stop when the run has completed without that check: if path
detection fails or is cancelled, the gate is named `Review Gate` even in a
labelled run.

A full run runs the web tier whenever it runs the Go tier, because Playwright
drives the Go binary. That is why it does not follow the tiers alone.

## Couplings imports cannot see

A Go test runs only code linked into its binary, so a test that reaches a
package over in-process HTTP or through the database also imports it, directly
or not, and the import graph covers it. What is left:

| Coupling                                                      | How it is covered                                               |
| ------------------------------------------------------------- | --------------------------------------------------------------- |
| `internal/oscal` and `internal/oscal/cosign` run subprocesses | a change under `oscal-bridge/` cannot be placed, so all run     |
| `internal/db` reads a contract golden and a runbook           | listed in `READ_BY` in `scripts/ci-affected.py`                 |
| tests read `data/`, `catalogs/`, `fixtures/` from disk        | those files cannot be placed, so all run                        |
| rows one package leaves for another in the shared database    | not covered in review; the full run runs every package in order |

## What a review run can miss

`scripts/ci-affected.py` picks the changed packages, everything that imports
them, and every package whose tests import any of those. A file it cannot place
runs every package. It does not see:

- a test that reads a file outside its own package, unless the file is listed in
  `READ_BY` there;
- a test affected only by what another package's test left in the shared
  database, since a review run runs fewer packages before it;
- an effect that travels only through the database or HTTP between packages that
  do not import each other. Migrations, `internal/db` and `sqlc` output are on
  the always-full list.

The full run before the merge runs every package.

## Limits

- A review run does not run the jobs in the table. A change can pass review and
  fail the full run.
- Adding `full-ci` while the review run is still going cancels that run. The
  flake counter reads a cancelled job followed by a green one on the same commit
  as a flake.
- A pull request runs its own copy of the workflow, so this is not a defence
  against a pull request that edits the workflow. `.github/**` is on the
  always-full list so such a change is visible in a full run, and review reads it.
