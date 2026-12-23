# #3261: review cadence across daylight saving, settings AC-3 flake

detection_tier_actual: integration (cadence, on a developer machine in a daylight
saving zone); playwright (AC-3, in CI); manual_review (the two settings
follow-ups, from the review of #3250)
detection_tier_target: integration (cadence); playwright (AC-3 and the focus
re-read); unit (the MCP refusal)

## D1: the cadence fault is in the product too

`review_due_at` defaulted to `created_at + make_interval(days => n)`. On a
TIMESTAMPTZ that keeps the session zone's wall clock. A stock Postgres runs in
UTC and is unaffected; a server with a daylight saving `TimeZone` stored a date
an hour off, sometimes on the neighbouring UTC day. The trigger now adds days in
UTC. Existing rows are not backfilled.

Why (corrected by #3278): many defaulted dates can be told apart, because a
defaulted date normally carries `created_at`'s minutes and sub-seconds, while
the new-risk form sends midnight UTC. That is not proof. A date set through the
API can carry any time of day, including one that matches, so a rewrite would
still be guesswork about some rows, to correct an error of one hour. The comment
in `20261328000000_risk_review_due_utc.sql` says a defaulted date cannot be told
from a chosen one; that overstates it, and a merged migration is not edited.

## D2: AC-3 cause

Run 51276260660, first attempt. From the trace and job log:

| Time (UTC)   | Event                                                        |
| ------------ | ------------------------------------------------------------ |
| 07:58:44.175 | another worker starts its first `settings.spec.ts` test      |
| 07:58:44.30  | AC-3 sends PATCH; the response says `email: true`            |
| 07:58:44.47  | that worker's `beforeAll` seed upserts the preference to off |
| 07:58:44.68  | the GET after AC-3's reload says `email: false`              |

`fullyParallel` splits a file across workers and `beforeAll` runs once in each.
The file now uses `mode: "default"`, which keeps it in one worker and, unlike
`serial`, does not skip the later tests after a failure. A user of AC-3's own
would also work, but needs a second fixture and spec for one assertion.

Other spec files whose seed resets rows may have the same hazard. They were not
analysed here.

## D3: focus re-read and unsaved edits

A control put back to the stored value counts as no edit, so it does not block
the re-read. TanStack Query 5 treats `visibilitychange` as focus, so moving
between two visible windows does not read again. The risk review cadence and
vendor review window controls are unchanged.

## D4: MCP refusal

`code` stays `approval_refused` for every approval refusal. Self-approval adds
`reason: "self_approval"`, the value REST uses as its `code`.
