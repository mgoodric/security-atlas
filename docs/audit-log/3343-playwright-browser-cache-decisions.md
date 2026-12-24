# #3343: Playwright chromium in CI

- detection_tier_actual: production (the merge gate of #3320 went red)
- detection_tier_target: none (no tier can predict a slow mirror; the fix is a
  bound and a retry)

## What was slow

Run 51381680979, attempt 1, job `Frontend · Playwright e2e`: the install step
took 17m21s. `apt-get install` fetched 22.2 MB in 16m46s (22.0 kB/s, Azure
mirror). The three browser downloads took about 8s together. A browser cache
alone would not have prevented the failure.

## Calls

| Call                                                | Why                                                                                                                                                                  |
| --------------------------------------------------- | -------------------------------------------------------------------------------------------------------------------------------------------------------------------- |
| Cache, not Playwright's container image             | The jobs reach Postgres, NATS and MinIO on `localhost` and start them with docker. A job container changes both, and its image tag would be a second Playwright pin. |
| `timeout` inside `sudo`, 3 attempts                 | A trickle is not a dead socket, so apt's own timeout does not fire. An unprivileged `timeout` cannot signal root's apt.                                              |
| Continue if apt fails 3 times but chromium launches | The missing packages are fonts and a pango patch; the specs have no screenshot assertions. The step warns.                                                           |
| Job limit 30 to 46 minutes                          | The dev-server e2e job already takes up to 23 minutes, so the install ceiling (16 minutes) must not come out of the tests' time.                                     |
| No apt mirror rewrite on retry                      | apt keeps partial downloads, and the launch fallback covers a mirror that stays slow.                                                                                |
